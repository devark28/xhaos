package agent_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
)

func toolsOf(t *testing.T, events []eventlog.Event, agentID int64) map[string][]agent.ToolData {
	t.Helper()
	out := map[string][]agent.ToolData{}
	for _, e := range events {
		if e.AgentID != agentID || e.Kind != agent.EventTool {
			continue
		}
		var d agent.ToolData
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		out[d.CallID] = append(out[d.CallID], d)
	}
	return out
}

// A page gets a finished call's long output, and a write's long diff, only
// when the call is opened; short ones, waiting calls and questions come whole.
func TestPagesGetLongToolOutputWhenOpened(t *testing.T) {
	s, _, _ := open(t)
	store := agent.NewStore(s.DB(), nil)
	a := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "a", Prompt: "Task"})
	long := strings.Repeat("x", agent.ElideAbove+1)
	record := func(d agent.ToolData) {
		t.Helper()
		if err := store.RecordTool(ws, a.ID, d); err != nil {
			t.Fatal(err)
		}
	}
	// ran: pending, allowed, done, each with the diff; the output is long.
	for _, state := range []string{agent.ToolPending, agent.ToolAllowed, agent.ToolDone} {
		d := agent.ToolData{CallID: "ran", Name: "bash", Effect: "exec", Summary: "ls", Preview: "ls -l", State: state}
		if state == agent.ToolDone {
			d.Output = long
		}
		record(d)
	}
	record(agent.ToolData{CallID: "short", Name: "bash", Summary: "pwd", State: agent.ToolDone, Output: "/work"})
	record(agent.ToolData{CallID: "edit", Name: "edit_file", Effect: "write", Summary: "f.go", Preview: long, State: agent.ToolDone, Output: "ok"})
	record(agent.ToolData{CallID: "asking", Name: "ask_user", Summary: "q", Preview: long, State: agent.ToolPending})
	record(agent.ToolData{CallID: "waiting", Name: "bash", Effect: "write", Summary: "rm", Preview: long, State: agent.ToolPending})

	snap, err := s.Agents.Snapshot(ws)
	if err != nil {
		t.Fatal(err)
	}
	got := toolsOf(t, snap.Transcript, a.ID)
	if ran := got["ran"]; len(ran) != 3 || ran[0].Preview != "" || ran[1].Preview != "" || ran[2].Output != "" || !ran[2].Elided {
		t.Errorf("ran: %+v, want the earlier states bare and the last one's output left out", ran)
	}
	if c := got["short"][0]; c.Output != "/work" || c.Elided {
		t.Errorf("short call changed: %+v", c)
	}
	if c := got["edit"][0]; c.Preview != "" || c.Output != "ok" || !c.Elided {
		t.Errorf("edit: %+v, want the diff left out", c)
	}
	if c := got["asking"][0]; c.Preview != long || c.Elided {
		t.Errorf("a question changed: %+v", c)
	}
	if c := got["waiting"][0]; c.Preview != long || c.Elided {
		t.Errorf("a waiting call changed: %+v", c)
	}

	// Opening the call brings its output, from the event the page has.
	var seq int64
	for _, e := range snap.Transcript {
		var d agent.ToolData
		if e.Kind == agent.EventTool && json.Unmarshal(e.Data, &d) == nil && d.CallID == "ran" && d.State == agent.ToolDone {
			seq = e.Seq
		}
	}
	e, err := s.Agents.ToolEvent(ws, a.ID, seq)
	if err != nil {
		t.Fatal(err)
	}
	var d agent.ToolData
	if err := json.Unmarshal(e.Data, &d); err != nil || d.Output != long || d.Elided {
		t.Errorf("ToolEvent: %+v %v", d, err)
	}
	// Only that agent's tool events.
	if _, err := s.Agents.ToolEvent(ws, a.ID+1, seq); !errors.Is(err, apperr.NotFound) {
		t.Errorf("another agent's event: %v", err)
	}
	if _, err := s.Agents.ToolEvent(ws, a.ID, 1); err == nil {
		t.Errorf("a message was returned as a tool call")
	}

	// The same for a page of history, and not for the full variant.
	page, err := s.Agents.TranscriptBefore(ws, a.ID, snap.Seq+1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if c := toolsOf(t, page.Events, a.ID)["ran"][2]; c.Output != "" || !c.Elided {
		t.Errorf("page: %+v", c)
	}
	full, err := s.Agents.TranscriptBeforeFull(ws, a.ID, snap.Seq+1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if c := toolsOf(t, full.Events, a.ID)["ran"][2]; c.Output != long || c.Elided {
		t.Errorf("full page: %+v", c)
	}
}

// A call still waiting for the owner comes with the snapshot even when it is
// older than the page, whatever its ID looks like; one answered since does not.
func TestSnapshotCarriesOnlyUnansweredOldCalls(t *testing.T) {
	s, _, _ := open(t)
	store := agent.NewStore(s.DB(), nil)
	a := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "a", Prompt: "Long"})
	tool := func(id, state string) {
		t.Helper()
		if err := store.RecordTool(ws, a.ID, agent.ToolData{CallID: id, Name: "bash", Effect: "exec", Summary: "x", State: state}); err != nil {
			t.Fatal(err)
		}
	}
	tool("answered", agent.ToolPending)
	tool(`we"ird\id`, agent.ToolPending)
	tool("done-old", agent.ToolPending)
	tool("answered", agent.ToolDone)
	tool("done-old", agent.ToolAllowed)
	for range agent.TranscriptPage + 10 {
		if err := store.Append(ws, a.ID, agent.MessageData{From: agent.FromAgent, Body: "more"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetStatus(ws, a.ID, agent.StatusAttention); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Agents.Snapshot(ws)
	if err != nil {
		t.Fatal(err)
	}
	got := toolsOf(t, snap.Transcript, a.ID)
	if len(got) != 1 || len(got[`we"ird\id`]) != 1 {
		t.Errorf("tool calls in the snapshot: %v, want only the unanswered one", got)
	}
}
