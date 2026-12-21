package recall_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/recall"
	"github.com/devark28/xhaos/app/sqlitedb"
)

func (e *env) post(t *testing.T, id int64, m agent.MessageData) {
	t.Helper()
	if err := agent.NewStore(e.s.DB(), nil).Append(ws, id, m); err != nil {
		t.Fatal(err)
	}
}

func call(id, name string, in map[string]any) llm.ToolCall {
	raw, _ := json.Marshal(in)
	return llm.ToolCall{ID: id, Name: name, Input: raw}
}

// work is a short session: the owner asks, the agent runs a command,
// writes a file and asks a question, and the results come back.
func (e *env) work(t *testing.T, a agent.Agent) {
	t.Helper()
	e.say(t, a.ID, agent.FromOwner, "Please fix the deploy script.")
	e.post(t, a.ID, agent.MessageData{From: agent.FromAgent, Body: "Running the deploy tests first.", Calls: []llm.ToolCall{
		call("b1", "bash", map[string]any{"command": "go test ./deploy"}),
		call("w1", "write_file", map[string]any{"path": "deploy.sh", "content": "echo deploy"}),
		call("q1", "ask_user", map[string]any{"questions": "Deploy to staging?"}),
	}})
	e.post(t, a.ID, agent.MessageData{From: agent.FromTool, Results: []llm.ToolResult{
		{CallID: "b1", Content: "ok deploy 0.2s"},
		{CallID: "w1", Content: "wrote deploy.sh"},
		{CallID: "q1", Content: "Yes, staging deploy first."},
	}})
	e.sync(t)
}

// hitLines are the "#agent seq N · kind ..." lines of a search answer.
func hitLines(out string) []string {
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "#") && strings.Contains(l, " seq ") {
			lines = append(lines, l)
		}
	}
	return lines
}

