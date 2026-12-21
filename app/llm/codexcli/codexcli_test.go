package codexcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/llm"
)

// The tests run this test binary as a fake `codex`: FAKE_SCENARIO picks what
// it does, and every message it receives is appended to FAKE_LOG. It speaks the
// app-server JSON-RPC shapes of codex-cli 0.164 (the schema generated from it);
// nothing here calls a model.
func TestMain(m *testing.M) {
	if s := os.Getenv("FAKE_SCENARIO"); s != "" {
		fakeCodex(s)
		return
	}
	os.Exit(m.Run())
}

const turnID, threadID = "tu_1", "th_1"

func fakeCodex(scenario string) {
	if len(os.Args) > 1 && os.Args[1] == "login" {
		if scenario == "loggedout" {
			fmt.Println("Not logged in")
			os.Exit(1)
		}
		fmt.Println("Logged in using ChatGPT")
		os.Exit(0)
	}
	logLine(map[string]any{"argv": os.Args[1:], "openai_key": os.Getenv("OPENAI_API_KEY") != ""})
	if scenario == "silent" {
		time.Sleep(time.Hour)
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		logLine(m)
		method, _ := m["method"].(string)
		switch method {
		case "initialize":
			send(map[string]any{"id": m["id"], "result": map[string]any{"userAgent": "fake"}})
		case "thread/start":
			send(map[string]any{"id": m["id"], "result": map[string]any{"thread": map[string]any{"id": threadID}}})
		case "thread/inject_items":
			send(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "turn/start":
			send(map[string]any{"id": m["id"], "result": map[string]any{"turn": map[string]any{"id": turnID, "status": "inProgress"}}})
			playTurn(scenario, sc)
			return
		}
	}
}

// playTurn is what the fake model does in the turn.
func playTurn(scenario string, sc *bufio.Scanner) {
	delta := func(s string) {
		send(map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"delta": s, "itemId": "it_1", "threadId": threadID, "turnId": turnID}})
	}
	completed := func(text string) {
		send(map[string]any{"method": "item/completed", "params": map[string]any{"turnId": turnID, "threadId": threadID,
			"item": map[string]any{"type": "agentMessage", "id": "it_1", "text": text}}})
	}
	turnDone := func(status string, errInfo map[string]any) {
		turn := map[string]any{"id": turnID, "status": status}
		if errInfo != nil {
			turn["error"] = errInfo
		}
		send(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": threadID, "turn": turn}})
	}
	switch scenario {
	case "text", "history":
		delta("Hel")
		delta("lo")
		completed("Hello")
		send(map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{"threadId": threadID, "turnId": turnID,
			"tokenUsage": map[string]any{"total": map[string]any{"inputTokens": 100, "cachedInputTokens": 40, "cacheWriteInputTokens": 0, "outputTokens": 7, "reasoningOutputTokens": 3, "totalTokens": 107},
				"last": map[string]any{"inputTokens": 100, "cachedInputTokens": 40, "outputTokens": 7, "reasoningOutputTokens": 3, "totalTokens": 107}}}})
		turnDone("completed", nil)

	case "twice":
		// A turn that made two requests: total is their sum, last is the final one.
		delta("Hi")
		completed("Hi")
		send(map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{"threadId": threadID, "turnId": turnID,
			"tokenUsage": map[string]any{"total": map[string]any{"inputTokens": 200, "cachedInputTokens": 80, "cacheWriteInputTokens": 0, "outputTokens": 9},
				"last": map[string]any{"inputTokens": 101, "cachedInputTokens": 40, "outputTokens": 4}}}})
		turnDone("completed", nil)

	case "tool", "toolstuck":
		// The tool call is a server request: the answer must come back, then the interrupt.
		send(map[string]any{"id": 900, "method": "item/tool/call", "params": map[string]any{"callId": "c1", "tool": "lookup",
			"arguments": map[string]any{"q": "x"}, "namespace": nil, "threadId": threadID, "turnId": turnID}})
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			logLine(m)
			if m["method"] != "turn/interrupt" {
				continue
			}
			send(map[string]any{"id": m["id"], "result": map[string]any{}})
			if scenario == "toolstuck" {
				continue // never ends the turn: Xhaos must not wait for it forever
			}
			// Whatever Codex says after the deferred answer is not the owner's answer.
			delta("Deferred")
			completed("Deferred")
			turnDone("interrupted", nil)
			return
		}

	case "limits": // a normal turn; Codex says where the plan's two windows stand
		delta("Hi")
		completed("Hi")
		send(map[string]any{"method": "account/rateLimits/updated", "params": map[string]any{"rateLimits": map[string]any{
			"limitId": "codex", "planType": "plus",
			"primary":   map[string]any{"usedPercent": 14, "windowDurationMins": 300, "resetsAt": 1766275200},
			"secondary": map[string]any{"usedPercent": 91, "windowDurationMins": 10080, "resetsAt": 1766700000},
			"credits":   map[string]any{"hasCredits": false, "unlimited": false, "balance": "0"}}}})
		turnDone("completed", nil)

	case "limit-full": // the weekly window is used up and the turn fails
		send(map[string]any{"method": "account/rateLimits/updated", "params": map[string]any{"rateLimits": map[string]any{
			"primary":              map[string]any{"usedPercent": 40, "windowDurationMins": 300, "resetsAt": 1766275200},
			"secondary":            map[string]any{"usedPercent": 100, "windowDurationMins": 10080, "resetsAt": 1766700000},
			"rateLimitReachedType": "rate_limit_reached"}}})
		turnDone("failed", map[string]any{"message": "You've hit your usage limit.", "codexErrorInfo": "usageLimitExceeded"})

	case "limit":
		delta("partial")
		turnDone("failed", map[string]any{"message": "You've hit your usage limit.", "codexErrorInfo": "usageLimitExceeded"})

	case "unauthorized":
		turnDone("failed", map[string]any{"message": "Your access token could not be refreshed.", "codexErrorInfo": "unauthorized"})

	case "slow":
		delta("partial")
		child := exec.Command("sleep", "3600")
		_ = child.Start()
		if p := os.Getenv("FAKE_PIDS"); p != "" {
			_ = os.WriteFile(p, []byte(fmt.Sprintf("%d\n%d\n", os.Getpid(), child.Process.Pid)), 0o600)
		}
		time.Sleep(time.Hour)
	}
}

