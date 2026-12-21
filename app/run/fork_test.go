package run_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/run"
	"github.com/devark28/xhaos/app/secret"
	"github.com/devark28/xhaos/app/tool"
)

// turnsOf returns the model requests made for agent id (its system prompt
// names it).
func (h *harness) turnsOf(id int64) []llm.Turn {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	var out []llm.Turn
	for _, t := range h.fake.turns {
		if strings.HasPrefix(t.System, fmt.Sprintf("You are agent #%d ", id)) {
			out = append(out, t)
		}
	}
	return out
}

// A fork starts with its source's conversation, read in place. A call the
// source still has open (here a question waiting for the owner) is not run
// again in the fork: it gets a "not run here" result, and the question stays
// the source's to be answered.
func TestForkSharesHistoryAndLeavesInFlightCallsToTheSource(t *testing.T) {
	ask := tc("q", "ask_user", map[string]any{"questions": []any{map[string]any{"prompt": "Which database?"}}})
	h := setup(t, toolModel([]llm.ToolCall{ask}))
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1", "m2"}})
	auto := policy.Policy{Access: "rw", Review: "auto", Commit: "allowed"}
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "go", Provider: "f", Model: "m1", Policy: &auto})
	h.waitStatus(t, a.ID, agent.StatusAttention)

	// Grants of every kind stay with the source.
	h.s.Secrets.Save(secret.SaveRequest{WorkspaceID: ws, Name: "TOKEN", Value: "abcd1234", Hosts: []string{"api.example.com"}})
	if _, err := h.s.Secrets.Grant(secret.GrantRequest{WorkspaceID: ws, Name: "TOKEN", AgentID: a.ID, Mode: secret.Ask}); err != nil {
		t.Fatal(err)
	}
	if err := agent.NewStore(h.s.DB(), nil).SetDanger(ws, a.ID, &agent.Danger{Until: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	f, err := h.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "f", WorkspaceID: ws, SourceID: a.ID, Prompt: "try another way", Model: "m2", Provider: "f"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(t, f.ID, agent.StatusComplete)
	if f.ForkOf != a.ID || f.ForkSeq == 0 || f.ParentID != 0 || f.Policy != auto || f.Model != "m2" || f.ProjectID != a.ProjectID || f.Danger != nil {
		t.Fatalf("fork = %+v", f)
	}
	if !strings.HasPrefix(f.Title, fmt.Sprintf("Fork of #%d: ", a.ID)) {
		t.Fatalf("fork title = %q", f.Title)
	}
	turns := h.turnsOf(f.ID)
	if len(turns) != 1 {
		t.Fatalf("fork made %d model calls", len(turns))
	}
	msgs := turns[0].Messages
	if len(msgs) != 4 || msgs[0].Text != "go" || len(msgs[1].Calls) != 1 || msgs[1].Calls[0].ID != "q" ||
		len(msgs[2].Results) != 1 || !msgs[2].Results[0].IsError || !strings.Contains(msgs[2].Results[0].Content, "Not run here") || msgs[3].Text != "try another way" {
		t.Fatalf("fork saw %+v", msgs)
	}
	if !strings.Contains(turns[0].System, fmt.Sprintf("You are a fork of agent #%d", a.ID)) {
		t.Fatalf("fork system prompt does not say so: %q", turns[0].System)
	}
	if got := h.tools(t, f.ID); len(got) != 0 {
		t.Fatalf("the fork ran or queued its source's calls: %+v", got)
	}
	if st := h.tools(t, a.ID)["q"]; st.State != agent.ToolPending {
		t.Fatalf("source's question = %+v", st)
	}
	v, err := h.s.Secrets.Secrets(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range v {
		for _, g := range s.Grants {
			if g.AgentID == f.ID {
				t.Fatalf("secret grant copied to the fork: %+v", g)
			}
		}
	}

	// The source goes on as before; the fork does not see what it does next.
	if _, err := h.s.Agents.Answer(agent.AnswerRequest{IdempotencyKey: "ans", WorkspaceID: ws, AgentID: a.ID, CallID: "q", Answers: map[string]tool.Answer{"q1": {Text: "SQLite"}}}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if got := h.lastReply(t); !strings.Contains(got, "SQLite") {
		t.Fatalf("source saw %q", got)
	}
	fork, _ := agent.NewStore(h.s.DB(), nil).Messages(ws, f.ID)
	for _, m := range fork {
		if strings.Contains(m.Body, "SQLite") {
			t.Fatalf("the fork sees the source's later turns: %+v", m)
		}
	}
}

// A fork can start at an earlier message, and a fork of a fork reads
// through both sources.
func TestForkAtAnEarlierPointAndForkOfAFork(t *testing.T) {
	h := setup(t, func(turn llm.Turn) (llm.Result, error) {
		return llm.Result{Text: "re: " + turn.Messages[len(turn.Messages)-1].Text, StopReason: "end_turn"}, nil
	})
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}})
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "one", Provider: "f", Model: "m1"})
	h.waitStatus(t, a.ID, agent.StatusComplete)
	store := agent.NewStore(h.s.DB(), nil)
	first, _ := store.Messages(ws, a.ID)
	h.events = nil
	h.s.Agents.Message(agent.MessageRequest{IdempotencyKey: "m", WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: "two"})
	h.waitStatus(t, a.ID, agent.StatusComplete)

	// The seq of "re: one".
	evs, _ := h.s.Events.EventsAfter(ws, 0, 0)
	var at int64
	for _, e := range evs {
		if e.AgentID == a.ID && e.Kind == agent.EventMessage && strings.Contains(string(e.Data), `"re: one"`) {
			at = e.Seq
		}
	}
	if len(first) != 2 || at == 0 {
		t.Fatalf("source = %+v, at %d", first, at)
	}
	if _, err := h.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "bad", WorkspaceID: ws, SourceID: a.ID, At: 1}); err == nil {
		t.Fatal("forked at an event that is not a message")
	}
	f, err := h.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "f", WorkspaceID: ws, SourceID: a.ID, At: at, Prompt: "three"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(t, f.ID, agent.StatusComplete)
	g, err := h.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "g", WorkspaceID: ws, SourceID: f.ID, Prompt: "four"})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(t, g.ID, agent.StatusComplete)
	var bodies []string
	msgs, _ := store.Messages(ws, g.ID)
	for _, m := range run.Conversation(msgs) {
		bodies = append(bodies, m.Body)
	}
	if got := strings.Join(bodies, "|"); got != "one|re: one|three|re: three|four|re: four" {
		t.Fatalf("fork of fork conversation = %q", got)
	}
	lin, _ := store.Lineage(ws, g.ID)
	if len(lin) != 3 || lin[0] != [2]int64{g.ID, 0} || lin[1] != [2]int64{f.ID, g.ForkSeq} || lin[2] != [2]int64{a.ID, at} {
		t.Fatalf("lineage = %v", lin)
	}
	// Without a task a fork waits for the owner.
	idle, _ := h.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "i", WorkspaceID: ws, SourceID: a.ID})
	time.Sleep(50 * time.Millisecond)
	if len(h.turnsOf(idle.ID)) != 0 {
		t.Fatal("a fork without a task started a turn")
	}
}

