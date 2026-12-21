// Package sim is a simulated model: a scripted adapter that drives the real
// harness (tools, approvals, channels, subagents) without calling any
// provider or spending tokens. It is deterministic and stateless: each turn
// it reads the conversation and picks the next step.
//
// What it does depends on words in the task:
//   - always: list the project, then read one file;
//   - "split", "spawn" or "subagent": start two subagents and summarize their
//     final answers when both arrive;
//   - "contact #N" or "talk to #N": open a channel with agent #N (another
//     top-level agent's channel waits for your approval);
//   - "ask": ask you a question with ask_user; "questions": three of them
//     (one multi-select, one free text);
//   - "switch to <provider>/<model> because <reason>": ask the owner to
//     switch its own model with set_model (it always waits);
//   - "rename to <title>": propose that title for itself with propose_title
//     (it never waits), then go on;
//   - "write" or "note": write sim-notes.md (gated like any write);
//   - "lint": run `gofmt -l .` (not a read: it asks under manual review, and
//     the command classifier's built-in list allows it under auto review);
//   - "run": run `git status` (a read-only command);
//   - "search history for <words>": history_search for them, then
//     history_read around its first hit;
//   - "board": list the boards (creating one if there are none), add a note
//     and a small diagram to the first, plus the image at "image <path>"
//     when the task names one, then read the board back.
//
// The supervisor chat (a model with the MCP tools) follows the owner's words:
//   - "start an agent ... : <task>" or "start ... to <task>": create_agent;
//   - "answer" or "questions": list_questions, then answer the first one
//     with its first option;
//   - "tell #N <words>": send_message; "stop #N": stop_agent;
//   - "wait": wait_for_events (no since, then the seq it returned);
//   - anything else: list_agents, then a summary.
//
// A message from another agent, or from an MCP client, gets one reply on
// its channel; replies are
// marked so two simulated agents never answer each other forever. A
// subagent reads a file and reports back.
package sim

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/llm"
)

const Kind = "sim"

// Models: "scripted" streams at reading speed; "scripted-fast" without
// delays (tests).
var Models = []string{"scripted", "scripted-fast"}

type Adapter struct{}

func (Adapter) Kind() string      { return Kind }
func (Adapter) KeyOptional() bool { return true }
func (Adapter) Models(context.Context, llm.Credentials) ([]string, error) {
	return append([]string(nil), Models...), nil
}

// replyMark starts every channel reply, so a simulated agent never answers one.
const replyMark = "(simulated reply) "

var (
	contactRE = regexp.MustCompile(`(?i)\b(?:contact|talk to|message)\s+#(\d+)`)
	imageRE   = regexp.MustCompile(`(?i)\bimage\s+(\S+\.(?:png|jpe?g|gif|webp))\b`)
	boardRE   = regexp.MustCompile(`#(\d+)`)
	channelRE = regexp.MustCompile(`^\[channel #(\d+) .*?\] message from agent #(\d+) \(([^)]*)\):\n`)
	// "switch to <provider>/<model> because <reason>": ask to switch its own model.
	switchRE  = regexp.MustCompile(`(?i)\bswitch to\s+([\w.-]+)/([\w.:-]+)(?:\s+because\s+([^\n]+?))?\s*(?:\.|$)`)
	renameRE  = regexp.MustCompile(`(?i)\brename to\s+"?([^"\n]+?)"?\s*(?:[.;]|$)`)
	clientRE  = regexp.MustCompile(`^\[channel #(\d+) .*?\] message from "([^"]*)", an MCP client[^\n]*\n`)
	historyRE = regexp.MustCompile(`(?i)\bsearch history for\s+"?([^"\n]+?)"?\s*(?:[.;]|$)`)
	hitRE     = regexp.MustCompile(`#(\d+) seq (\d+)`)
)

