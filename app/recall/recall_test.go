package recall_test

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/recall"
	"github.com/devark28/xhaos/app/workspace"
)

const ws = workspace.DefaultID

// fakeEmbedder maps each word to a dimension, folding the words of a
// synonym group onto one: "storage" finds "sqlite" without sharing a word,
// which a keyword search cannot.
type fakeEmbedder struct{ calls int }

var synonyms = map[string]string{"sqlite": "storage", "database": "storage", "db": "storage", "persist": "storage"}

func (f *fakeEmbedder) Model() string { return "fake" }

func (f *fakeEmbedder) Embed(_ context.Context, texts []string, _ bool) ([][]float32, error) {
	f.calls++
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, 64)
		for _, w := range strings.Fields(strings.ToLower(t)) {
			w = strings.Trim(w, ".,:;!?\"'()")
			if s, ok := synonyms[w]; ok {
				w = s
			}
			h := fnv.New32a()
			h.Write([]byte(w))
			v[h.Sum32()%64]++
		}
		out[i] = v
	}
	return out, nil
}

type env struct {
	s     *backend.Services
	store *recall.Store
	ix    *recall.Indexer
	tools *recall.Tools
}

func setup(t *testing.T, emb recall.Embedder, backfill bool) *env {
	t.Helper()
	dir := t.TempDir()
	s, err := backend.Open(filepath.Join(dir, "xhaos.db"), backend.Options{Root: t.TempDir(), DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	model := ""
	if emb != nil {
		model = emb.Model()
	}
	store, err := recall.OpenStore(filepath.Join(dir, "recall.db"), model)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ix := recall.NewIndexer(s.DB(), store, emb, backfill)
	return &env{s: s, store: store, ix: ix, tools: recall.NewTools(s.DB(), agent.NewStore(s.DB(), nil), ix)}
}

func (e *env) agent(t *testing.T, key string, projectID int64) agent.Agent {
	t.Helper()
	a, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: key, WorkspaceID: ws, Title: key, ProjectID: projectID})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *env) say(t *testing.T, id int64, from, body string) {
	t.Helper()
	if err := agent.NewStore(e.s.DB(), nil).Append(ws, id, agent.MessageData{From: from, Body: body}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) sync(t *testing.T) {
	t.Helper()
	if err := e.ix.Sync(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
}

func (e *env) run(t *testing.T, a agent.Agent, name string, in map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(in)
	call, err := e.tools.Prepare(ws, a, llm.ToolCall{ID: "c", Name: name, Input: raw})
	if err != nil {
		return "", err
	}
	if call.Effect != "read" {
		t.Fatalf("%s effect = %q, want read (no approval)", name, call.Effect)
	}
	return e.tools.Execute(context.Background(), ws, a, call)
}

func agents(hits []recall.Hit) []int64 {
	var out []int64
	for _, h := range hits {
		out = append(out, h.Agent)
	}
	return out
}

// Search sees the agent's own history, or with scope project every agent's
// in its project, never another project's.
func TestSearchScopeIsSelfOrProject(t *testing.T) {
	e := setup(t, nil, false)
	other, err := project.NewService(e.s.DB()).Add(project.AddRequest{WorkspaceID: ws, Path: t.TempDir(), Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	a := e.agent(t, "a", 0)
	sib := e.agent(t, "sib", a.ProjectID)
	far := e.agent(t, "far", other.ID)
	if sib.ProjectID != a.ProjectID || far.ProjectID == a.ProjectID {
		t.Fatalf("projects: a %d sib %d far %d", a.ProjectID, sib.ProjectID, far.ProjectID)
	}
	e.say(t, a.ID, agent.FromAgent, "I renamed the flag to -recall-url in main.go.")
	e.say(t, sib.ID, agent.FromAgent, "The recall-url flag needs a socket path.")
	e.say(t, far.ID, agent.FromAgent, "Another project also mentions recall-url.")
	e.sync(t)

	self, err := e.run(t, a, "history_search", map[string]any{"query": "recall-url"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(self, fmt.Sprintf("#%d seq", a.ID)) || strings.Contains(self, fmt.Sprintf("#%d seq", sib.ID)) {
		t.Fatalf("self search:\n%s", self)
	}
	if !strings.Contains(self, "keyword search only") {
		t.Fatalf("no embedder, but the answer does not say keyword only:\n%s", self)
	}
	proj, err := e.run(t, a, "history_search", map[string]any{"query": "recall-url", "scope": "project"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(proj, fmt.Sprintf("#%d seq", sib.ID)) || strings.Contains(proj, fmt.Sprintf("#%d seq", far.ID)) {
		t.Fatalf("project search:\n%s", proj)
	}
	if _, err := e.run(t, a, "history_read", map[string]any{"agent": far.ID, "seq": 1}); err == nil {
		t.Fatal("history_read read an agent of another project")
	}
	if _, err := e.run(t, a, "history_search", map[string]any{"query": "x", "scope": "workspace"}); err == nil {
		t.Fatal("scope workspace accepted")
	}
}

// A fork's own history is its source's up to the fork point, then its own:
// what the source said after the fork is not the fork's.
func TestForkSearchesItsSourceUpToTheForkPoint(t *testing.T) {
	e := setup(t, nil, false)
	src := e.agent(t, "src", 0)
	e.say(t, src.ID, agent.FromOwner, "Use the separate recall database.")
	e.say(t, src.ID, agent.FromAgent, "Agreed: recall database beside the main one.")
	f, err := e.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "f", WorkspaceID: ws, SourceID: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	e.say(t, src.ID, agent.FromAgent, "After the fork: recall database is now int8.")
	e.say(t, f.ID, agent.FromAgent, "In the fork: recall database stays float32.")
	e.sync(t)

	sc := recall.Scope{}
	lin, err := agent.NewStore(e.s.DB(), nil).Lineage(ws, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range lin {
		sc[s[0]] = s[1]
	}
	hits, _, err := e.store.Search(context.Background(), ws, nil, recall.Query{Text: "recall database", Scope: sc, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, h := range hits {
		texts = append(texts, h.Text)
	}
	got := strings.Join(texts, "\n")
	if !strings.Contains(got, "separate recall database") || !strings.Contains(got, "In the fork") || strings.Contains(got, "After the fork") {
		t.Fatalf("fork's hits (%v):\n%s", agents(hits), got)
	}
	// The tool's default scope is the same: the fork's own line.
	out, err := e.run(t, f, "history_search", map[string]any{"query": "recall database"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, fmt.Sprintf("#%d seq", src.ID)) || strings.Contains(out, "After the fork") {
		t.Fatalf("fork's self search:\n%s", out)
	}
}

// With an embedder, a search finds by meaning what shares no word with the
// query, and says how it found each hit.
func TestSearchFindsByMeaning(t *testing.T) {
	emb := &fakeEmbedder{}
	e := setup(t, emb, false)
	a := e.agent(t, "a", 0)
	e.sync(t) // recall starts here: what comes after is embedded
	e.say(t, a.ID, agent.FromAgent, "We keep everything in SQLite, one connection.")
	e.say(t, a.ID, agent.FromAgent, "The button turns blue on hover.")
	e.sync(t)

	out, err := e.run(t, a, "history_search", map[string]any{"query": "storage"})
	if err != nil {
		t.Fatal(err)
	}
	first := strings.SplitN(out[strings.Index(out, "\n#")+1:], "\n\n", 2)[0]
	if !strings.Contains(first, "SQLite") || !strings.Contains(first, "meaning") {
		t.Fatalf("meaning search:\n%s", out)
	}
	if strings.Contains(out, "keyword search only") {
		t.Fatalf("embedder set, answer says keyword only:\n%s", out)
	}
}

// Fusion is per message: a long message whose chunks are found by meaning
// and by its words is one hit, found by both, ahead of a message only the
// meaning half found.
func TestHybridFusesByMessage(t *testing.T) {
	e := setup(t, &fakeEmbedder{}, false)
	a := e.agent(t, "a", 0)
	e.sync(t)
	filler := strings.Repeat("lorem ", 250)
	e.say(t, a.ID, agent.FromAgent, "We keep everything in SQLite. "+filler+filler+"The flag is called zebra.")
	e.say(t, a.ID, agent.FromAgent, "The database has one connection.")
	e.sync(t)

	hits, semantic, err := e.store.Search(context.Background(), ws, &fakeEmbedder{}, recall.Query{Text: "storage zebra", Scope: recall.Scope{a.ID: 0}, Limit: 5})
	if err != nil || !semantic {
		t.Fatalf("search: semantic %v, err %v", semantic, err)
	}
	if len(hits) != 2 {
		t.Fatalf("want one hit per message (2), got %d: %+v", len(hits), hits)
	}
	if hits[0].Via != "both" || !strings.Contains(hits[0].Text, "lorem") || hits[1].Via != "meaning" {
		t.Fatalf("hits: %s %q / %s %q", hits[0].Via, hits[0].Text[:40], hits[1].Via, hits[1].Text)
	}
}

// What was in the log before recall began is searchable by keyword at once,
// but embedded only with backfill.
func TestBackfillEmbedsTheOldLog(t *testing.T) {
	for _, backfill := range []bool{false, true} {
		emb := &fakeEmbedder{}
		e := setup(t, emb, backfill)
		a := e.agent(t, "a", 0)
		e.say(t, a.ID, agent.FromAgent, "Old turn about the classifier socket.")
		e.sync(t)
		st := e.ix.Status(ws)
		want := 0
		if backfill {
			want = st.Chunks
		}
		if st.Chunks == 0 || st.Embedded != want {
			t.Fatalf("backfill %v: status %+v, want %d embedded", backfill, st, want)
		}
		out, err := e.run(t, a, "history_search", map[string]any{"query": "classifier socket"})
		if err != nil || !strings.Contains(out, "Old turn") {
			t.Fatalf("backfill %v: keyword search of the old log: %v\n%s", backfill, err, out)
		}
	}
}

// Secrets are scrubbed before indexing, and tool calls and results are
// indexed (a file an agent edited can be found by its path).
func TestIndexScrubsAndCoversToolCalls(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	st := agent.NewStore(e.s.DB(), nil)
	in, _ := json.Marshal(map[string]any{"path": "app/recall/store.go", "old_string": "x", "new_string": "y"})
	if err := st.Append(ws, a.ID, agent.MessageData{From: agent.FromAgent, Body: "token is ghp_abcdefghijklmnopqrstuvwxyz0123456789", Calls: []llm.ToolCall{{ID: "1", Name: "edit_file", Input: in}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Append(ws, a.ID, agent.MessageData{From: agent.FromTool, Results: []llm.ToolResult{{CallID: "1", Content: "Edited app/recall/store.go."}}}); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	out, err := e.run(t, a, "history_search", map[string]any{"query": "ghp_abcdefghijklmnopqrstuvwxyz0123456789"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "ghp_abcdefghijklmnopqrstuvwxyz0123456789") {
		t.Fatalf("a secret was indexed:\n%s", out)
	}
	out, err = e.run(t, a, "history_search", map[string]any{"query": "recall/store.go"})
	if err != nil || !strings.Contains(out, "edit_file") {
		t.Fatalf("tool call not found by path: %v\n%s", err, out)
	}
}

// history_read shows the hit with turns around it, marking the hit.
func TestHistoryReadAroundAHit(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	words := []string{"", "one", "two", "three", "four", "five", "six"}
	for i := 1; i <= 6; i++ {
		e.say(t, a.ID, agent.FromAgent, fmt.Sprintf("turn number %d is %s", i, words[i]))
	}
	e.sync(t)
	hits, _, err := e.store.Search(context.Background(), ws, nil, recall.Query{Text: "four", Scope: recall.Scope{a.ID: 0}, Limit: 1})
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Text, "turn number 4") {
		t.Fatalf("hits %+v %v", hits, err)
	}
	out, err := e.run(t, a, "history_read", map[string]any{"agent": a.ID, "seq": hits[0].Seq, "before": 1, "after": 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"turn number 3", "turn number 4", "turn number 5", "◀"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "turn number 2") || strings.Contains(out, "turn number 6") {
		t.Fatalf("read too far:\n%s", out)
	}
}

// Vectors of another model do not compare: reopening recall.db with a new
// model drops them, and the chunks are embedded again.
func TestModelChangeReembeds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "recall.db")
	s, err := backend.Open(filepath.Join(dir, "xhaos.db"), backend.Options{Root: t.TempDir(), DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, _ := s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Title: "a"})
	agent.NewStore(s.DB(), nil).Append(ws, a.ID, agent.MessageData{From: agent.FromAgent, Body: "hello"})
	for i, model := range []string{"fake", "other"} {
		store, err := recall.OpenStore(path, model)
		if err != nil {
			t.Fatal(err)
		}
		emb := &renamed{model: model}
		ix := recall.NewIndexer(s.DB(), store, emb, true)
		if err := ix.Sync(context.Background(), ws); err != nil {
			t.Fatal(err)
		}
		if st := ix.Status(ws); st.Embedded != 1 || emb.calls != 1 {
			t.Fatalf("open %d (%s): status %+v, embed calls %d", i, model, st, emb.calls)
		}
		store.Close()
	}
}

type renamed struct {
	fakeEmbedder
	model string
}

func (r *renamed) Model() string { return r.model }
