package claudecli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/llm"
)

// The real-program tests run an installed Claude Code against a local fake of
// the Messages API: nothing leaves the machine and no login is used. They run
// only when XHAOS_CLAUDE_REAL names the program, e.g.
//
//	XHAOS_CLAUDE_REAL=$(command -v claude) go test ./app/llm/claudecli -run Real
//
// They check what Claude Code itself sends the model after Xhaos resumes it,
// which no fake of the program can prove. (TestRealClaude, in
// claudecli_test.go, is different: it uses the owner's signed-in subscription.)
// XHAOS_CLAUDE_REAL_DUMP=<dir> keeps each run's transcript, as Claude Code
// left it before Xhaos rewrote it, and TestRealLongRun's requests.

// fakeAPI answers /v1/messages with scripted replies, one per model request,
// and keeps every request body.
type fakeAPI struct {
	delay    time.Duration // between streamed blocks, as a real model takes time
	mu       sync.Mutex
	replies  [][]map[string]any
	requests []map[string]any
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	if !strings.HasPrefix(r.URL.Path, "/v1/messages") {
		http.NotFound(w, r)
		return
	}
	if strings.Contains(r.URL.Path, "count_tokens") {
		_ = json.NewEncoder(w).Encode(map[string]any{"input_tokens": 10})
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, body)
	blocks := []map[string]any{{"type": "text", "text": "done"}}
	if len(f.replies) > 0 {
		blocks, f.replies = f.replies[0], f.replies[1:]
	}
	n := len(f.requests)
	f.mu.Unlock()
	stop := "end_turn"
	for _, b := range blocks {
		if b["type"] == "tool_use" {
			stop = "tool_use"
		}
	}
	w.Header().Set("content-type", "text/event-stream")
	send := func(kind string, data map[string]any) {
		data["type"] = kind
		raw, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
	}
	send("message_start", map[string]any{"message": map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant",
		"model": body["model"], "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 5, "output_tokens": 1}}})
	flusher, _ := w.(http.Flusher)
	for i, b := range blocks {
		if f.delay > 0 && flusher != nil {
			flusher.Flush()
			time.Sleep(f.delay)
		}
		switch b["type"] {
		case "thinking":
			send("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "thinking", "thinking": "", "signature": ""}})
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "thinking_delta", "thinking": b["thinking"]}})
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "signature_delta", "signature": "sig"}})
		case "text":
			send("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "text_delta", "text": b["text"]}})
		case "tool_use":
			input, _ := json.Marshal(b["input"])
			send("content_block_start", map[string]any{"index": i, "content_block": map[string]any{"type": "tool_use", "id": b["id"], "name": b["name"], "input": map[string]any{}}})
			send("content_block_delta", map[string]any{"index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		}
		send("content_block_stop", map[string]any{"index": i})
	}
	send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 3}})
	send("message_stop", map[string]any{})
}

func (f *fakeAPI) reply(blocks ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, blocks)
}

func (f *fakeAPI) all() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.requests...)
}

func toolUse(id, path string) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": "mcp__xhaos__read_file", "input": map[string]any{"path": path}}
}

