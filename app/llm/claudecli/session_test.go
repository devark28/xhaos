package claudecli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

// The fake writes the same parent-linked records Claude Code 2.1.323 writes,
// honors --resume-session-at when it appends to that file, and works out what
// the real program would send the model from it (fakeLog.sent).
var fakeTranscript *fakeLog

type fakeLog struct {
	file, parent string
	count        int
	loaded       []fakeRecord // the file as it was when the program started
}

type fakeRecord struct {
	Type    string         `json:"type"`
	UUID    string         `json:"uuid"`
	Parent  string         `json:"parentUuid"`
	Message map[string]any `json:"message"`
}

func openFakeTranscript() *fakeLog {
	args := seen{Args: os.Args[1:]}
	if contains(args.Args, "--no-session-persistence") {
		return nil
	}
	id := args.flag("--session-id")
	if resume := args.flag("--resume"); resume != "\x00missing" {
		id = resume
	}
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "project")
	_ = os.MkdirAll(dir, 0700)
	l := &fakeLog{file: filepath.Join(dir, id+".jsonl")}
	l.loaded = l.records()
	for _, r := range l.loaded { // Xhaos may have rewritten the file: never reuse an id
		l.count = max(l.count, len(r.UUID))
	}
	if at := args.flag("--resume-session-at"); at != "\x00missing" {
		l.parent = at
	}
	return l
}

func (l *fakeLog) write(record map[string]any) {
	raw, _ := json.Marshal(record)
	f, err := os.OpenFile(l.file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}

// add writes a record that joins the parent chain.
func (l *fakeLog) add(record map[string]any) string {
	l.count++
	id := strings.Repeat("x", l.count) // unique and easy to inspect
	record["uuid"], record["parentUuid"] = id, l.parent
	l.write(record)
	l.parent = id
	return id
}

func (l *fakeLog) append(kind string, message any) string {
	return l.add(map[string]any{"type": kind, "message": message})
}

const fakeDenial = "Permission to use %s has been denied because Claude Code is running in don't ask mode. IMPORTANT: You *may* attempt to accomplish this action using other tools"

// deny writes the result Claude Code makes up for a tool it may not run in
// don't-ask mode: at once, as the child of the tool_use's own record.
func (l *fakeLog) deny(assistant, id, name string) {
	text := fmt.Sprintf(fakeDenial, name)
	l.add(map[string]any{"type": "user",
		"message":                 map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "content": text, "is_error": true, "tool_use_id": id}}},
		"toolUseResult":           "Error: " + text,
		"toolDenialKind":          "permission-rule",
		"sourceToolAssistantUUID": assistant,
		"permissionDecision":      map[string]any{"decision": "reject", "source": "config", "reasonType": "mode", "reasonCode": "mode:dontAsk"},
	})
}

// maxTurns writes the tail Claude Code leaves when --max-turns 1 stops it.
func (l *fakeLog) maxTurns() {
	l.add(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "prompt_snapshot", "systemPrompt": []any{"fake"}}})
	l.add(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "max_turns_reached", "maxTurns": 1, "turnCount": 2}})
	l.write(map[string]any{"type": "last-prompt", "lastPrompt": "fake", "leafUuid": l.parent})
}

func (l *fakeLog) records() []fakeRecord {
	raw, _ := os.ReadFile(l.file)
	var out []fakeRecord
	for _, line := range strings.Split(string(raw), "\n") {
		var r fakeRecord
		if json.Unmarshal([]byte(line), &r) == nil && r.UUID != "" {
			out = append(out, r)
		}
	}
	return out
}

// sent is the conversation Claude Code 2.1.323 sends the model: the messages
// on the parent chain that ends at the newest record. A tool_result it loaded
// from the file is the FIRST one in the file for its tool_use_id, wherever it
// hangs; one that came on stdin in this run is sent as it is. That is how the
// denial it wrote beside a tool_use replaced the result Xhaos gave once the
// session was resumed a second time (checked against the real program; see
// real_test.go).
func (l *fakeLog) sent() []map[string]any {
	byID := map[string]fakeRecord{}
	for _, r := range l.records() {
		byID[r.UUID] = r
	}
	loaded := map[string]bool{}
	first := map[string]any{}
	for _, r := range l.loaded {
		loaded[r.UUID] = true
		for _, b := range messageBlocks(r.Message) {
			if b["type"] == "tool_result" {
				id, _ := b["tool_use_id"].(string)
				if _, ok := first[id]; !ok {
					first[id] = b
				}
			}
		}
	}
	var chain []fakeRecord
	visited := map[string]bool{}
	for id := l.parent; id != "" && !visited[id]; id = byID[id].Parent {
		visited[id] = true
		chain = append(chain, byID[id])
	}
	slices.Reverse(chain)
	return fakeView(chain, first, loaded)
}

