package agent_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/board"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/workspace"
)

const ws = workspace.DefaultID

func open(t *testing.T) (*backend.Services, *[]eventlog.Event, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "xhaos.db")
	var published []eventlog.Event
	s, err := backend.Open(path, backend.Options{Root: t.TempDir(), DisableRuns: true, Publish: func(e eventlog.Event) { published = append(published, e) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, &published, path
}

func mustCreate(t *testing.T, s *backend.Services, req agent.CreateRequest) agent.Agent {
	t.Helper()
	if req.WorkspaceID == "" {
		req.WorkspaceID = ws
	}
	a, err := s.Agents.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCreateAppendsSequencedEvents(t *testing.T) {
	s, published, _ := open(t)
	a := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "k1", Title: "Build backend"})
	b := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "k2", Title: "Review", ParentID: a.ID})
	if a.ID != 1 || b.ID != 2 || b.ParentID != 1 || a.Status != agent.StatusIdle || a.Policy != policy.Default() {
		t.Fatalf("unexpected agents: %+v %+v", a, b)
	}
	if len(*published) != 2 || (*published)[0].Seq != 1 || (*published)[1].Seq != 2 {
		t.Fatalf("unexpected published events: %+v", *published)
	}
	snap, err := s.Agents.Snapshot(ws)
	if err != nil || snap.Seq != 2 || len(snap.Agents) != 2 {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	evs, err := s.Events.EventsAfter(ws, 1, 0)
	if err != nil || len(evs) != 1 || evs[0].Seq != 2 || evs[0].Kind != agent.EventCreated || evs[0].AgentID != 2 {
		t.Fatalf("EventsAfter = %+v, %v", evs, err)
	}
}

func TestIdempotentRetryReturnsSameResultWithoutNewEvents(t *testing.T) {
	s, published, _ := open(t)
	req := agent.CreateRequest{IdempotencyKey: "same", WorkspaceID: ws, Title: "Once"}
	first := mustCreate(t, s, req)
	again := mustCreate(t, s, req)
	if first.ID != again.ID || len(*published) != 1 {
		t.Fatalf("retry created a duplicate: %+v %+v, %d events", first, again, len(*published))
	}
	req.Title = "Different"
	if _, err := s.Agents.Create(req); !errors.Is(err, apperr.Conflict) {
		t.Fatalf("reused key with different request: err = %v, want Conflict", err)
	}
	if _, err := s.Agents.Create(agent.CreateRequest{WorkspaceID: ws, Title: "No key"}); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("missing key: err = %v, want Invalid", err)
	}
}

func TestSubagentCannotExceedParentPolicy(t *testing.T) {
	s, _, _ := open(t)
	parent := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "p", Title: "Reviewer",
		Policy: &policy.Policy{Access: "ro", Review: "manual", Commit: "blocked"}})
	_, err := s.Agents.Create(agent.CreateRequest{IdempotencyKey: "c1", WorkspaceID: ws, ParentID: parent.ID,
		Title: "Writer", Policy: &policy.Policy{Access: "rw", Review: "manual", Commit: "blocked"}})
	if !errors.Is(err, apperr.Invalid) {
		t.Fatalf("escalating child: err = %v, want Invalid", err)
	}
	child := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "c2", ParentID: parent.ID, Title: "Inherits"})
	if child.Policy != parent.Policy {
		t.Fatalf("child policy = %+v, want parent's %+v", child.Policy, parent.Policy)
	}
}

func TestMessageIsAllOrNothingAndRetrySafe(t *testing.T) {
	s, published, _ := open(t)
	a := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "a", Title: "A"})
	req := agent.MessageRequest{IdempotencyKey: "m1", WorkspaceID: ws, AgentIDs: []int64{a.ID, a.ID}, Body: "hi"}
	evs, err := s.Agents.Message(req)
	if err != nil || len(evs) != 1 || evs[0].Kind != agent.EventMessage || evs[0].Seq != 2 {
		t.Fatalf("Message = %+v, %v", evs, err)
	}
	if again, err := s.Agents.Message(req); err != nil || len(again) != 1 || again[0].Seq != 2 || len(*published) != 2 {
		t.Fatalf("retry = %+v, %v; published %d, want 2", again, err, len(*published))
	}
	if _, err := s.Agents.Message(agent.MessageRequest{IdempotencyKey: "m2", WorkspaceID: ws, AgentIDs: []int64{a.ID, 99}, Body: "hi"}); !errors.Is(err, apperr.NotFound) {
		t.Fatalf("unknown recipient: err = %v, want NotFound", err)
	}
	if evs, _ := s.Events.EventsAfter(ws, 0, 0); len(evs) != 2 {
		t.Fatalf("got %d events after failed batch, want 2 (no partial write)", len(evs))
	}
}