func send(v any) {
	raw, _ := json.Marshal(v)
	_, _ = os.Stdout.Write(append(raw, '\n'))
}

func logLine(v any) {
	path := os.Getenv("FAKE_LOG")
	if path == "" {
		return
	}
	raw, _ := json.Marshal(v)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(raw, '\n'))
}

// adapter runs the fake as Codex in the given scenario.
func adapter(t *testing.T, scenario string, extra ...string) (Adapter, string) {
	t.Helper()
	dir := t.TempDir()
	self, _ := os.Executable()
	env := append(os.Environ(), "FAKE_SCENARIO="+scenario, "FAKE_LOG="+filepath.Join(dir, "log.jsonl"), "FAKE_PIDS="+filepath.Join(dir, "pids"))
	return Adapter{Command: self, Env: append(env, extra...), Idle: 5 * time.Second}, dir
}

// sent is what the fake received, in order.
func sent(t *testing.T, dir string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "log.jsonl"))
	if err != nil {
		t.Fatalf("no log: %v", err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// find returns the first message the fake received with this method.
func expect(t *testing.T, msgs []map[string]any, method string) map[string]any {
	t.Helper()
	for _, m := range msgs {
		if m["method"] == method {
			return m
		}
	}
	t.Fatalf("Codex was never sent %s", method)
	return nil
}

func params(m map[string]any) map[string]any {
	p, _ := m["params"].(map[string]any)
	return p
}

func ask(text string) llm.Turn {
	return llm.Turn{Model: "gpt-6.1-sol", System: "be brief", Tools: []llm.Tool{lookupTool()}, Messages: []llm.Message{{Role: "user", Text: text}}}
}

func TestContextIsTheLastRequestWhenATurnMadeTwo(t *testing.T) {
	a, _ := adapter(t, "twice")
	res, err := a.Stream(t.Context(), llm.Credentials{}, ask("hi"), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if res.InputTokens != 200 || res.Context() != 101 {
		t.Errorf("input %d context %d, want the billed sum 200 and the last request's 101", res.InputTokens, res.Context())
	}
}

func lookupTool() llm.Tool {
	return llm.Tool{Name: "lookup", Description: "find a thing", Schema: llm.ToolSchema{
		Properties: map[string]any{"q": map[string]any{"type": "string"}}, Required: []string{"q"}}}
}

func TestTextTurnStreamsAndMapsUsage(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-should-not-reach-codex")
	a, dir := adapter(t, "text")
	var deltas []string
	res, err := a.Stream(t.Context(), llm.Credentials{}, ask("hi"), func(s string) { deltas = append(deltas, s) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(deltas, "|") != "Hel|lo" {
		t.Errorf("deltas %v", deltas)
	}
	if res.Text != "Hello" || len(res.Calls) != 0 || res.StopReason != "end_turn" {
		t.Errorf("result %+v", res)
	}
	if res.InputTokens != 100 || res.CacheReadTokens != 40 || res.OutputTokens != 7 || res.Context() != 100 {
		t.Errorf("usage %+v", res)
	}
	msgs := sent(t, dir)
	argv := msgs[0]["argv"].([]any)
	if argv[len(argv)-1] != "app-server" || !contains(argv, "features.shell_tool=false") || !contains(argv, `web_search="disabled"`) {
		t.Errorf("argv %v", argv)
	}
	if msgs[0]["openai_key"] != false {
		t.Error("the OpenAI API key reached Codex")
	}
	ts := params(expect(t, msgs, "thread/start"))
	if ts["baseInstructions"] != "be brief\n\n"+sandboxNote || ts["sandbox"] != "read-only" || ts["approvalPolicy"] != "never" || ts["ephemeral"] != true {
		t.Errorf("thread/start %v", ts)
	}
	dt := ts["dynamicTools"].([]any)
	spec := dt[0].(map[string]any)
	if len(dt) != 1 || spec["name"] != "lookup" || spec["type"] != "function" || spec["deferLoading"] != false {
		t.Errorf("dynamic tools %v", dt)
	}
	in := params(expect(t, msgs, "turn/start"))["input"].([]any)
	if len(in) != 1 || in[0].(map[string]any)["text"] != "hi" {
		t.Errorf("turn input %v", in)
	}
}

func TestToolCallEndsTheTurn(t *testing.T) {
	a, dir := adapter(t, "tool")
	var deltas []string
	res, err := a.Stream(t.Context(), llm.Credentials{}, ask("look x up"), func(s string) { deltas = append(deltas, s) })
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Calls) != 1 || res.Calls[0].ID != "c1" || res.Calls[0].Name != "lookup" || string(res.Calls[0].Input) != `{"q":"x"}` {
		t.Fatalf("calls %+v", res.Calls)
	}
	if res.StopReason != "tool_use" {
		t.Errorf("stop %q", res.StopReason)
	}
	// What Codex said after the deferred answer is not the answer.
	if res.Text != "" || len(deltas) != 0 {
		t.Errorf("text after the tool call leaked: %q %v", res.Text, deltas)
	}
	msgs := sent(t, dir)
	var answered bool
	for _, m := range msgs {
		if m["id"] == float64(900) && m["result"] != nil {
			answered = true
			r := m["result"].(map[string]any)
			if r["success"] != true {
				t.Errorf("deferred answer %v", r)
			}
		}
	}
	if !answered {
		t.Error("the tool call was never answered")
	}
	expect(t, msgs, "turn/interrupt")
}

func TestToolCallWithoutTurnEndStillReturns(t *testing.T) {
	old := interruptGrace
	interruptGrace = 200 * time.Millisecond
	t.Cleanup(func() { interruptGrace = old })
	a, _ := adapter(t, "toolstuck")
	res, err := a.Stream(t.Context(), llm.Credentials{}, ask("x"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Calls) != 1 {
		t.Errorf("calls %+v", res.Calls)
	}
}

func TestHistoryIsRestoredInOrder(t *testing.T) {
	a, dir := adapter(t, "text")
	turn := llm.Turn{Model: "gpt-6.1-sol", System: "sys", Tools: []llm.Tool{lookupTool()}, Messages: []llm.Message{
		{Role: "user", Text: "first"},
		{Role: "assistant", Text: "I'll look", Calls: []llm.ToolCall{{ID: "c1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)}}},
		{Role: "user", Text: "thanks", Results: []llm.ToolResult{{CallID: "c1", Content: "found"}}},
	}}
	if _, err := a.Stream(t.Context(), llm.Credentials{}, turn, nil); err != nil {
		t.Fatal(err)
	}
	msgs := sent(t, dir)
	inj := params(expect(t, msgs, "thread/inject_items"))["items"].([]any)
	want := []string{
		`{"content":[{"text":"first","type":"input_text"}],"role":"user","type":"message"}`,
		`{"content":[{"text":"I'll look","type":"output_text"}],"role":"assistant","type":"message"}`,
		`{"arguments":"{\"q\":\"x\"}","call_id":"c1","name":"lookup","type":"function_call"}`,
		`{"call_id":"c1","output":"found","type":"function_call_output"}`,
	}
	if len(inj) != len(want) {
		t.Fatalf("injected %d items, want %d: %v", len(inj), len(want), inj)
	}
	for i := range want {
		got, _ := json.Marshal(inj[i])
		if string(got) != want[i] {
			t.Errorf("item %d:\n got %s\nwant %s", i, got, want[i])
		}
	}
	in := params(expect(t, msgs, "turn/start"))["input"].([]any)
	if len(in) != 1 || in[0].(map[string]any)["text"] != "thanks" {
		t.Errorf("turn input %v", in)
	}
}

func TestUsageLimitIsReportedClearly(t *testing.T) {
	a, _ := adapter(t, "limit")
	_, err := a.Stream(t.Context(), llm.Credentials{}, ask("x"), nil)
	if err == nil || !strings.Contains(err.Error(), "usage is used up") || !strings.Contains(err.Error(), "wait for it to reset") {
		t.Fatalf("err %v", err)
	}
	if errors.Is(err, ErrLoggedOut) || strings.Contains(strings.ToLower(err.Error()), "rate limit") {
		t.Errorf("limit reported as something else: %v", err)
	}
}

func TestUnauthorizedIsLoggedOut(t *testing.T) {
	a, _ := adapter(t, "unauthorized")
	_, err := a.Stream(t.Context(), llm.Credentials{}, ask("x"), nil)
	if !errors.Is(err, ErrLoggedOut) {
		t.Fatalf("err %v", err)
	}
}

func TestCancelKillsTheGroup(t *testing.T) {
	a, dir := adapter(t, "slow")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := a.Stream(ctx, llm.Credentials{}, ask("x"), nil)
		done <- err
	}()
	var parent, child int
	deadline := time.Now().Add(10 * time.Second)
	for parent == 0 && time.Now().Before(deadline) {
		if raw, err := os.ReadFile(filepath.Join(dir, "pids")); err == nil {
			if f := strings.Fields(string(raw)); len(f) == 2 {
				parent, _ = strconv.Atoi(f[0])
				child, _ = strconv.Atoi(f[1])
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if parent == 0 {
		t.Fatal("fake Codex never started")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stream did not return after cancel")
	}
	for _, pid := range []int{parent, child} {
		end := time.Now().Add(2 * time.Second)
		for !gone(pid) && time.Now().Before(end) {
			time.Sleep(20 * time.Millisecond)
		}
		if !gone(pid) {
			t.Errorf("process %d survived the cancel", pid)
		}
	}
}

func TestSilenceIsGivenUp(t *testing.T) {
	a, _ := adapter(t, "silent")
	a.Idle = 300 * time.Millisecond
	_, err := a.Stream(t.Context(), llm.Credentials{}, ask("x"), nil)
	if err == nil || !strings.Contains(err.Error(), "silent") {
		t.Fatalf("err %v", err)
	}
}

func TestModelsChecksTheLogin(t *testing.T) {
	a, _ := adapter(t, "text")
	models, err := a.Models(t.Context(), llm.Credentials{})
	if err != nil || strings.Join(models, ",") != strings.Join(DefaultModels, ",") {
		t.Fatalf("models %v, %v", models, err)
	}
	a, _ = adapter(t, "loggedout")
	if _, err := a.Models(t.Context(), llm.Credentials{}); !errors.Is(err, ErrLoggedOut) {
		t.Fatalf("logged out: %v", err)
	}
}

func TestNotInstalled(t *testing.T) {
	_, err := resolve("/nonexistent/codex", os.Environ())
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("err %v", err)
	}
}

func TestRefusesEndpointOverride(t *testing.T) {
	a, _ := adapter(t, "text", "OPENAI_BASE_URL=http://elsewhere.example")
	if _, err := a.Stream(t.Context(), llm.Credentials{}, ask("x"), nil); err == nil || !strings.Contains(err.Error(), "OPENAI_BASE_URL") {
		t.Fatalf("err %v", err)
	}
}

func TestRefusesPDFAndBadToolNames(t *testing.T) {
	a, _ := adapter(t, "text")
	turn := ask("x")
	turn.Messages[0].Files = []llm.File{{Name: "a.pdf", Type: "application/pdf", Data: []byte("%PDF")}}
	if _, err := a.Stream(t.Context(), llm.Credentials{}, turn, nil); err == nil || !strings.Contains(err.Error(), "PDF") {
		t.Errorf("pdf: %v", err)
	}
	bad := ask("x")
	bad.Tools = []llm.Tool{{Name: "bad name!"}}
	if _, err := a.Stream(t.Context(), llm.Credentials{}, bad, nil); err == nil {
		t.Error("a tool name with a space was accepted")
	}
	if _, err := a.Stream(t.Context(), llm.Credentials{}, llm.Turn{Model: "m", Messages: []llm.Message{{Role: "assistant", Text: "x"}}}, nil); err == nil {
		t.Error("a conversation ending with the assistant was accepted")
	}
}

func contains(list []any, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func gone(pid int) bool {
	return syscall.Kill(pid, 0) != nil
}

func TestRateLimitNotificationsAreReported(t *testing.T) {
	a, _ := adapter(t, "limits")
	res, err := a.Stream(context.Background(), llm.Credentials{}, llm.Turn{Model: "gpt-5", Messages: []llm.Message{{Role: "user", Text: "hi"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	l := res.Limits
	if l == nil || l.Plan != "plus" || l.Source != "account/rateLimits/updated" {
		t.Fatalf("limits %+v", l)
	}
	five, week := l.Window(llm.WindowFiveHour), l.Window(llm.WindowSevenDay)
	if five == nil || week == nil || *five.Utilization != 0.14 || *week.Utilization != 0.91 || week.ResetsAt.Unix() != 1766700000 {
		t.Fatalf("windows %+v", l.Windows)
	}
	if l.Credits == nil || l.Credits.HasCredits || l.Credits.Balance != "0" {
		t.Fatalf("credits %+v", l.Credits)
	}
}

func TestUsedUpWindowIsALimitError(t *testing.T) {
	a, _ := adapter(t, "limit-full")
	_, err := a.Stream(context.Background(), llm.Credentials{}, llm.Turn{Model: "gpt-5", Messages: []llm.Message{{Role: "user", Text: "hi"}}}, nil)
	le, ok := llm.AsLimit(err)
	if !ok || le.Window != llm.WindowSevenDay || le.ResetsAt.Unix() != 1766700000 {
		t.Fatalf("err %v, limit %+v", err, le)
	}
}

// A tool round's image reaches Codex as an image input of the turn, with the
// tool result injected as the call's output.
func TestToolResultImageIsAnImageInput(t *testing.T) {
	a, dir := adapter(t, "text")
	turn := llm.Turn{Model: "gpt-6.1-sol", System: "sys", Tools: []llm.Tool{lookupTool()}, Messages: []llm.Message{
		{Role: "user", Text: "check the screenshot"},
		{Role: "assistant", Text: "Looking.", Calls: []llm.ToolCall{{ID: "c1", Name: "lookup", Input: json.RawMessage(`{"q":"x"}`)}}},
		{Role: "user", Results: []llm.ToolResult{{CallID: "c1", Content: "Image shot.png is attached."}},
			Files: []llm.File{{Name: "shot.png", Type: "image/png", Data: []byte("png")}}},
	}}
	if _, err := a.Stream(t.Context(), llm.Credentials{}, turn, nil); err != nil {
		t.Fatal(err)
	}
	msgs := sent(t, dir)
	inj := params(expect(t, msgs, "thread/inject_items"))["items"].([]any)
	out, _ := json.Marshal(inj[len(inj)-1])
	if string(out) != `{"call_id":"c1","output":"Image shot.png is attached.","type":"function_call_output"}` {
		t.Errorf("last injected item = %s", out)
	}
	in := params(expect(t, msgs, "turn/start"))["input"].([]any)
	if len(in) != 1 || in[0].(map[string]any)["type"] != "image" || in[0].(map[string]any)["url"] != "data:image/png;base64,cG5n" {
		t.Errorf("turn input = %v", in)
	}
	// With later messages, the image is a user message after the output instead.
	items, _, err := history(append(turn.Messages, llm.Message{Role: "assistant", Text: "It is blue."}, llm.Message{Role: "user", Text: "and?"}))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, it := range items {
		m := it.(map[string]any)
		k := m["type"].(string)
		if c, ok := m["content"].([]any); ok && len(c) > 0 {
			k += ":" + c[len(c)-1].(map[string]any)["type"].(string)
		}
		kinds = append(kinds, k)
	}
	if got := strings.Join(kinds, " "); !strings.Contains(got, "function_call_output message:input_image") {
		t.Errorf("items = %s", got)
	}
}

func TestCodexIsToldItsSandboxIsNotItsLimit(t *testing.T) {
	// Agent #346 refused to write through Xhaos's tools because Codex reported
	// a read-only sandbox and the correction came only in the conversation.
	if got := withSandboxNote(""); got != sandboxNote {
		t.Errorf("no system prompt: %q", got)
	}
	if got := withSandboxNote("sys"); !strings.HasPrefix(got, "sys\n\n") || !strings.HasSuffix(got, sandboxNote) {
		t.Errorf("with a system prompt: %q", got)
	}
	if !strings.Contains(sandboxNote, "read-only") || !strings.Contains(sandboxNote, "real permissions") {
		t.Error("the note no longer says what the sandbox is and where the real limit is")
	}
}