// fakeView merges consecutive messages of a role, as the request does.
func fakeView(chain []fakeRecord, first map[string]any, loaded map[string]bool) []map[string]any {
	var out []map[string]any
	for _, r := range chain {
		if r.Type != "user" && r.Type != "assistant" {
			continue
		}
		var content []any
		for _, b := range messageBlocks(r.Message) {
			if id, _ := b["tool_use_id"].(string); b["type"] == "tool_result" && loaded[r.UUID] && first[id] != nil {
				content = append(content, first[id])
			} else {
				content = append(content, b)
			}
		}
		if n := len(out); n > 0 && out[n-1]["role"] == r.Type {
			out[n-1]["content"] = append(out[n-1]["content"].([]any), content...)
		} else {
			out = append(out, map[string]any{"role": r.Type, "content": content})
		}
	}
	return out
}

func messageBlocks(msg map[string]any) []map[string]any {
	switch c := msg["content"].(type) {
	case string:
		return []map[string]any{{"type": "text", "text": c}}
	case []any:
		var out []map[string]any
		for _, b := range c {
			if blk, ok := b.(map[string]any); ok {
				out = append(out, blk)
			}
		}
		return out
	}
	return nil
}

func sessionAdapter(t *testing.T, scenario string) (Adapter, string, *llm.Session) {
	t.Helper()
	owner := t.TempDir()
	if err := os.WriteFile(filepath.Join(owner, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"test@example.invalid"},"userID":"test","projects":{"ignored":{}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a, log := adapter(t, scenario, "CLAUDE_CONFIG_DIR="+owner, "CLAUDE_SECURESTORAGE_CONFIG_DIR="+owner)
	s := &llm.Session{}
	t.Cleanup(func() { _ = s.Close() })
	return a, log, s
}

func callSession(t *testing.T, a Adapter, turn llm.Turn) llm.Result {
	t.Helper()
	res, err := a.Stream(context.Background(), llm.Credentials{}, turn, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func extend(turn llm.Turn, res llm.Result, text string) llm.Turn {
	turn.Messages = append(turn.Messages, llm.Message{Role: "assistant", RawKind: Kind, Raw: res.Raw, Text: res.Text, Calls: res.Calls}, llm.Message{Role: "user", Text: text})
	return turn
}

func TestSessionResumeOnlyNewFrames(t *testing.T) {
	a, log, s := sessionAdapter(t, "text")
	turn := ask("first")
	turn.Session = s
	res := callSession(t, a, turn)
	first := read(t, log)
	if contains(first.Args, "--no-session-persistence") {
		t.Fatal("persistence disabled")
	}
	private, _ := first.env("CLAUDE_CONFIG_DIR")
	secure, _ := first.env("CLAUDE_SECURESTORAGE_CONFIG_DIR")
	if private == secure || !ours(private) || !ours(first.Cwd) {
		t.Fatalf("not isolated: config %s secure %s cwd %s", private, secure, first.Cwd)
	}
	raw, err := os.ReadFile(filepath.Join(private, ".claude.json"))
	if err != nil || strings.Contains(string(raw), "projects") || !strings.Contains(string(raw), "test@example.invalid") {
		t.Fatalf("login metadata %s: %v", raw, err)
	}
	for _, text := range []string{"second", "third"} {
		turn = extend(turn, res, text)
		res = callSession(t, a, turn)
		got := read(t, log)
		if got.flag("--resume") != first.flag("--session-id") || got.Cwd != first.Cwd || len(got.Frames) != 1 || got.Frames[0]["shouldQuery"] != nil {
			t.Fatalf("did not resume only the new user: %+v", got)
		}
		if got.flag("--resume-session-at") == "\x00missing" {
			t.Fatal("missing accepted assistant boundary")
		}
	}
}

func TestSessionMismatchReplays(t *testing.T) {
	tests := map[string]func(*llm.Turn, string){
		"edited user": func(t *llm.Turn, _ string) { t.Messages[0].Text = "edited" },
		"edited assistant": func(t *llm.Turn, _ string) {
			t.Messages[1].Raw = json.RawMessage(`[{"role":"assistant","content":[{"type":"text","text":"edited"}]}]`)
		},
		"compaction": func(t *llm.Turn, _ string) {
			t.Messages = []llm.Message{{Role: "user", Text: "summary"}, {Role: "user", Text: "next"}}
		},
		"model":              func(t *llm.Turn, _ string) { t.Model = "other" },
		"system":             func(t *llm.Turn, _ string) { t.System = "changed" },
		"tools":              func(t *llm.Turn, _ string) { t.Tools = []llm.Tool{readFile} },
		"missing transcript": func(_ *llm.Turn, dir string) { _ = os.RemoveAll(filepath.Join(dir, "projects")) },
		"corrupt transcript": func(_ *llm.Turn, dir string) {
			files, _ := filepath.Glob(filepath.Join(dir, "projects", "*", "*.jsonl"))
			_ = os.WriteFile(files[0], []byte("broken"), 0600)
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			a, log, s := sessionAdapter(t, "text")
			turn := ask("first")
			turn.Session = s
			res := callSession(t, a, turn)
			first := read(t, log)
			private, _ := first.env("CLAUDE_CONFIG_DIR")
			old, _ := filepath.Glob(filepath.Join(private, "projects", "*", "*.jsonl"))
			turn = extend(turn, res, "next")
			mutate(&turn, private)
			callSession(t, a, turn)
			got := read(t, log)
			if contains(got.Args, "--resume") || got.flag("--session-id") == first.flag("--session-id") || got.Cwd != first.Cwd {
				t.Fatalf("did not replay in a fresh session: %+v", got)
			}
			n, _ := toolNames(turn.Tools)
			want, _ := frames(turn.Messages, n)
			if len(got.Frames) != len(want) {
				t.Fatalf("got %d frames, want replay of %d", len(got.Frames), len(want))
			}
			if _, err := os.Stat(old[0]); !os.IsNotExist(err) {
				t.Fatal("old session retained")
			}
		})
	}
}

func TestSessionParallelResultsAndStripThinking(t *testing.T) {
	for _, strip := range []bool{false, true} {
		t.Run(map[bool]string{false: "resume", true: "strip replays"}[strip], func(t *testing.T) {
			a, log, s := sessionAdapter(t, "parallel")
			turn := ask("read both")
			turn.Tools = []llm.Tool{readFile}
			turn.Session = s
			res := callSession(t, a, turn)
			first := read(t, log)
			if len(res.Calls) != 2 {
				t.Fatalf("calls %v", res.Calls)
			}
			turn = extend(turn, res, "owner message")
			turn.Messages[1].StripThinking = strip
			turn.Messages[2].Results = []llm.ToolResult{{CallID: "p1", Content: "Xhaos first"}, {CallID: "p2", Content: "Xhaos second", IsError: true}}
			callSession(t, a, turn)
			got := read(t, log)
			if strip == contains(got.Args, "--resume") {
				t.Fatalf("resume decision wrong: %v", got.Args)
			}
			if !strip && (len(got.Frames) != 1 || got.flag("--resume") != first.flag("--session-id")) {
				t.Fatal("tool results did not resume")
			}
			last := got.Frames[len(got.Frames)-1]["message"].(map[string]any)["content"].([]any)
			if len(last) != 3 || last[0].(map[string]any)["content"] != "Xhaos first" || last[1].(map[string]any)["content"] != "Xhaos second" || last[2].(map[string]any)["text"] != "owner message" {
				t.Fatalf("lost results: %v", last)
			}
		})
	}
}

func TestSessionSmallAndCleanup(t *testing.T) {
	a, log, s := sessionAdapter(t, "text")
	turn := ask("first")
	turn.Session = s
	res := callSession(t, a, turn)
	first := read(t, log)
	root := filepath.Dir(first.Cwd)
	small := ask("title")
	small.Small = true
	small.Session = s
	callSession(t, a, small)
	got := read(t, log)
	if !contains(got.Args, "--no-session-persistence") || contains(got.Args, "--resume") {
		t.Fatal("small call used a session")
	}
	turn = extend(turn, res, "next")
	callSession(t, a, turn)
	if read(t, log).flag("--resume") != first.flag("--session-id") {
		t.Fatal("small call replaced conversation state")
	}
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("reset retained session files")
	}
	callSession(t, a, turn)
	fresh := read(t, log)
	if contains(fresh.Args, "--resume") {
		t.Fatal("reset resumed old session")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(fresh.Cwd)); !os.IsNotExist(err) {
		t.Fatal("close retained session files")
	}
}

func TestSessionFailureCannotResume(t *testing.T) {
	a, log, s := sessionAdapter(t, "resume-failure")
	turn := ask("first")
	turn.Session = s
	res := callSession(t, a, turn)
	turn = extend(turn, res, "next")
	if _, err := a.Stream(context.Background(), llm.Credentials{}, turn, nil); err == nil {
		t.Fatal("expected failure")
	}
	got := read(t, log)
	private, _ := got.env("CLAUDE_CONFIG_DIR")
	if _, err := os.Stat(private); !os.IsNotExist(err) {
		t.Fatal("failed session retained")
	}
	callSession(t, a, turn)
	if contains(read(t, log).Args, "--resume") {
		t.Fatal("resumed failed session")
	}
}

func TestSessionRejectsUnexpectedStoredHistory(t *testing.T) {
	a, log, s := sessionAdapter(t, "extra-user")
	turn := ask("first")
	turn.Session = s
	res := callSession(t, a, turn)
	first := read(t, log)
	private, _ := first.env("CLAUDE_CONFIG_DIR")
	if _, err := os.Stat(private); !os.IsNotExist(err) {
		t.Fatal("unaccepted native message was kept for resume")
	}
	turn = extend(turn, res, "next")
	callSession(t, a, turn)
	if contains(read(t, log).Args, "--resume") {
		t.Fatal("resumed a history containing a native extra message")
	}
}

func TestSessionResumesWithSeveralNewFrames(t *testing.T) {
	a, log, s := sessionAdapter(t, "text")
	turn := ask("first")
	turn.Session = s
	res := callSession(t, a, turn)
	turn = extend(turn, res, "new historical user")
	turn.Messages = append(turn.Messages, llm.Message{Role: "assistant", Text: "imported answer"}, llm.Message{Role: "user", Text: "new query"})
	callSession(t, a, turn)
	got := read(t, log)
	if !contains(got.Args, "--resume") || len(got.Frames) != 3 || got.Frames[0]["shouldQuery"] != false || got.Frames[1]["type"] != "assistant" || got.Frames[2]["shouldQuery"] != nil {
		t.Fatalf("wrong appended frames: %v", got.Frames)
	}
}

// workTurn asks the "work" fake for calls tool calls, named id_0, id_1...
func workTurn(t *testing.T, a Adapter, turn *llm.Turn, id string, calls int, results func(llm.ToolCall) llm.ToolResult) llm.Result {
	t.Helper()
	turn.Messages[len(turn.Messages)-1].Text = fmt.Sprintf("%s %d", id, calls)
	res := callSession(t, a, *turn)
	if len(res.Calls) != calls {
		t.Fatalf("%s: calls %+v", id, res.Calls)
	}
	var out []llm.ToolResult
	for _, c := range res.Calls {
		out = append(out, results(c))
	}
	turn.Messages = append(turn.Messages, llm.Message{Role: "assistant", RawKind: Kind, Raw: res.Raw, Text: res.Text, Calls: res.Calls},
		llm.Message{Role: "user", Results: out})
	return res
}

func realOutput(c llm.ToolCall) llm.ToolResult {
	return llm.ToolResult{CallID: c.ID, Content: "real output of " + c.ID}
}

// checkSent fails when what Claude Code would send the model carries a result
// it made up, or any result other than the one Xhaos gave for that call. The
// last message of turn holds results Xhaos has not sent yet.
func checkSent(t *testing.T, got seen, turn llm.Turn) {
	t.Helper()
	want := map[string]llm.ToolResult{}
	for _, m := range turn.Messages[:len(turn.Messages)-1] {
		for _, r := range m.Results {
			want[r.CallID] = r
		}
	}
	raw, _ := json.Marshal(got.Sent)
	if strings.Contains(string(raw), "don't ask mode") || strings.Contains(string(raw), "has been denied") {
		t.Errorf("the model would be sent a result Claude Code made up: %s", raw)
	}
	n := 0
	for _, m := range got.Sent {
		for _, b := range m["content"].([]any) {
			blk := b.(map[string]any)
			if blk["type"] != "tool_result" {
				continue
			}
			n++
			id, _ := blk["tool_use_id"].(string)
			isErr, _ := blk["is_error"].(bool)
			if w, ok := want[id]; !ok || blk["content"] != w.Content || isErr != w.IsError {
				t.Errorf("result of %s sent as %v (error %v), Xhaos gave %+v", id, blk["content"], isErr, w)
			}
		}
	}
	if n != len(want) {
		t.Errorf("sent %d results, Xhaos gave %d", n, len(want))
	}
}

func checkResumed(t *testing.T, got seen, want bool) {
	t.Helper()
	if contains(got.Args, "--resume") != want {
		t.Fatalf("resumed %v, want %v: %v", !want, want, got.Args)
	}
}

// A call Claude Code denied in don't-ask mode must reach the model with the
// output Xhaos got by running it, on every later turn, not only the next one.
func TestSessionDeniedCallSendsRealOutput(t *testing.T) {
	a, log, s := sessionAdapter(t, "work")
	turn := ask("")
	turn.Tools, turn.Session = []llm.Tool{readFile}, s
	workTurn(t, a, &turn, "first", 1, realOutput)
	for i, id := range []string{"second", "third", "fourth"} {
		workTurn(t, a, &turn, id, 1, realOutput)
		got := read(t, log)
		checkResumed(t, got, true)
		checkSent(t, got, turn)
		if t.Failed() {
			t.Fatalf("after resume %d", i+1)
		}
	}
}

func TestSessionParallelCallsResumeWithEveryResult(t *testing.T) {
	a, log, s := sessionAdapter(t, "work")
	turn := ask("")
	turn.Tools, turn.Session = []llm.Tool{readFile}, s
	workTurn(t, a, &turn, "p", 3, realOutput)
	for _, id := range []string{"q", "r"} {
		workTurn(t, a, &turn, id, 2, realOutput)
		got := read(t, log)
		checkResumed(t, got, true)
		checkSent(t, got, turn)
	}
}

func TestSessionToolErrorResultIsKept(t *testing.T) {
	a, log, s := sessionAdapter(t, "work")
	turn := ask("")
	turn.Tools, turn.Session = []llm.Tool{readFile}, s
	failed := func(c llm.ToolCall) llm.ToolResult {
		return llm.ToolResult{CallID: c.ID, Content: "no such file: " + c.ID, IsError: true}
	}
	workTurn(t, a, &turn, "e", 2, failed)
	workTurn(t, a, &turn, "f", 1, failed)
	workTurn(t, a, &turn, "g", 1, realOutput)
	got := read(t, log)
	checkResumed(t, got, true)
	checkSent(t, got, turn)
}

// After a restart Xhaos has a new, empty session: it replays the history it
// owns, then resumes that new session, and the old results stay its own.
func TestSessionAfterRestart(t *testing.T) {
	a, log, s := sessionAdapter(t, "work")
	turn := ask("")
	turn.Tools, turn.Session = []llm.Tool{readFile}, s
	workTurn(t, a, &turn, "a", 1, realOutput)
	workTurn(t, a, &turn, "b", 2, realOutput)
	_ = s.Close()
	restarted := &llm.Session{}
	t.Cleanup(func() { _ = restarted.Close() })
	turn.Session = restarted
	workTurn(t, a, &turn, "c", 1, realOutput)
	got := read(t, log)
	checkResumed(t, got, false)
	checkSent(t, got, turn)
	for _, id := range []string{"d", "e"} {
		workTurn(t, a, &turn, id, 1, realOutput)
		got = read(t, log)
		checkResumed(t, got, true)
		checkSent(t, got, turn)
	}
}

// A long agent run: single and parallel calls, errors and owner messages, and
// never a word of Claude Code's don't-ask denial sent to the model.
func TestSessionLongRunSendsNoDenial(t *testing.T) {
	a, log, s := sessionAdapter(t, "work")
	turn := ask("")
	turn.Tools, turn.Session = []llm.Tool{readFile}, s
	resumed := 0
	for i := range 24 {
		results := realOutput
		if i%5 == 3 {
			results = func(c llm.ToolCall) llm.ToolResult {
				return llm.ToolResult{CallID: c.ID, Content: "failed " + c.ID, IsError: true}
			}
		}
		workTurn(t, a, &turn, fmt.Sprintf("t%02d", i), 1+i%3, results)
		got := read(t, log)
		if contains(got.Args, "--resume") {
			resumed++
		}
		checkSent(t, got, turn)
		if t.Failed() {
			t.Fatalf("turn %d", i)
		}
	}
	turn.Messages[len(turn.Messages)-1].Text = "answer"
	if res := callSession(t, a, turn); res.Text != "All done." {
		t.Fatalf("answer %q", res.Text)
	}
	got := read(t, log)
	checkSent(t, got, extend(turn, llm.Result{}, ""))
	if resumed != 23 || !contains(got.Args, "--resume") {
		t.Errorf("resumed %d of 23 turns, and the last %v", resumed, contains(got.Args, "--resume"))
	}
}