// A brief fork starts from a summary record over all but the last turns.
func TestBriefFork(t *testing.T) {
	h := setup(t, toolModel())
	store := agent.NewStore(h.s.DB(), nil)
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Title: "long"})
	for i := 0; i < 20; i++ {
		store.Append(ws, a.ID, agent.MessageData{From: agent.FromOwner, Body: fmt.Sprintf("q%d", i)})
		store.Append(ws, a.ID, agent.MessageData{From: agent.FromAgent, Body: fmt.Sprintf("a%d", i), Seen: 2*i + 1})
	}
	f, err := h.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "f", WorkspaceID: ws, SourceID: a.ID, Brief: true})
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := store.Messages(ws, f.ID)
	last := msgs[len(msgs)-1]
	if last.From != agent.FromCompaction || last.Covers != 32 || last.Seen != 40 || !strings.Contains(last.Body, "history_search") {
		t.Fatalf("brief record = %+v", last)
	}
	raw, _ := json.Marshal(last)
	if strings.Contains(string(raw), "q31") {
		t.Fatalf("summary carries turns: %s", raw)
	}
	// Too short to leave anything out: no record.
	b, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "b", WorkspaceID: ws, Title: "short"})
	store.Append(ws, b.ID, agent.MessageData{From: agent.FromOwner, Body: "hi"})
	g, _ := h.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "g", WorkspaceID: ws, SourceID: b.ID, Brief: true})
	if msgs, _ := store.Messages(ws, g.ID); msgs[len(msgs)-1].From == agent.FromCompaction {
		t.Fatal("a brief record for a short conversation")
	}
}

