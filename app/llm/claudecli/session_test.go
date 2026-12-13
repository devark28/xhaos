package claudecli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

// The fake writes the same parent-linked user/assistant records the installed
// CLI writes, and honors --resume-session-at when it appends to that file.
var fakeTranscript *fakeLog

type fakeLog struct {
	file, parent string
	count        int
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
	if raw, err := os.ReadFile(l.file); err == nil {
		l.count = len(strings.Split(strings.TrimSpace(string(raw)), "\n"))
	}
	if at := args.flag("--resume-session-at"); at != "\x00missing" {
		l.parent = at
	}
	return l
}

func (l *fakeLog) append(kind string, message any) string {
	l.count++
	id := strings.Repeat("x", l.count) // unique and easy to inspect
	raw, _ := json.Marshal(map[string]any{"type": kind, "uuid": id, "parentUuid": l.parent, "message": message})
	f, err := os.OpenFile(l.file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
	l.parent = id
	return id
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