func (a Adapter) Stream(ctx context.Context, _ llm.Credentials, turn llm.Turn, onDelta func(string)) (llm.Result, error) {
	fast := turn.Model == "scripted-fast"
	pause := func(d time.Duration) error {
		if fast {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}
	var res llm.Result
	if turn.Purpose == "title" {
		res = say(simTitle(turn))
	} else {
		res = next(turn)
	}
	if err := pause(400 * time.Millisecond); err != nil {
		return llm.Result{}, err
	}
	for i, w := range strings.SplitAfter(res.Text, " ") {
		if i > 0 {
			if err := pause(25 * time.Millisecond); err != nil {
				return llm.Result{}, err
			}
		}
		onDelta(w)
	}
	// Rough counts, so token and context views have something to show.
	in := len(turn.System)
	for _, m := range turn.Messages {
		in += len(m.Text)
		for _, r := range m.Results {
			in += len(r.Content)
		}
	}
	res.InputTokens, res.OutputTokens = int64(in/4), int64(len(res.Text)/4+20*len(res.Calls))
	return res, nil
}

// episode is the conversation since the last message that was not a tool
// result: what started this piece of work, and the calls made since.
type episode struct {
	trigger string         // the user or channel message that started it
	calls   []llm.ToolCall // calls made since, in order
	results map[string]llm.ToolResult
	history []llm.Message
}

func current(turn llm.Turn) episode {
	e := episode{results: map[string]llm.ToolResult{}, history: turn.Messages}
	start := 0
	for i, m := range turn.Messages {
		if m.Role == "user" && len(m.Results) == 0 && strings.TrimSpace(m.Text) != "" {
			start = i
		}
	}
	if len(turn.Messages) > 0 {
		e.trigger = turn.Messages[start].Text
	}
	for _, m := range turn.Messages[start:] {
		e.calls = append(e.calls, m.Calls...)
		for _, r := range m.Results {
			e.results[r.CallID] = r
		}
		// Text sent alongside results (an owner message while calls waited)
		// does not restart the episode.
	}
	return e
}

func (e episode) called(name string) []llm.ToolCall {
	var out []llm.ToolCall
	for _, c := range e.calls {
		if c.Name == name {
			out = append(out, c)
		}
	}
	return out
}

func (e episode) result(name string) (llm.ToolResult, bool) {
	cs := e.called(name)
	if len(cs) == 0 {
		return llm.ToolResult{}, false
	}
	r, ok := e.results[cs[len(cs)-1].ID]
	return r, ok
}

func has(turn llm.Turn, name string) bool {
	for _, t := range turn.Tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func call(id, name string, input map[string]any) llm.ToolCall {
	raw, _ := json.Marshal(input)
	return llm.ToolCall{ID: id, Name: name, Input: raw}
}

func say(text string) llm.Result { return llm.Result{Text: text, StopReason: "end_turn"} }

func use(text string, calls ...llm.ToolCall) llm.Result {
	return llm.Result{Text: text, Calls: calls, StopReason: "tool_use"}
}

// next picks the reply for this turn.
func next(turn llm.Turn) llm.Result {
	e := current(turn)
	n := len(turn.Messages)
	id := func(s string) string { return fmt.Sprintf("sim-%d-%s", n, s) }

	// A message from another agent.
	if m := channelRE.FindStringSubmatch(e.trigger); m != nil && !strings.Contains(e.trigger, "(You are a subagent") {
		body := e.trigger[len(m[0]):]
		switch {
		case strings.HasPrefix(body, "Final answer:"):
			return parentCollects(turn)
		case strings.HasPrefix(body, replyMark):
			return say(fmt.Sprintf("Agent #%s answered on channel #%s; nothing more to send.", m[2], m[1]))
		case len(e.called("channel_send")) == 0 && has(turn, "channel_send"):
			return use(fmt.Sprintf("Agent #%s (%s) wrote on channel #%s. Replying once.", m[2], m[3], m[1]),
				call(id("reply"), "channel_send", map[string]any{"channel": atoi(m[1]), "message": replyMark + "Thanks, noted: " + firstLine(body)}))
		}
		return say(fmt.Sprintf("Replied to agent #%s on channel #%s.", m[2], m[1]))
	}

	// A message from an MCP client acting for the user: one reply there.
	if m := clientRE.FindStringSubmatch(e.trigger); m != nil {
		body := e.trigger[len(m[0]):]
		if len(e.called("channel_send")) == 0 && has(turn, "channel_send") {
			return use(fmt.Sprintf("%s wrote on channel #%s. Replying there.", m[2], m[1]),
				call(id("reply"), "channel_send", map[string]any{"channel": atoi(m[1]), "message": replyMark + "Got it: " + firstLine(body)}))
		}
		return say(fmt.Sprintf("Replied to %s on channel #%s.", m[2], m[1]))
	}

	// The supervisor chat: it has the MCP tools and drives other agents.
	if has(turn, "list_agents") && has(turn, "answer_question") {
		return supervisorTurn(turn, e, id)
	}

	task := e.trigger
	low := strings.ToLower(task)
	subagent := strings.Contains(task, "(You are a subagent")

	// Look around first: list, then read one file.
	if has(turn, "list_dir") && len(e.called("list_dir")) == 0 {
		return use("Let me look at the project first.", call(id("ls"), "list_dir", map[string]any{}))
	}
	listing, _ := e.result("list_dir")
	file := pickFile(listing.Content)
	if file != "" && has(turn, "read_file") && len(e.called("read_file")) == 0 {
		return use("Reading "+file+".", call(id("read"), "read_file", map[string]any{"path": file, "limit": 40}))
	}
	read, _ := e.result("read_file")
	lines := strings.Count(read.Content, "\n")
	seen := "an empty project"
	if file != "" {
		seen = fmt.Sprintf("%s (%d lines shown)", file, lines)
	}

	if subagent {
		brief := firstLine(task)
		return say(fmt.Sprintf("Done with %q: I looked at %s. Nothing in it blocks the task; it is ready for the next step.", brief, seen))
	}

	if wants(low, "split", "spawn", "subagent") && has(turn, "spawn_agent") && len(e.called("spawn_agent")) == 0 {
		subject := firstLine(task)
		return use("This splits cleanly into two parts; starting a subagent for each.",
			call(id("sub1"), "spawn_agent", map[string]any{"title": "Part 1", "task": "Part 1 of: " + subject + ". Survey the project and report what matters."}),
			call(id("sub2"), "spawn_agent", map[string]any{"title": "Part 2", "task": "Part 2 of: " + subject + ". Check the details and report risks."}))
	}
	if wants(low, "board") && has(turn, "board_list") {
		if r, ok := boardTurn(e, id, task); ok {
			return r
		}
	}
	if m := contactRE.FindStringSubmatch(task); m != nil && has(turn, "channel_create") && len(e.called("channel_create")) == 0 {
		return use("Opening a channel with agent #"+m[1]+".",
			call(id("contact"), "channel_create", map[string]any{"subject": "coordination: " + firstLine(task), "members": []int{atoi(m[1])},
				"message": "Hi, I'm working on: " + firstLine(task) + ". Anything I should know before I start?"}))
	}
	if m := historyRE.FindStringSubmatch(task); m != nil && has(turn, "history_search") {
		if len(e.called("history_search")) == 0 {
			return use("Searching my history first.", call(id("recall"), "history_search", map[string]any{"query": strings.TrimSpace(m[1])}))
		}
		found, _ := e.result("history_search")
		if h := hitRE.FindStringSubmatch(found.Content); h != nil && has(turn, "history_read") && len(e.called("history_read")) == 0 {
			return use("Reading around the first hit.", call(id("around"), "history_read", map[string]any{"agent": atoi(h[1]), "seq": atoi(h[2]), "before": 1, "after": 1}))
		}
	}
	if m := renameRE.FindStringSubmatch(task); m != nil && has(turn, "propose_title") && len(e.called("propose_title")) == 0 {
		return use("My task changed; proposing a title that fits it.", call(id("title"), "propose_title", map[string]any{"title": strings.TrimSpace(m[1]), "reason": "the task changed"}))
	}
	if m := switchRE.FindStringSubmatch(task); m != nil && has(turn, "set_model") && len(e.called("set_model")) == 0 {
		why := strings.TrimSpace(m[3])
		if why == "" {
			why = "the task needs a different model"
		}
		return use("This needs a different model; asking the owner to switch me.", call(id("model"), "set_model", map[string]any{"provider": m[1], "model": m[2], "reason": why}))
	}
	if wants(low, "questions") && has(turn, "ask_user") && len(e.called("ask_user")) == 0 {
		return use("A few decisions before I go on.", call(id("ask"), "ask_user", map[string]any{
			"title": "A few decisions",
			"questions": []map[string]any{
				{"prompt": "Which approach should I take?", "options": []map[string]any{
					{"label": "The small change", "description": "touch as little as possible"},
					{"label": "The thorough one", "description": "refactor while I am there"},
				}},
				{"prompt": "Which checks should I run?", "multiple": true, "options": []map[string]any{
					{"label": "Unit tests"}, {"label": "Lint", "description": "gofmt and go vet"}, {"label": "Browser tests", "description": "Chrome and Firefox"},
				}},
				{"prompt": "Anything else I should know?", "required": false},
			},
		}))
	}
	if wants(low, "ask") && has(turn, "ask_user") && len(e.called("ask_user")) == 0 {
		return use("I need a decision before going on.", call(id("ask"), "ask_user", map[string]any{
			"title": "Before I continue",
			"questions": []map[string]any{{"prompt": "Which approach should I take?", "options": []map[string]any{
				{"label": "The small change", "description": "touch as little as possible"},
				{"label": "The thorough one", "description": "refactor while I am there"},
			}}},
		}))
	}
	if wants(low, "write", "note") && has(turn, "write_file") && len(e.called("write_file")) == 0 {
		return use("Writing my notes to sim-notes.md.", call(id("write"), "write_file", map[string]any{
			"path": "sim-notes.md", "content": "# Notes (simulated agent)\n\nTask: " + firstLine(task) + "\n\nLooked at " + seen + ".\n"}))
	}
	if wants(low, "lint") && has(turn, "bash") && len(e.called("bash")) == 0 {
		return use("Checking the formatting.", call(id("lint"), "bash", map[string]any{"command": "gofmt -l ."}))
	}
	if wants(low, "run") && has(turn, "bash") && len(e.called("bash")) == 0 {
		return use("Checking the repository state.", call(id("run"), "bash", map[string]any{"command": "git status --short"}))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "**Simulated agent.** I looked at %s.", seen)
	if subs := e.called("spawn_agent"); len(subs) > 0 {
		fmt.Fprintf(&b, " I started %d subagents; I'll summarize when their answers arrive.", len(subs))
	}
	// What it did, as a Markdown table (it also shows tables rendering).
	rows := ""
	for _, name := range []string{"list_dir", "read_file", "history_search", "history_read", "propose_title", "set_model", "channel_create", "ask_user", "write_file", "bash"} {
		if r, ok := e.result(name); ok {
			state := "done"
			if r.IsError {
				state = "refused: " + firstLine(r.Content)
			}
			rows += fmt.Sprintf("| `%s` | %s |\n", name, strings.ReplaceAll(state, "|", "\\|"))
		}
	}
	if rows != "" {
		b.WriteString("\n\n| Step | Result |\n|---|---|\n" + rows)
	}
	return say(strings.TrimSpace(b.String()))
}

// boardTurn works on a board: list, create one if there is none, add a note
// and a diagram (and an image the task names), then read it back. ok is
// false once it is done, so the summary follows.
func boardTurn(e episode, id func(string) string, task string) (llm.Result, bool) {
	if len(e.called("board_list")) == 0 {
		return use("Looking at the boards.", call(id("boards"), "board_list", map[string]any{})), true
	}
	listed, ok := e.result("board_list")
	if !ok {
		return llm.Result{}, false
	}
	m := boardRE.FindStringSubmatch(listed.Content)
	if m == nil {
		if len(e.called("board_create")) == 0 {
			return use("There is no board yet; creating one.", call(id("create"), "board_create", map[string]any{"name": "Sim board"})), true
		}
		created, _ := e.result("board_create")
		if m = boardRE.FindStringSubmatch(created.Content); m == nil {
			return llm.Result{}, false
		}
	}
	board := atoi(m[1])
	if len(e.called("board_add_note")) == 0 {
		calls := []llm.ToolCall{
			call(id("note"), "board_add_note", map[string]any{"board": board, "text": "Simulated agent: " + firstLine(task)}),
			call(id("shapes"), "board_add_shapes", map[string]any{"board": board, "shapes": []map[string]any{
				{"type": "rectangle", "x": 0, "y": 0, "width": 160, "height": 60, "text": "Camera", "fill": "#a5d8ff"},
				{"type": "arrow", "x": 160, "y": 30, "x2": 260, "y2": 30},
				{"type": "ellipse", "x": 260, "y": 0, "width": 140, "height": 60, "text": "Recorder"},
			}}),
		}
		if im := imageRE.FindStringSubmatch(task); im != nil {
			calls = append(calls, call(id("image"), "board_add_image", map[string]any{"board": board, "path": im[1], "caption": "From the simulated agent"}))
		}
		return use(fmt.Sprintf("Adding a note and a diagram to board #%d.", board), calls...), true
	}
	if len(e.called("board_read")) == 0 {
		return use("Reading the board back.", call(id("read"), "board_read", map[string]any{"board": board})), true
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Simulated agent.** Worked on board #%d.\n\n| Step | Result |\n|---|---|\n", board)
	for _, name := range []string{"board_create", "board_add_note", "board_add_shapes", "board_add_image", "board_read"} {
		if r, ok := e.result(name); ok {
			state := "done"
			if r.IsError {
				state = "refused: " + firstLine(r.Content)
			}
			fmt.Fprintf(&b, "| `%s` | %s |\n", name, strings.ReplaceAll(state, "|", "\\|"))
		}
	}
	return say(strings.TrimSpace(b.String())), true
}

// parentCollects summarizes subagents' final answers once all have arrived.
func parentCollects(turn llm.Turn) llm.Result {
	spawned, finals := 0, 0
	for _, m := range turn.Messages {
		for _, c := range m.Calls {
			if c.Name == "spawn_agent" {
				spawned++
			}
		}
		if mm := channelRE.FindStringSubmatch(m.Text); mm != nil && strings.HasPrefix(m.Text[len(mm[0]):], "Final answer:") {
			finals++
		}
	}
	if finals < spawned {
		return say(fmt.Sprintf("Got %d of %d subagent answers; waiting for the rest.", finals, spawned))
	}
	return say(fmt.Sprintf("All %d subagents reported back. Summary: each part is checked and nothing blocks the task.", finals))
}

func wants(low string, words ...string) bool {
	for _, w := range words {
		if regexp.MustCompile(`\b` + w).MatchString(low) {
			return true
		}
	}
	return false
}

// pickFile chooses a file from a list_dir result: prefer a README, then the
// first visible non-directory entry.
func pickFile(listing string) string {
	var first string
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		name := fields[0]
		if strings.HasSuffix(name, "/") || strings.HasPrefix(name, ".") {
			continue
		}
		if strings.HasPrefix(strings.ToLower(name), "readme") {
			return name
		}
		if first == "" {
			first = name
		}
	}
	return first
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100]) + "…"
	}
	return s
}

