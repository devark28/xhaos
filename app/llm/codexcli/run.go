package codexcli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/llm"
)

// deferredResult answers a tool call Codex made. Xhaos runs the tool itself
// after the turn ends, so Codex is told only that the result comes later.
var deferredResult = map[string]any{
	"success":      true,
	"contentItems": []any{map[string]any{"type": "inputText", "text": "Xhaos runs this tool; its result comes in the next message."}},
}

// sandboxNote explains the read-only sandbox Codex reports to the model. Codex's
// own shell and file tools are off and its sandbox is read-only on purpose:
// Xhaos runs every command and file change through its own tools, which carry
// the agent's real policy. Codex shows the model "sandbox: read-only" as a
// session rule, and a model told otherwise only in the conversation refuses to
// write at all (agent #346, 2026-12-21). So it is said here, at the same level.
const sandboxNote = "About this session's sandbox: Codex's built-in sandbox is read-only and its own shell is off on purpose. " +
	"Xhaos runs every command and file change through the tools it gives you (bash, file and artifact tools and the rest), " +
	"and those tools carry this agent's real permissions, which can include writing files and running commands. " +
	"The read-only sandbox does not apply to them: use them to do the work. If one of them refuses, that refusal is the real limit."

// withSandboxNote is the system prompt Codex gets: Xhaos's, then sandboxNote.
func withSandboxNote(system string) string {
	if system == "" {
		return sandboxNote
	}
	return system + "\n\n" + sandboxNote
}