// realAdapter runs XHAOS_CLAUDE_REAL through a wrapper that points it at api.
func realAdapter(t *testing.T) (Adapter, *fakeAPI) {
	t.Helper()
	program := os.Getenv("XHAOS_CLAUDE_REAL")
	if program == "" {
		t.Skip("XHAOS_CLAUDE_REAL is not set")
	}
	api := &fakeAPI{}
	if d, err := time.ParseDuration(os.Getenv("XHAOS_CLAUDE_REAL_DELAY")); err == nil {
		api.delay = d
	}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	for _, d := range []string{"home", "tmp"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	wrapper := filepath.Join(dir, "claude")
	script := fmt.Sprintf("#!/bin/sh\nexport ANTHROPIC_BASE_URL=%s ANTHROPIC_API_KEY=sk-test-fake DISABLE_TELEMETRY=1 CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 CLAUDE_CODE_TMPDIR=%s TMPDIR=%s\necho \"$*\" >> %s\n%q \"$@\"\nrc=$?\nif [ -n \"$XHAOS_CLAUDE_REAL_DUMP\" ]; then n=$(ls -d \"$XHAOS_CLAUDE_REAL_DUMP\"/run* 2>/dev/null | wc -l); cp -r \"$CLAUDE_CONFIG_DIR/projects\" \"$XHAOS_CLAUDE_REAL_DUMP/run$n\" 2>/dev/null; (cd \"$CLAUDE_CONFIG_DIR\" && find . -type f) > \"$XHAOS_CLAUDE_REAL_DUMP/files$n.txt\"; fi\nexit $rc\n",
		srv.URL, filepath.Join(dir, "tmp"), filepath.Join(dir, "tmp"), filepath.Join(dir, "args.log"), program)
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	if d := os.Getenv("XHAOS_CLAUDE_REAL_DUMP"); d != "" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}
	env := []string{"XHAOS_CLAUDE_REAL_DUMP=" + os.Getenv("XHAOS_CLAUDE_REAL_DUMP"), "HOME=" + filepath.Join(dir, "home"), "PATH=/usr/local/bin:/usr/bin:/bin", "USER=test", "TMPDIR=" + filepath.Join(dir, "tmp")}
	return Adapter{Command: wrapper, Self: self, Env: env}, api
}

// sentResults lists every tool_result content the model was sent, by request.
func sentResults(req map[string]any) []string {
	var out []string
	msgs, _ := req["messages"].([]any)
	for _, m := range msgs {
		blocks, _ := m.(map[string]any)["content"].([]any)
		for _, b := range blocks {
			if blk, _ := b.(map[string]any); blk["type"] == "tool_result" {
				raw, _ := json.Marshal(blk["content"])
				out = append(out, fmt.Sprintf("%v=%s", blk["tool_use_id"], raw))
			}
		}
	}
	return out
}

// resumes counts the calls of a that resumed a session, and all its calls.
func resumes(t *testing.T, a Adapter) (resumed, calls int) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(a.Command), "args.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		calls++
		if strings.Contains(l, "--resume ") {
			resumed++
		}
	}
	return resumed, calls
}

func checkNoNativeResult(t *testing.T, api *fakeAPI) {
	t.Helper()
	for i, req := range api.all() {
		raw, _ := json.Marshal(req["messages"])
		if strings.Contains(string(raw), "don't ask mode") || strings.Contains(string(raw), "has been denied") {
			t.Errorf("request %d carried a tool result Claude Code made up: %v", i+1, sentResults(req))
		}
	}
}

func TestRealResumeSendsXhaosResults(t *testing.T) {
	a, api := realAdapter(t)
	s := &llm.Session{}
	t.Cleanup(func() { _ = s.Close() })
	turn := ask("read")
	turn.Tools = []llm.Tool{readFile}
	turn.Session = s
	script := []struct {
		reply   []map[string]any
		results func(calls []llm.ToolCall) []llm.ToolResult
	}{
		{[]map[string]any{toolUse("toolu_a", "one")}, nil},
		{[]map[string]any{toolUse("toolu_b", "two"), toolUse("toolu_c", "three")}, nil},
		{[]map[string]any{{"type": "text", "text": "thinking aloud"}, toolUse("toolu_d", "four")}, nil},
		{[]map[string]any{toolUse("toolu_e", "five"), toolUse("toolu_f", "six"), toolUse("toolu_g", "seven")}, nil},
		{[]map[string]any{toolUse("toolu_h", "eight")}, nil},
		{[]map[string]any{{"type": "text", "text": "all read"}}, nil},
	}
	for i, step := range script {
		api.reply(step.reply...)
		res := callSession(t, a, turn)
		if len(res.Calls) == 0 {
			if i != len(script)-1 {
				t.Fatalf("turn %d: no calls", i)
			}
			break
		}
		var results []llm.ToolResult
		for _, c := range res.Calls {
			results = append(results, llm.ToolResult{CallID: c.ID, Content: "real output of " + c.ID, IsError: c.ID == "toolu_f"})
		}
		turn.Messages = append(turn.Messages, llm.Message{Role: "assistant", RawKind: Kind, Raw: res.Raw, Text: res.Text, Calls: res.Calls},
			llm.Message{Role: "user", Results: results})
	}
	if os.Getenv("XHAOS_CLAUDE_REAL_DEBUG") != "" {
		args, _ := os.ReadFile(filepath.Join(filepath.Dir(a.Command), "args.log"))
		for _, l := range strings.Split(string(args), "\n") {
			if i := strings.Index(l, "--effort"); i >= 0 {
				t.Log(l[i:])
			}
		}
		for i, req := range api.all() {
			t.Logf("request %d: %v", i+1, sentResults(req))
		}
	}
	checkNoNativeResult(t, api)
	if r, n := resumes(t, a); r != n-1 {
		t.Errorf("resumed %d of %d calls; every call after the first should", r, n)
	}
	reqs := api.all()
	last := sentResults(reqs[len(reqs)-1])
	for _, id := range []string{"toolu_a", "toolu_b", "toolu_c", "toolu_d", "toolu_e", "toolu_f", "toolu_g", "toolu_h"} {
		found := false
		for _, r := range last {
			if strings.HasPrefix(r, id+"=") && strings.Contains(r, "real output of "+id) {
				found = true
			}
		}
		if !found {
			t.Errorf("the model never saw the real result of %s: %v", id, last)
		}
	}
}