// Each entry is labelled by kind, and kind narrows a search to it: a
// command is bash, a file write is write, an ask_user reply is an answer,
// not a plain result.
func TestKindNarrowsSearch(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	e.work(t, a)

	// A hit is one message, shown by its best chunk of the kinds asked.
	for _, c := range []struct {
		kind, want, not, label string
	}{
		{"bash", "go test ./deploy", "deploy.sh", "· bash ·"},
		{"write", "path: deploy.sh", "go test", "· write ·"},
		{"answer", "staging deploy first", "ok deploy", "· answer ·"},
		{"result", "deploy", "staging deploy first", ", untrusted ·"},
		{"owner", "fix the deploy script", "Running", "· owner ·"},
		{"agent", "Running the deploy tests", "fix the deploy", "· agent ·"},
	} {
		out, err := e.run(t, a, "history_search", map[string]any{"query": "deploy", "kind": c.kind})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, c.want) || strings.Contains(out, c.not) || !strings.Contains(out, c.label) {
			t.Errorf("kind %s:\n%s", c.kind, out)
		}
	}
	// Several kinds at once: the owner's message and the answer, nothing else.
	out, err := e.run(t, a, "history_search", map[string]any{"query": "deploy", "kind": []string{"owner", "answer"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "fix the deploy script") || !strings.Contains(out, "staging deploy first") || len(hitLines(out)) != 2 {
		t.Errorf("kind owner, answer:\n%s", out)
	}
}

// last N lists the newest matching entries, newest first; with no query
// every entry of the kind matches.
func TestLastListsTheNewest(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	for i, n := range []string{"one", "two", "three", "four"} {
		e.post(t, a.ID, agent.MessageData{From: agent.FromAgent, Calls: []llm.ToolCall{call(fmt.Sprint("b", i), "bash", map[string]any{"command": fmt.Sprintf("echo step%d", i+1)})}})
		e.say(t, a.ID, agent.FromAgent, fmt.Sprintf("Step %s done.", n))
	}
	e.sync(t)

	out, err := e.run(t, a, "history_search", map[string]any{"last": 2, "kind": "bash"})
	if err != nil {
		t.Fatal(err)
	}
	lines := hitLines(out)
	if len(lines) != 2 || !strings.Contains(out, "step4") || !strings.Contains(out, "step3") || strings.Contains(out, "step2") {
		t.Fatalf("last 2 bash:\n%s", out)
	}
	if strings.Index(out, "step4") > strings.Index(out, "step3") {
		t.Fatalf("last 2 bash not newest first:\n%s", out)
	}
	// With a query, only entries with every word.
	out, err = e.run(t, a, "history_search", map[string]any{"last": 5, "query": "Step two"})
	if err != nil {
		t.Fatal(err)
	}
	if lines := hitLines(out); len(lines) != 1 || !strings.Contains(out, "Step two done") {
		t.Fatalf("last with query:\n%s", out)
	}
	if _, err := e.run(t, a, "history_search", map[string]any{"last": 51}); err == nil {
		t.Fatal("last 51 accepted")
	}
}

// seq_from, seq_to and since narrow a search to a stretch of the history.
func TestWindowNarrowsSearch(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	e.say(t, a.ID, agent.FromAgent, "First note about the flag.")
	e.say(t, a.ID, agent.FromAgent, "Second note about the flag.")
	time.Sleep(20 * time.Millisecond)
	mid := time.Now().UTC()
	time.Sleep(20 * time.Millisecond)
	e.say(t, a.ID, agent.FromAgent, "Third note about the flag.")
	e.sync(t)

	all, err := e.run(t, a, "history_search", map[string]any{"query": "flag"})
	if err != nil {
		t.Fatal(err)
	}
	var seqs []int64
	for _, l := range hitLines(all) {
		var ag, seq int64
		fmt.Sscanf(l, "#%d seq %d", &ag, &seq)
		seqs = append(seqs, seq)
	}
	if len(seqs) != 3 {
		t.Fatalf("all:\n%s", all)
	}
	first, third := min(seqs[0], seqs[1], seqs[2]), max(seqs[0], seqs[1], seqs[2])

	cases := []struct {
		in   map[string]any
		want []string
	}{
		{map[string]any{"seq_from": first + 1}, []string{"Second", "Third"}},
		{map[string]any{"seq_to": third - 1}, []string{"First", "Second"}},
		{map[string]any{"seq_from": first + 1, "seq_to": third - 1}, []string{"Second"}},
		{map[string]any{"since": mid.Format(time.RFC3339Nano)}, []string{"Third"}},
		{map[string]any{"since": "1h"}, []string{"First", "Second", "Third"}},
	}
	for _, c := range cases {
		c.in["query"] = "flag"
		out, err := e.run(t, a, "history_search", c.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(hitLines(out)); got != len(c.want) {
			t.Errorf("%v: %d hits, want %v:\n%s", c.in, got, c.want, out)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w+" note") {
				t.Errorf("%v: no %s:\n%s", c.in, w, out)
			}
		}
	}
	out, err := e.run(t, a, "history_search", map[string]any{"query": "flag", "since": time.Now().Add(time.Hour).UTC().Format("2006-01-02 15:04")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "No matches") || !strings.Contains(out, "Widen") {
		t.Fatalf("future since:\n%s", out)
	}
	for _, bad := range []map[string]any{
		{"query": "flag", "since": "yesterday"},
		{"query": "flag", "seq_from": 9, "seq_to": 3},
		{"query": "flag", "kind": "commit"},
	} {
		if _, err := e.run(t, a, "history_search", bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// By default, of two matches as good as each other the newer comes first;
// a clearly better older match still wins.
func TestRecencyBreaksCloseMatches(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	e.say(t, a.ID, agent.FromAgent, "The cache key is the model name.")
	e.say(t, a.ID, agent.FromAgent, "The cache key is the model name.")
	e.sync(t)
	out, err := e.run(t, a, "history_search", map[string]any{"query": "cache key"})
	if err != nil {
		t.Fatal(err)
	}
	lines := hitLines(out)
	if len(lines) != 2 {
		t.Fatalf("two equal matches:\n%s", out)
	}
	var s0, s1, ag int64
	fmt.Sscanf(lines[0], "#%d seq %d", &ag, &s0)
	fmt.Sscanf(lines[1], "#%d seq %d", &ag, &s1)
	if s0 < s1 {
		t.Fatalf("older first among equal matches:\n%s", out)
	}

	emb := &fakeEmbedder{}
	e = setup(t, emb, false)
	a = e.agent(t, "a", 0)
	e.sync(t)
	e.say(t, a.ID, agent.FromAgent, "Storage: sqlite database, one connection, persist on disk.")
	e.say(t, a.ID, agent.FromAgent, "The button colour; also a db.")
	e.sync(t)
	out, err = e.run(t, a, "history_search", map[string]any{"query": "storage"})
	if err != nil {
		t.Fatal(err)
	}
	if lines := hitLines(out); len(lines) == 0 || !strings.Contains(out[strings.Index(out, lines[0]):], "sqlite database") || strings.Index(out, "sqlite") > strings.Index(out, "button") {
		t.Fatalf("better older match lost to a newer weak one:\n%s", out)
	}
}

// history_read without a seq lists the newest turns of a window, oldest
// first, only the parts of the kinds asked.
func TestReadWindow(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	e.work(t, a)
	e.say(t, a.ID, agent.FromAgent, "Done: the deploy script is fixed.")
	e.sync(t)

	out, err := e.run(t, a, "history_read", map[string]any{"kind": "write"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "write_file") || strings.Contains(out, "go test") || strings.Contains(out, "Running the deploy tests") {
		t.Fatalf("read kind write:\n%s", out)
	}
	out, err = e.run(t, a, "history_read", map[string]any{"last": 2})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "--- #") != 2 || !strings.Contains(out, "Done: the deploy") || strings.Contains(out, "Please fix") {
		t.Fatalf("read last 2:\n%s", out)
	}
	if strings.Index(out, "staging deploy first") > strings.Index(out, "Done: the deploy") {
		t.Fatalf("read last 2 not oldest first:\n%s", out)
	}
	if _, err := e.run(t, a, "history_read", map[string]any{"seq": 3, "kind": "bash"}); err == nil {
		t.Fatal("history_read took a seq and a window")
	}
}

// A recall.db from before kinds were indexed is dropped and rebuilt (it is
// all derived from the logs), not left failing every insert.
func TestOldRecallDBIsRebuilt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recall.db")
	db, err := sqlitedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE chunks (id INTEGER PRIMARY KEY, workspace_id TEXT NOT NULL, agent_id INTEGER NOT NULL, seq INTEGER NOT NULL, part INTEGER NOT NULL, role TEXT NOT NULL, at TEXT NOT NULL, text TEXT NOT NULL);
		INSERT INTO chunks VALUES (1, 'w', 1, 1, 0, 'agent', '', 'old');
		CREATE TABLE progress (workspace_id TEXT PRIMARY KEY, seq INTEGER NOT NULL, start_seq INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := recall.OpenStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err = sqlitedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM chunks WHERE kind = ''`).Scan(&n); err != nil {
		t.Fatalf("no kind column after migrate: %v", err)
	}
	if n != 0 {
		t.Fatalf("old rows kept: %d", n)
	}
}

// A big result is found by its tool and size, its hit says how long it is,
// and history_read reads it in full, a part at a time.
func TestBigResultsBySizeAndInParts(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	var big strings.Builder
	for i := 0; big.Len() < 30_000; i++ {
		fmt.Fprintf(&big, "line %05d of the build log\n", i)
	}
	full := strings.TrimSpace(big.String())
	e.post(t, a.ID, agent.MessageData{From: agent.FromAgent, Calls: []llm.ToolCall{
		call("b1", "bash", map[string]any{"command": "make build"}),
		call("r1", "read_file", map[string]any{"path": "build.log"}),
	}})
	e.post(t, a.ID, agent.MessageData{From: agent.FromTool, Results: []llm.ToolResult{
		{CallID: "b1", Content: "build ok"},
		{CallID: "r1", Content: full},
	}})
	e.sync(t)

	out, err := e.run(t, a, "history_search", map[string]any{"query": "build", "kind": "result", "min_chars": 8000})
	if err != nil {
		t.Fatal(err)
	}
	lines := hitLines(out)
	if len(lines) != 1 || !strings.Contains(lines[0], "result 2 of read_file, untrusted") || !strings.Contains(lines[0], fmt.Sprintf("· %s chars ·", commas(len(full)))) {
		t.Fatalf("min_chars 8000:\n%s", out)
	}
	var ag, seq int64
	fmt.Sscanf(lines[0], "#%d seq %d", &ag, &seq)
	// tool narrows to one tool: bash's small result, not the big one.
	out, err = e.run(t, a, "history_search", map[string]any{"query": "build", "tool": "bash", "kind": "result"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "build ok") || strings.Contains(out, "line 00000") {
		t.Fatalf("tool bash:\n%s", out)
	}
	out, err = e.run(t, a, "history_search", map[string]any{"query": "build", "kind": "result", "max_chars": 100})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "build ok") || strings.Contains(out, "line 00000") {
		t.Fatalf("max_chars 100:\n%s", out)
	}

	// Around the seq, the result is clipped and says how to read it all.
	out, err = e.run(t, a, "history_read", map[string]any{"seq": seq, "before": 0, "after": 0})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "← [2] [tool result, untrusted] read_file") || !strings.Contains(out, fmt.Sprintf("{seq: %d, result: 2}", seq)) || strings.Contains(out, "line 01000") {
		t.Fatalf("around the big result:\n%s", out)
	}
	// In parts: the whole of it, nothing lost or repeated between parts.
	var got strings.Builder
	offset := 0
	for range 5 {
		out, err := e.run(t, a, "history_read", map[string]any{"seq": seq, "result": 2, "offset": offset, "limit": 12_000})
		if err != nil {
			t.Fatal(err)
		}
		head, rest, _ := strings.Cut(out, "\n")
		if !strings.Contains(head, "result 2 of read_file, untrusted") {
			t.Fatalf("part header: %s", head)
		}
		body, tail, _ := strings.Cut(rest, "\n--- ")
		got.WriteString(body)
		if strings.Contains(tail, "the end.") {
			break
		}
		if _, err := fmt.Sscanf(tail[strings.Index(tail, "continue at offset ")+len("continue at offset "):], "%d", &offset); err != nil {
			t.Fatalf("no offset to continue at: %s", tail)
		}
	}
	if got.String() != full {
		t.Fatalf("parts joined: %d chars, want %d", got.Len(), len(full))
	}
	if _, err := e.run(t, a, "history_read", map[string]any{"seq": seq, "result": 3}); err == nil {
		t.Fatal("result 3 of 2 accepted")
	}
	if _, err := e.run(t, a, "history_read", map[string]any{"result": 1}); err == nil {
		t.Fatal("result without seq accepted")
	}
}

func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// A window from seq_from lists forward, oldest first, and says where to
// continue; without one it shows the newest and how many it left out. No
// answer is longer than the cap.
func TestReadWindowForwardAndCapped(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	for i := range 6 {
		e.say(t, a.ID, agent.FromAgent, fmt.Sprintf("Note %d: %s", i, strings.Repeat("words ", 1500)))
	}
	e.sync(t)
	all, err := e.run(t, a, "history_read", map[string]any{"last": 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) > 24_000+200 || !strings.Contains(all, "cut at 24,000") {
		t.Fatalf("not capped: %d chars, tail %q", len(all), all[max(0, len(all)-200):])
	}
	newest, err := e.run(t, a, "history_read", map[string]any{"last": 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(newest, "Note 5") || !strings.Contains(newest, "Note 4") || strings.Contains(newest, "Note 3") || !strings.Contains(newest, "4 older turns in the window left out") {
		t.Fatalf("newest 2:\n%s", newest[:300])
	}
	fwd, err := e.run(t, a, "history_read", map[string]any{"seq_from": 1, "last": 2})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fwd, "Note 0") || !strings.Contains(fwd, "Note 1") || strings.Contains(fwd, "Note 2") || !strings.Contains(fwd, "4 more turns in the window: continue with seq_from") {
		t.Fatalf("forward 2:\n%s", fwd)
	}
	if strings.Index(fwd, "Note 0") > strings.Index(fwd, "Note 1") {
		t.Fatal("forward not oldest first")
	}
}

// history_search with agent searches that one agent of the project: a
// subagent can search its parent.
func TestSearchOneAgent(t *testing.T) {
	e := setup(t, nil, false)
	a := e.agent(t, "a", 0)
	sib := e.agent(t, "sib", a.ProjectID)
	e.say(t, a.ID, agent.FromAgent, "The parent chose port 5181.")
	e.say(t, sib.ID, agent.FromAgent, "The sibling also chose port 5181.")
	e.sync(t)
	out, err := e.run(t, sib, "history_search", map[string]any{"query": "port", "agent": a.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "The parent chose") || strings.Contains(out, "sibling") || !strings.Contains(out, fmt.Sprintf("agent #%d's history", a.ID)) {
		t.Fatalf("search agent:\n%s", out)
	}
}

// mode "meaning" ranks by meaning alone: an older turn that says it in
// other words beats a newer one that only shares the word, which the
// default (keywords and recency fused in) puts first.
func TestMeaningModeRanksByMeaningAlone(t *testing.T) {
	e := setup(t, &fakeEmbedder{}, false)
	a := e.agent(t, "a", 0)
	e.sync(t)
	e.say(t, a.ID, agent.FromAgent, "sqlite database, persist")
	e.say(t, a.ID, agent.FromAgent, "storage of the button colour, the menu layout and the page title")
	e.sync(t)
	first := func(in map[string]any) string {
		t.Helper()
		out, err := e.run(t, a, "history_search", in)
		if err != nil {
			t.Fatal(err)
		}
		lines := hitLines(out)
		if len(lines) == 0 {
			t.Fatalf("no hits:\n%s", out)
		}
		return out[strings.Index(out, lines[0]):]
	}
	if top := first(map[string]any{"query": "storage"}); !strings.HasPrefix(strings.SplitN(top, "\n", 3)[1], "storage of the button") {
		t.Fatalf("hybrid: the newer keyword match should lead:\n%s", top)
	}
	out, err := e.run(t, a, "history_search", map[string]any{"query": "storage", "mode": "meaning"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "by meaning alone") {
		t.Fatalf("the answer does not say how it ranked:\n%s", out)
	}
	if top := first(map[string]any{"query": "storage", "mode": "meaning"}); !strings.HasPrefix(strings.SplitN(top, "\n", 3)[1], "sqlite database") || !strings.Contains(strings.SplitN(top, "\n", 2)[0], "· meaning") {
		t.Fatalf("meaning: the older turn that means it should lead:\n%s", top)
	}

	for _, bad := range []map[string]any{
		{"query": "storage", "mode": "fuzzy"},
		{"mode": "meaning", "last": 3},
		{"mode": "meaning", "kind": "agent"},
	} {
		if _, err := e.run(t, a, "history_search", bad); err == nil {
			t.Errorf("history_search %v: no error", bad)
		}
	}
	if _, err := e.run(t, a, "history_read", map[string]any{"mode": "meaning"}); err == nil {
		t.Error("history_read took a mode")
	}

	// With no model, meaning mode says so and falls back to the words.
	e = setup(t, nil, false)
	a = e.agent(t, "a", 0)
	e.say(t, a.ID, agent.FromAgent, "storage of the button colour")
	e.sync(t)
	out, err = e.run(t, a, "history_search", map[string]any{"query": "storage", "mode": "meaning"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "mode meaning needs the embedding model") || len(hitLines(out)) != 1 {
		t.Fatalf("no-model fallback:\n%s", out)
	}
}