func TestStatePersistsAcrossReopen(t *testing.T) {
	s, _, path := open(t)
	mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "a", Title: "Survives restart"})
	s.Close()
	reopened, err := backend.Open(path, backend.Options{DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	snap, err := reopened.Agents.Snapshot(ws)
	if err != nil || snap.Seq != 1 || len(snap.Agents) != 1 || snap.Agents[0].Title != "Survives restart" {
		t.Fatalf("after reopen: %+v, %v", snap, err)
	}
}

func TestCreateWithPromptRecordsFirstMessageAndSnapshotCarriesTranscript(t *testing.T) {
	s, published, _ := open(t)
	a := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "p", Prompt: "\n  Fix the composer\nDetails follow."})
	if a.Title != "Fix the composer" {
		t.Fatalf("derived title = %q", a.Title)
	}
	if len(*published) != 2 || (*published)[1].Kind != agent.EventMessage {
		t.Fatalf("want created+message events, got %+v", *published)
	}
	snap, err := s.Agents.Snapshot(ws)
	if err != nil || snap.Seq != 2 || len(snap.Transcript) != 1 || snap.Transcript[0].AgentID != a.ID {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	if _, err := s.Agents.Create(agent.CreateRequest{IdempotencyKey: "e", WorkspaceID: ws}); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("no title and no prompt: err = %v, want Invalid", err)
	}
}

func TestNoProjectNoAgents(t *testing.T) {
	s, err := backend.Open(filepath.Join(t.TempDir(), "x.db"), backend.Options{DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Without -root nothing is registered: the server's folder is not a project.
	if projects, _ := s.Projects.Projects(ws); len(projects) != 0 {
		t.Fatalf("projects = %+v", projects)
	}
	if _, err := s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Title: "x"}); err == nil || !strings.Contains(err.Error(), "Files tab") {
		t.Fatalf("Create without a project = %v", err)
	}
}

// A workspace's boards never reach the agent snapshot: its transcript holds
// only agent messages and tool calls, however many board changes happen.
func TestSnapshotHasNoBoardEvents(t *testing.T) {
	s, _, _ := open(t)
	mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "p", Prompt: "Hello"})
	b, err := s.Boards.Create(board.CreateRequest{WorkspaceID: ws, Name: "Sketch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Boards.Rename(board.RenameRequest{WorkspaceID: ws, ID: b.ID, Name: "Renamed"}); err != nil {
		t.Fatal(err)
	}
	el := json.RawMessage(`{"id":"a","version":1,"versionNonce":1,"type":"rectangle"}`)
	if _, err := s.Boards.Save(board.SaveRequest{WorkspaceID: ws, ID: b.ID, Source: "p", Elements: []json.RawMessage{el}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Boards.Delete(ws, b.ID); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Agents.Snapshot(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Transcript) != 1 {
		t.Fatalf("transcript = %d events, want the one agent message", len(snap.Transcript))
	}
	for _, e := range snap.Transcript {
		if strings.HasPrefix(e.Kind, "board.") {
			t.Errorf("snapshot carries %s", e.Kind)
		}
	}
}

// A fork takes its source's hook depth and chain, so forking an agent a hook
// started cannot get out of the loop guard. It is not "started by" the hook.
func TestForkOfAHookStartedAgentKeepsItsHookDepth(t *testing.T) {
	s, _, _ := open(t)
	hook := &agent.HookOrigin{ID: 7, Name: "Follow up", Depth: 2, Chain: "#1 → hook “Follow up”"}
	a := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "a", Prompt: "go", Hook: hook})
	if a.HookDepth != 2 || a.StartedByHook != 7 {
		t.Fatalf("hook-started agent = %+v", a)
	}
	f, err := s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "f", WorkspaceID: ws, SourceID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	if f.ForkOf != a.ID || f.HookDepth != 2 || f.HookChain != hook.Chain || f.StartedByHook != 0 || f.StartedByHookName != "" {
		t.Fatalf("fork = %+v", f)
	}
	// A fork of a hand-started agent stays at 0.
	b := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "b", Prompt: "go"})
	g, err := s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "g", WorkspaceID: ws, SourceID: b.ID})
	if err != nil || g.HookDepth != 0 || g.HookChain != "" {
		t.Fatalf("fork of a hand-started agent = %+v, %v", g, err)
	}
}