// A fork's system prompt says where to learn how to make its worktree: a
// skill about worktrees if there is one, else the project's own convention
// file, never the inherited history.
func TestForkPromptPointsToTheWorktreeConvention(t *testing.T) {
	root := t.TempDir()
	h := setupIn(t, root, func(turn llm.Turn) (llm.Result, error) {
		return llm.Result{Text: "ok", StopReason: "end_turn"}, nil
	})
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}})
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "work", Provider: "f", Model: "m1"})
	h.waitStatus(t, a.ID, agent.StatusComplete)
	system := func(key string) string {
		f, err := h.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: key, WorkspaceID: ws, SourceID: a.ID, Prompt: "go"})
		if err != nil {
			t.Fatal(err)
		}
		h.waitStatus(t, f.ID, agent.StatusComplete)
		turns := h.turnsOf(f.ID)
		return turns[len(turns)-1].System
	}
	if got := system("none"); !strings.Contains(got, "documents no convention") {
		t.Fatalf("no convention: %q", got)
	}
	os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Work in a git worktree under .wt/<branch>.\n"), 0o644)
	if got := system("doc"); !strings.Contains(got, "follow the project's convention in AGENTS.md") {
		t.Fatalf("AGENTS.md: %q", got)
	}
	dir := filepath.Join(root, ".claude", "skills", "feature-branch")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: feature-branch\ndescription: Start a feature branch in its own git worktree.\n---\nSteps."), 0o644)
	if got := system("skill"); !strings.Contains(got, `load the skill "feature-branch" with skill_read`) {
		t.Fatalf("skill: %q", got)
	}
}

// A brief record keeps the files line compact writes (from the log, last in
// the body), so the next compaction strips only that line and not the note.
func TestBriefForkListsAttachedFilesLast(t *testing.T) {
	src := agent.Agent{ID: 3}
	old := "earlier summary\n\nAttached files you can still read with read_attachment (name, id): old.txt (f0)"
	history := []agent.MessageData{
		{From: agent.FromOwner, Body: "q0", Attachments: []attachment.Ref{{ID: "f0", Name: "old.txt", Type: "text/plain"}}},
		{From: agent.FromAgent, Body: "a0", Seen: 1},
		{From: agent.FromCompaction, Body: old, Covers: 2, Seen: 2},
	}
	for i := 1; i < 20; i++ {
		m := agent.MessageData{From: agent.FromOwner, Body: fmt.Sprintf("q%d", i)}
		if i == 3 {
			m.Attachments = []attachment.Ref{{ID: "f3", Name: "notes.md", Type: "text/markdown"}}
		}
		history = append(history, m, agent.MessageData{From: agent.FromAgent, Body: fmt.Sprintf("a%d", i), Seen: 2*i + 1})
	}
	rec, ok := run.BriefFork(src, 99, history)
	if !ok {
		t.Fatal("no brief record")
	}
	mark := "\n\nAttached files you can still read with read_attachment (name, id): "
	i := strings.LastIndex(rec.Body, mark)
	if i < 0 || strings.Count(rec.Body, mark) != 1 {
		t.Fatalf("files line missing or doubled:\n%s", rec.Body)
	}
	if got := rec.Body[i+len(mark):]; got != "old.txt (f0); notes.md (f3)" {
		t.Fatalf("files line = %q", got)
	}
	if !strings.Contains(rec.Body[:i], "earlier summary") || !strings.Contains(rec.Body[:i], "history_search") {
		t.Fatalf("summary or note not before the files line:\n%s", rec.Body)
	}
}