// TestRealLongRun resumes many single-call turns in a row, with thinking, and
// counts the requests in which the model was sent a result Xhaos never gave.
func TestRealLongRun(t *testing.T) {
	a, api := realAdapter(t)
	s := &llm.Session{}
	t.Cleanup(func() { _ = s.Close() })
	turn := ask("work")
	turn.Tools = []llm.Tool{readFile}
	turn.Session = s
	n := 12
	if v := os.Getenv("XHAOS_CLAUDE_REAL_TURNS"); v != "" {
		fmt.Sscan(v, &n)
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("toolu_%02d", i)
		api.reply(map[string]any{"type": "thinking", "thinking": "plan"}, toolUse(id, id))
		res := callSession(t, a, turn)
		if len(res.Calls) != 1 {
			t.Fatalf("turn %d: calls %v", i, res.Calls)
		}
		turn.Messages = append(turn.Messages, llm.Message{Role: "assistant", RawKind: Kind, Raw: res.Raw, Text: res.Text, Calls: res.Calls},
			llm.Message{Role: "user", Results: []llm.ToolResult{{CallID: id, Content: "real output of " + id}}})
	}
	api.reply(map[string]any{"type": "text", "text": "done"})
	callSession(t, a, turn)
	if d := os.Getenv("XHAOS_CLAUDE_REAL_DUMP"); d != "" {
		raw, _ := json.Marshal(api.all())
		_ = os.WriteFile(filepath.Join(d, "requests.json"), raw, 0o600)
	}
	leaks := 0
	for i, req := range api.all() {
		raw, _ := json.Marshal(req["messages"])
		if strings.Contains(string(raw), "don't ask mode") {
			leaks++
			t.Logf("request %d: %v", i+1, sentResults(req))
		}
	}
	if leaks > 0 {
		t.Errorf("%d of %d requests carried a denial Claude Code made up", leaks, len(api.all()))
	}
	if r, n := resumes(t, a); r != n-1 {
		t.Errorf("resumed %d of %d calls; every call after the first should", r, n)
	}
}