// run is one turn: start Codex, restore the thread, start the turn, and read
// its notifications until it completes. The first tool call is answered at
// once and the turn is interrupted; every call made in it is returned.
func (a Adapter) run(ctx context.Context, program string, env []string, cwd string, turn llm.Turn, items, input []any, onDelta func(string)) (llm.Result, error) {
	args := make([]string, 0, 2*len(offTools)+1)
	for _, o := range offTools {
		args = append(args, "-c", o)
	}
	args = append(args, "app-server")

	idle := a.Idle
	if idle <= 0 {
		idle = defaultIdle
	}
	activity := make(chan struct{}, 1)
	p, err := start(program, args, env, cwd, func() {
		select {
		case activity <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return llm.Result{}, err
	}
	done := make(chan struct{})
	defer func() {
		close(done)
		p.kill()
		<-p.exited
	}()
	go func() { // silence for the idle limit ends Codex
		t := time.NewTimer(idle)
		defer t.Stop()
		for {
			select {
			case <-activity:
				t.Reset(idle)
			case <-t.C:
				p.timedOut.Store(true)
				p.kill()
				return
			case <-done:
				return
			case <-p.exited:
				return
			}
		}
	}()
	go func() { // cancelling the request ends Codex at once
		select {
		case <-ctx.Done():
			p.kill()
		case <-p.exited:
		}
	}()

	// fail names why the turn ended early: the owner's cancel, the idle limit,
	// or Codex exiting by itself.
	fail := func(what string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p.timedOut.Load() {
			return fmt.Errorf("Codex was silent for %s and was stopped%s", idle.Round(time.Second), p.stderr.tail())
		}
		select { // let its last words reach the stderr reader
		case <-p.exited:
		case <-time.After(time.Second):
		}
		return fmt.Errorf("%s%s", what, p.stderr.tail())
	}

	if _, err := p.call("initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "xhaos", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true}, // dynamicTools is an experimental field
	}); err != nil {
		return llm.Result{}, fail(err.Error())
	}
	if err := p.write(map[string]any{"method": "initialized"}); err != nil {
		return llm.Result{}, fail(errGone.Error())
	}

	threadParams := map[string]any{
		"model":          turn.Model,
		"cwd":            cwd,
		"ephemeral":      true,
		"sandbox":        "read-only",
		"approvalPolicy": "never",
		"dynamicTools":   dynamicTools(turn.Tools),
	}
	threadParams["baseInstructions"] = withSandboxNote(turn.System)
	raw, err := p.call("thread/start", threadParams)
	if err != nil {
		return llm.Result{}, fail(err.Error())
	}
	var thread struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if json.Unmarshal(raw, &thread) != nil || thread.Thread.ID == "" {
		return llm.Result{}, fail("Codex started no thread")
	}
	threadID := thread.Thread.ID

	if len(items) > 0 {
		if _, err := p.call("thread/inject_items", map[string]any{"threadId": threadID, "items": items}); err != nil {
			return llm.Result{}, fail(err.Error())
		}
	}
	turnParams := map[string]any{"threadId": threadID, "input": input}
	if turn.Small {
		turnParams["effort"] = "low"
	}
	raw, err = p.call("turn/start", turnParams)
	if err != nil {
		return llm.Result{}, fail(err.Error())
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if json.Unmarshal(raw, &started) != nil || started.Turn.ID == "" {
		return llm.Result{}, fail("Codex started no turn")
	}
	turnID := started.Turn.ID

	var (
		order       []string              // items with text, in the order Codex began them
		shown       = map[string]string{} // text already passed to onDelta, by item
		finals      = map[string]string{} // completed text, by item
		calls       []llm.ToolCall
		usage       *tokenUsage
		limits      *llm.Limits // from account/rateLimits/updated notifications
		lastReq     *tokenUsage // the turn's last request alone
		lastErr     string
		interrupted bool
		grace       <-chan time.Time // set once interrupted: how long the turn may take to end
		status      string
		turnErr     *turnError
		nextID      = int64(1 << 40) // ids for our own requests, far from Codex's counter
	)
	note := func(id string) {
		for _, o := range order {
			if o == id {
				return
			}
		}
		order = append(order, id)
	}
	emit := func(s string) {
		if s != "" && onDelta != nil {
			onDelta(s)
		}
	}

loop:
	for {
		var m rpcMsg
		select {
		case msg, ok := <-p.events:
			if !ok {
				return llm.Result{}, fail(errGone.Error())
			}
			m = msg
		case <-grace:
			break loop
		}
		switch m.Method {
		case "item/agentMessage/delta":
			var n struct {
				Delta  string `json:"delta"`
				ItemID string `json:"itemId"`
				TurnID string `json:"turnId"`
			}
			if json.Unmarshal(m.Params, &n) != nil || n.TurnID != turnID || interrupted {
				continue
			}
			note(n.ItemID)
			shown[n.ItemID] += n.Delta
			emit(n.Delta)

		case "item/completed":
			var n struct {
				Item struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Text string `json:"text"`
				} `json:"item"`
				TurnID string `json:"turnId"`
			}
			if json.Unmarshal(m.Params, &n) != nil || n.TurnID != turnID || n.Item.Type != "agentMessage" || interrupted {
				continue
			}
			note(n.Item.ID)
			finals[n.Item.ID] = n.Item.Text
			// Text that was not streamed is still delivered, as claudecli does.
			if got := shown[n.Item.ID]; len(n.Item.Text) > len(got) && strings.HasPrefix(n.Item.Text, got) {
				emit(n.Item.Text[len(got):])
				shown[n.Item.ID] = n.Item.Text
			}

		case "thread/tokenUsage/updated":
			var n struct {
				TurnID     string `json:"turnId"`
				TokenUsage struct {
					Total tokenUsage  `json:"total"`
					Last  *tokenUsage `json:"last"`
				} `json:"tokenUsage"`
			}
			if json.Unmarshal(m.Params, &n) == nil && n.TurnID == turnID {
				u := n.TokenUsage.Total
				usage, lastReq = &u, n.TokenUsage.Last
			}

		case "account/rateLimits/updated":
			limits = readRateLimits(limits, m.Params)

		case "error":
			var n struct {
				Error     turnError `json:"error"`
				WillRetry bool      `json:"willRetry"`
				TurnID    string    `json:"turnId"`
			}
			if json.Unmarshal(m.Params, &n) == nil && n.TurnID == turnID && !n.WillRetry {
				lastErr = n.Error.Message
				turnErr = &n.Error
			}

		case "item/tool/call":
			var n struct {
				CallID    string          `json:"callId"`
				Tool      string          `json:"tool"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if len(m.ID) == 0 || json.Unmarshal(m.Params, &n) != nil {
				continue
			}
			calls = append(calls, llm.ToolCall{ID: n.CallID, Name: toolName(n.Tool), Input: n.Arguments})
			if err := p.reply(m.ID, deferredResult); err != nil {
				return llm.Result{}, fail(errGone.Error())
			}
			if !interrupted {
				interrupted = true
				nextID++
				if err := p.write(map[string]any{"id": nextID, "method": "turn/interrupt",
					"params": map[string]any{"threadId": threadID, "turnId": turnID}}); err != nil {
					return llm.Result{}, fail(errGone.Error())
				}
				grace = time.After(interruptGrace)
			}

		case "turn/completed":
			var n struct {
				Turn struct {
					ID     string     `json:"id"`
					Status string     `json:"status"`
					Error  *turnError `json:"error"`
				} `json:"turn"`
			}
			if json.Unmarshal(m.Params, &n) != nil || n.Turn.ID != turnID {
				continue
			}
			status = n.Turn.Status
			if n.Turn.Error != nil {
				turnErr = n.Turn.Error
			}
			break loop
		}
	}

	// A turn interrupted for a tool call is the normal end of a tool-calling turn.
	if status == "failed" {
		msg, code := lastErr, ""
		if turnErr != nil {
			msg, code = turnErr.Message, turnErr.code()
		}
		if msg == "" {
			msg = "the turn failed"
		}
		err := codexErrorText(code, msg)
		if code == "usageLimitExceeded" || code == "rateLimitExceeded" {
			return llm.Result{}, limitFor(limits, err.Error())
		}
		if code == "" || code == "other" {
			return llm.Result{}, fail(err.Error())
		}
		return llm.Result{}, err
	}
	if status == "interrupted" && len(calls) == 0 {
		return llm.Result{}, fail("Codex: the turn was interrupted")
	}

	var text strings.Builder
	for _, id := range order {
		if t, ok := finals[id]; ok {
			text.WriteString(t)
		} else {
			text.WriteString(shown[id])
		}
	}
	res := llm.Result{Text: text.String(), Calls: calls, StopReason: "end_turn", Limits: limits}
	if len(calls) > 0 {
		res.StopReason = "tool_use"
	}
	if usage != nil {
		res.InputTokens = usage.InputTokens + usage.CacheWriteInputTokens
		res.CacheReadTokens = usage.CachedInputTokens
		res.CacheWriteTokens = usage.CacheWriteInputTokens
		res.OutputTokens = usage.OutputTokens
		// A turn of several requests reports their sum in total; the context is
		// the last request's prompt (the same shape as InputTokens above).
		if lastReq != nil {
			if n := lastReq.InputTokens + lastReq.CacheWriteInputTokens; n > 0 && n < res.InputTokens {
				res.ContextTokens = n
			}
		}
	}
	return res, nil
}

// tokenUsage is a thread's token counts (ThreadTokenUsage.total). Cached input
// is part of input here, as the Responses API counts it.
type tokenUsage struct {
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
}

// turnError is a failed turn's error. Codex's error code is a string, or an
// object with one key when it carries detail; code() names it either way.
type turnError struct {
	Message        string          `json:"message"`
	CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
}

func (e turnError) code() string {
	var s string
	if json.Unmarshal(e.CodexErrorInfo, &s) == nil {
		return s
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(e.CodexErrorInfo, &obj) == nil {
		for k := range obj {
			return k
		}
	}
	return ""
}