func atoi(s string) int {
	n := 0
	fmt.Sscanf(s, "%d", &n)
	return n
}

// simTitle names a task from its first words, as a model would summarize.
func simTitle(turn llm.Turn) string {
	text := ""
	if len(turn.Messages) > 0 {
		text = turn.Messages[len(turn.Messages)-1].Text
	}
	if i := strings.Index(text, "Task:\n"); i >= 0 {
		text = text[i+len("Task:\n"):]
	}
	words := strings.Fields(firstLine(text))
	if len(words) > 10 {
		words = words[:10]
	}
	return "Simulated: " + strings.Join(words, " ")
}

var (
	superStartRE = regexp.MustCompile(`(?is)\b(?:start|create|launch)\b[^:]*?(?:\bagent\b)[^:]*?(?::|\bto\b|\bon\b)\s*(.+)$`)
	superTellRE  = regexp.MustCompile(`(?is)\btell\s+#(\d+)\s*[:,]?\s*(.+)$`)
	superStopRE  = regexp.MustCompile(`(?i)\bstop\s+#(\d+)`)
)

// supervisorTurn is one turn of the scripted supervisor chat.
func supervisorTurn(turn llm.Turn, e episode, id func(string) string) llm.Result {
	task := strings.TrimSpace(e.trigger)
	low := strings.ToLower(task)
	last := func(name string) (string, bool) {
		r, ok := e.result(name)
		return r.Content, ok
	}
	switch {
	case superTellRE.MatchString(task):
		m := superTellRE.FindStringSubmatch(task)
		if len(e.called("send_message")) == 0 {
			return use("Sending that to #"+m[1]+".", call(id("tell"), "send_message", map[string]any{"agent": atoi(m[1]), "body": strings.TrimSpace(m[2])}))
		}
		if out, _ := last("send_message"); strings.Contains(out, `"ok"`) {
			return say("Told #" + m[1] + ": " + firstLine(strings.TrimSpace(m[2])))
		}
		out, _ := last("send_message")
		return say("I could not send it: " + firstLine(out))
	case superStopRE.MatchString(task):
		m := superStopRE.FindStringSubmatch(task)
		if len(e.called("stop_agent")) == 0 {
			return use("Stopping #"+m[1]+".", call(id("stop"), "stop_agent", map[string]any{"agent": atoi(m[1])}))
		}
		return say("Stopped #" + m[1] + "; it is paused until you start it again.")
	case wants(low, "answer", "questions"):
		if len(e.called("list_questions")) == 0 {
			return use("Looking at what is waiting.", call(id("lq"), "list_questions", map[string]any{}))
		}
		out, _ := last("list_questions")
		var qs struct {
			Questions []struct {
				ID      string `json:"id"`
				Kind    string `json:"kind"`
				Options []struct {
					Label string `json:"label"`
				} `json:"options"`
				Questions []struct {
					Options []struct {
						Label string `json:"label"`
					} `json:"options"`
				} `json:"questions"`
			} `json:"questions"`
		}
		_ = json.Unmarshal([]byte(out), &qs)
		if len(qs.Questions) == 0 {
			return say("Nothing is waiting for an answer.")
		}
		q := qs.Questions[0]
		if len(e.called("answer_question")) == 0 {
			choice := ""
			if len(q.Questions) > 0 && len(q.Questions[0].Options) > 0 {
				choice = q.Questions[0].Options[0].Label
			} else if len(q.Options) > 0 {
				choice = q.Options[0].Label
			}
			args := map[string]any{"question_id": q.ID}
			if q.Kind == "question" {
				args["choice"] = choice
			} else {
				args["decision"] = "allow"
			}
			return use("Answering "+q.ID+".", call(id("aq"), "answer_question", args))
		}
		res, _ := e.result("answer_question")
		if res.IsError {
			return say("Someone else got there first: " + firstLine(res.Content))
		}
		return say("Answered " + q.ID + ".")
	case wants(low, "wait for", "wait until"):
		if len(e.called("wait_for_events")) == 0 {
			return use("Taking the current position first.", call(id("w1"), "wait_for_events", map[string]any{}))
		}
		if len(e.called("wait_for_events")) == 1 {
			var got struct {
				Seq float64 `json:"seq"`
			}
			out, _ := last("wait_for_events")
			_ = json.Unmarshal([]byte(out), &got)
			return use("Waiting for something to happen.", call(id("w2"), "wait_for_events", map[string]any{"since": int64(got.Seq), "timeout_seconds": 1}))
		}
		return say("I waited; here is what happened is in the tool output above.")
	}
	if m := superStartRE.FindStringSubmatch(task); m != nil {
		if len(e.called("create_agent")) == 0 {
			return use("Starting an agent.", call(id("ca"), "create_agent", map[string]any{"task": strings.TrimSpace(m[1])}))
		}
		res, _ := e.result("create_agent")
		if res.IsError {
			return say("I could not start it: " + firstLine(res.Content))
		}
		return say("Started an agent on: " + firstLine(strings.TrimSpace(m[1])))
	}
	if len(e.called("list_agents")) == 0 {
		return use("Looking at the agents.", call(id("la"), "list_agents", map[string]any{}))
	}
	out, _ := last("list_agents")
	var la struct {
		Agents []struct {
			Number float64 `json:"number"`
			Title  string  `json:"title"`
			Status string  `json:"status"`
		} `json:"agents"`
	}
	_ = json.Unmarshal([]byte(out), &la)
	if len(la.Agents) == 0 {
		return say("There are no agents yet. Tell me what to start.")
	}
	var b strings.Builder
	b.WriteString("The agents:\n\n")
	for _, a := range la.Agents {
		fmt.Fprintf(&b, "- #%d %s: %s\n", int64(a.Number), a.Title, a.Status)
	}
	return say(strings.TrimSpace(b.String()))
}