// cacheHits estimates the share of each request the prompt cache would serve,
// by the cache's rules: a request writes an entry at each cache_control
// breakpoint (a hash of everything before it, tools then system then
// messages), and reads the longest prefix of itself that an earlier entry
// matches. Sizes are bytes of JSON, a stand-in for tokens.
func cacheHits(reqs []map[string]any) []float64 {
	written := map[[32]byte]bool{}
	var out []float64
	for _, req := range reqs {
		var blocks []any
		tools, _ := req["tools"].([]any)
		for _, x := range tools {
			blocks = append(blocks, x)
		}
		switch sys := req["system"].(type) {
		case []any:
			blocks = append(blocks, sys...)
		case string:
			blocks = append(blocks, map[string]any{"type": "text", "text": sys})
		}
		msgs, _ := req["messages"].([]any)
		for _, m := range msgs {
			msg, _ := m.(map[string]any)
			blocks = append(blocks, map[string]any{"role": msg["role"]})
			switch c := msg["content"].(type) {
			case string:
				blocks = append(blocks, map[string]any{"type": "text", "text": c})
			case []any:
				blocks = append(blocks, c...)
			}
		}
		h := sha256.New()
		var sizes []int
		var sums [][32]byte
		var marks []bool
		total := 0
		for _, b := range blocks {
			mark := false
			if m, ok := b.(map[string]any); ok {
				if _, mark = m["cache_control"]; mark {
					m = maps.Clone(m)
					delete(m, "cache_control")
					b = m
				}
			}
			raw, _ := json.Marshal(b)
			h.Write(raw)
			total += len(raw)
			var sum [32]byte
			copy(sum[:], h.Sum(nil))
			sizes, sums, marks = append(sizes, total), append(sums, sum), append(marks, mark)
		}
		hit := 0
		for i := range sums {
			if written[sums[i]] {
				hit = sizes[i]
			}
		}
		for i := range sums {
			if marks[i] {
				written[sums[i]] = true
			}
		}
		out = append(out, float64(hit)/float64(max(total, 1)))
	}
	return out
}

// TestRealCacheMeasure prints the cache hit per request for a tool-calling
// conversation, replayed (no session) and resumed, with the request sizes of
// an agent: a long system prompt, twelve tools, results of about 3 kB.
func TestRealCacheMeasure(t *testing.T) {
	for _, mode := range []string{"replay", "resume"} {
		t.Run(mode, func(t *testing.T) {
			a, api := realAdapter(t)
			api.delay = 50 * time.Millisecond
			turn := ask("start the task")
			turn.System = strings.Repeat("You are an agent in a workspace. Follow the owner's rules. ", 120)
			turn.Tools = []llm.Tool{readFile}
			for i := 0; i < 11; i++ {
				turn.Tools = append(turn.Tools, llm.Tool{Name: fmt.Sprintf("tool_%02d", i), Description: strings.Repeat("Does a thing. ", 25),
					Schema: llm.ToolSchema{Properties: map[string]any{"arg": map[string]any{"type": "string"}}}})
			}
			if mode == "resume" {
				s := &llm.Session{}
				t.Cleanup(func() { _ = s.Close() })
				turn.Session = s
			}
			for i := 0; i < 8; i++ {
				if i%3 == 1 { // parallel calls now and then
					api.reply(map[string]any{"type": "thinking", "thinking": "plan"}, toolUse(fmt.Sprintf("toolu_%da", i), "a"), toolUse(fmt.Sprintf("toolu_%db", i), "b"))
				} else {
					api.reply(map[string]any{"type": "thinking", "thinking": "plan"}, toolUse(fmt.Sprintf("toolu_%d", i), "a"))
				}
				res := callSession(t, a, turn)
				var results []llm.ToolResult
				for _, c := range res.Calls {
					results = append(results, llm.ToolResult{CallID: c.ID, Content: strings.Repeat("output line of "+c.ID+"\n", 120)})
				}
				turn.Messages = append(turn.Messages, llm.Message{Role: "assistant", RawKind: Kind, Raw: res.Raw, Text: res.Text, Calls: res.Calls},
					llm.Message{Role: "user", Results: results})
			}
			api.reply(map[string]any{"type": "text", "text": "done"})
			callSession(t, a, turn)
			var row []string
			for _, h := range cacheHits(api.all()) {
				row = append(row, fmt.Sprintf("%3.0f%%", 100*h))
			}
			t.Logf("%s cache hit per request: %s", mode, strings.Join(row, " "))
			leaks := 0
			for _, req := range api.all() {
				raw, _ := json.Marshal(req["messages"])
				if strings.Contains(string(raw), "don't ask mode") {
					leaks++
				}
			}
			r, calls := resumes(t, a)
			t.Logf("%s: %d of %d requests carried a Claude Code denial; %d of %d calls resumed", mode, leaks, len(api.all()), r, calls)
		})
	}
}
