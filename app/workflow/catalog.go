// Package workflow is the workflow engine: the language (a YAML text of
// events, when cards and actions), its checker, storage, and the runs that
// start on events. docs/workflows-design.md is the reference.
//
// The catalog below is the one table of every event type and action type, with
// their parameters and what they hand to later cards. The checker, the
// suggestions and the field lists of the runtime read it. The TypeScript copy
// (frontend/src/workflows/catalog.ts) draws the canvas; a test compares this
// table with docs/workflows.schema.json, which that copy generates, so the two
// can not drift apart unseen.
package workflow

import (
	"regexp"
	"sort"
	"strings"
)

// Param is one field of an event or an action.
type Param struct {
	Name     string
	Type     string // string, text, number, boolean, duration, model, enum, expr, object
	Help     string
	Required bool
	Options  []string // enum
}

// Field is something a card hands on: event.<name> or steps.<id>.<name>.
type Field struct{ Name, Help string }

// Type describes one event type or one action type.
type Type struct {
	Name   string
	Kind   string // "event" or "action"
	Label  string
	Group  string
	Help   string
	Params []Param
	Fields []Field
	// Approval: "saved" (the exact text is approved when the workflow is
	// enabled) or "ask" (each run waits for the owner); "" for neither.
	Approval string
	// Supported: the engine can run an action of this type now. Events are
	// not listed here: whether one starts a run is the engine's (see Engine).
	Supported bool
}

const (
	customName  = "custom.<name>"
	runnerBuilt = true // the engine runs this action (step 2)
)

var (
	// IDPattern is a card id; SlugPattern a workflow id.
	IDPattern       = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	SlugPattern     = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	durationPattern = regexp.MustCompile(`^(\d+[smhd])+$`)
	modelPattern    = regexp.MustCompile(`^[\w.-]+/[\w.:-]+$`)
	// CustomPattern is the name of an event someone emits: custom.<name>.
	CustomPattern = regexp.MustCompile(`^custom\.[a-z][a-z0-9_]{0,39}$`)
)

func p(name, typ, help string, opts ...any) Param {
	x := Param{Name: name, Type: typ, Help: help}
	for _, o := range opts {
		switch v := o.(type) {
		case bool:
			x.Required = v
		case []string:
			x.Options = v
		}
	}
	return x
}
func f(name, help string) Field { return Field{name, help} }

var (
	agentFields = []Field{
		f("agent", "the agent: id, title, parent, project, provider, model, origin (owner, supervisor, mcp or workflow) and workflow (the run that started it)"),
		f("git", "what its worktree holds: branch, worktree, head, changed_files"),
		f("result", "what it submitted with submit_result, if it did"),
	}
	agentParams    = []Param{p("project", "string", "Only agents in this project (a name). Empty: every project.")}
	providerFields = []Field{f("provider", "the provider id"), f("window", "the limit window, e.g. 5h or weekly"), f("resets_at", "when it resets")}
	providerParams = []Param{p("provider", "string", "Only this provider. Empty: any."), p("window", "string", "Only this limit window. Empty: any.")}
)

func join[T any](a []T, more ...T) []T { return append(append([]T{}, a...), more...) }

// EventTypes is every event a workflow may name.
var EventTypes = []Type{
	{Name: "agent.created", Kind: "event", Label: "An agent is created", Group: "Agents", Help: "A new agent or subagent exists.", Params: agentParams, Fields: agentFields},
	{Name: "agent.started", Kind: "event", Label: "An agent starts a turn", Group: "Agents", Help: "A turn began: the agent went from not running to running.", Params: agentParams, Fields: agentFields},
	{Name: "agent.turn_ended", Kind: "event", Label: "An agent’s turn ends", Group: "Agents", Help: "A turn ended, whatever the outcome.", Params: join(agentParams, p("outcome", "enum", "Only this outcome.", []string{"complete", "attention", "paused", "idle"})), Fields: join(agentFields, f("outcome", "complete, attention, paused or idle"))},
	{Name: "agent.completed", Kind: "event", Label: "An agent completes a turn", Group: "Agents", Help: "A turn ended with the agent’s answer.", Params: agentParams, Fields: agentFields},
	{Name: "agent.waiting", Kind: "event", Label: "An agent needs you", Group: "Agents", Help: "It waits for an approval, a question or an error.", Params: agentParams, Fields: agentFields},
	{Name: "agent.terminated", Kind: "event", Label: "An agent is terminated", Group: "Agents", Help: "You ended it for good.", Params: agentParams, Fields: agentFields},
	{Name: "agent.idle", Kind: "event", Label: "An agent has rested", Group: "Agents", Help: "It has been completed, paused or idle for the given time (a timer; survives restarts).", Params: join(agentParams, p("after", "duration", "How long it rests first, e.g. 24h.", true)), Fields: agentFields},
	{Name: "worktree.created", Kind: "event", Label: "An agent makes a worktree", Group: "Agents", Help: "An agent’s command created a git worktree.", Params: agentParams, Fields: join(agentFields, f("path", "the new worktree"), f("repo", "the project’s folder"))},
	{Name: "provider.limit_warning", Kind: "event", Label: "A provider limit is close", Group: "Providers", Help: "A window passed the warning share.", Params: providerParams, Fields: join(providerFields, f("utilization", "how much of the window is used"))},
	{Name: "provider.limit_reached", Kind: "event", Label: "A provider limit is reached", Group: "Providers", Help: "A call was refused for a used-up limit or an empty balance. Once per block.", Params: providerParams, Fields: providerFields},
	{Name: "provider.limit_reset", Kind: "event", Label: "A provider limit resets", Group: "Providers", Help: "A window’s reset time came (a timer; also fires after a restart).", Params: providerParams, Fields: providerFields},
	{Name: "memory.saved", Kind: "event", Label: "An agent saves a note", Group: "Memories", Help: "An agent saved a private note.", Fields: []Field{f("id", "the note"), f("source", "the agent")}},
	{Name: "time.elapsed", Kind: "event", Label: "Some time passes", Group: "Time", Help: "The given time after the when card began to wait (or after the run started, as the first when card of a schedule). A timer row in the database: it survives restarts.", Params: []Param{p("after", "duration", "How long, e.g. 30m.", true)}, Fields: []Field{f("at", "when it fired")}},
	{Name: "webhook.received", Kind: "event", Label: "A webhook arrives", Group: "Outside", Help: "An outside program (CI, a deploy tool) POSTs JSON to this workflow’s inbox link. The body is event.body.", Params: []Param{p("name", "string", "The inbox’s name, shown in its link.", true)}, Fields: []Field{f("body", "the JSON that was posted")}},
	{Name: customName, Kind: "event", Label: "A custom event", Group: "Outside",
		Help:   "An event you name, custom.<name> (lowercase letters, digits and _, at most 40 characters), fired by the event_emit tool or its HTTP endpoint: an agent, a script or you. Its payload is free JSON (at most 16 KB), read as event.data.…",
		Params: []Param{p("project", "string", "Only events emitted for this project (a name). Empty: every project.")},
		Fields: []Field{f("name", "the event’s name, without custom."), f("data", "the JSON payload that was emitted"), f("emitted_by", "who fired it: agent (with its id), mcp, http or owner"), f("project", "the project it was emitted for, if any")}},
	{Name: "workflow.run_finished", Kind: "event", Label: "A workflow run finishes", Group: "Workflows", Help: "Another workflow’s run ended. It counts as one level of depth.", Params: []Param{p("workflow", "string", "Only this workflow."), p("status", "enum", "Only this ending.", []string{"succeeded", "failed", "stopped"})}, Fields: []Field{f("workflow", "its id"), f("run", "the run"), f("status", "how it ended")}},
}

var agentSelector = p("agents", "object", "Which agents: a selector (provider, status, project) or a list of ids.", true)

// ActionTypes is every action a workflow may use.
var ActionTypes = []Type{
	{Name: "agent.start", Kind: "action", Label: "Start an agent", Group: "Agents", Help: "A new, fresh agent: no history from the agent that caused the run. Each visit starts another one. With `result`, the agent must finish by calling submit_result, and the answer comes back as the completed event’s `result`.",
		Params: []Param{p("title", "string", "One line."), p("task", "text", "What it is asked. A template.", true), p("model", "model", "provider/model, e.g. openai/gpt-6.", true), p("project", "string", "Where it works: any project, not only the one the run started in (a name). Empty: the project of the event that started the run."), p("policy", "object", "access (ro, rw), review (manual, auto), commit (blocked, review, allowed). Never more than the owner approved when enabling."), p("result", "object", "The shape of the answer it must submit: field → { enum | type }.")},
		Fields: []Field{f("agent", "the new agent’s number")}},
	{Name: "agent.message", Kind: "action", Label: "Message an agent", Group: "Agents", Help: "Wakes the agent like a message from you, shown as coming from the workflow.",
		Params: []Param{p("to", "expr", "The agent’s number, e.g. ${start.agent.id}.", true), p("text", "text", "The message. A template.", true)},
		Fields: []Field{f("delivered", "true when it was sent")}},
	{Name: "agent.terminate", Kind: "action", Label: "End an agent", Group: "Agents", Help: "Terminates the agent (and its subagents).", Params: []Param{p("agent", "expr", "The agent’s number.", true)}, Fields: []Field{f("ended", "true when it ended")}},
	{Name: "model.switch", Kind: "action", Label: "Switch model", Group: "Agents", Help: "Moves agents to another provider and model, like the model menu. Every move is written to the moves ledger so it can be undone, even if this run is stopped.",
		Params: []Param{agentSelector, p("to", "model", "provider/model.", true)}, Fields: []Field{f("moved", "the moves: a list of { agent, from }"), f("count", "how many")}},
	{Name: "model.restore", Kind: "action", Label: "Move agents back", Group: "Agents", Help: "Moves agents back to where the moves ledger says they were, unless someone has since changed their model.",
		Params: []Param{p("moved", "expr", "The moves to undo, e.g. ${steps.failover.moved}.", true)}, Fields: []Field{f("restored", "the agents that went back"), f("count", "how many"), f("kept", "agents left alone because their model had changed")}},
	{Name: "command", Kind: "action", Label: "Run a command", Group: "Outside", Approval: "saved", Supported: runnerBuilt, Help: "A shell command in Xhaos’s sandbox. The exact text is approved when you enable the workflow, and again after any edit; it gets no secrets.",
		Params: []Param{p("run", "text", "The script. $XHAOS_RUN, $XHAOS_STEP and the event’s variables are set, as for a command hook.", true), p("in", "string", "Folder. Empty: the project of the event that started the run."), p("access", "enum", "ro (default) or rw.", []string{"ro", "rw"}), p("timeout", "duration", "Default 10m.")},
		Fields: []Field{f("ok", "true when it exited 0"), f("exit_code", "the exit code"), f("output", "the last 4 KB of output")}},
	{Name: "clean_caches", Kind: "action", Label: "Clean build caches", Group: "Outside", Supported: runnerBuilt, Help: "Removes git-ignored cache folders from the worktrees the event’s agent created (Settings → Build caches says which).", Fields: []Field{f("freed", "bytes freed")}},
	{Name: "github.pull_request", Kind: "action", Label: "Open a pull request", Group: "Outside", Approval: "ask", Help: "Pushes the branch and opens a PR with a secret you named (its hosts must include github.com). Each run waits for your OK in Questions. There is no install or deploy action, by design.",
		Params: []Param{p("head", "string", "The branch.", true), p("base", "string", "Default main."), p("title", "string", "The PR title.", true), p("body", "text", "The PR text. A template."), p("secret", "string", "The name of a secret in Settings → Secrets.", true)},
		Fields: []Field{f("url", "the PR’s address"), f("number", "its number")}},
	{Name: "owner.ask", Kind: "action", Label: "Ask the owner", Group: "Outside", Help: "Puts a question in Questions and waits for the answer.", Params: []Param{p("question", "text", "The question. A template.", true), p("options", "object", "A list of answers to pick from.")}, Fields: []Field{f("answer", "what you chose")}},
	{Name: "notify", Kind: "action", Label: "Notify me", Group: "Outside", Supported: runnerBuilt, Help: "A toast with a link, optionally a browser notification and a webhook POST (public addresses only).",
		Params: []Param{p("message", "text", "The text. A template.", true), p("link", "expr", "An agent number to link to."), p("webhook", "string", "Also POST the message here.")}},
}

// WhenFields is what a when card hands on: the event that matched.
var WhenFields = []Field{f("event", "the event that matched (its payload)"), f("matched", "how many events matched (with until.count)")}

// WhenParams are the fields of a when card (the same for every one).
var WhenParams = []Param{
	p("event", "string", "The event card this waits for (an id from events:).", true),
	p("after", "string", "Without it the when card starts a run. With it, the run waits here once that card is done."),
	p("where", "expr", "A condition on the event, e.g. event.agent.id == steps.review.agent."),
	p("timeout", "duration", "How long a wait may last before it fails the run."),
	p("on_timeout", "enum", "fail (default) or continue.", []string{"fail", "continue"}),
	p("until", "object", "count: N waits for N matching events (a join)."),
	p("concurrency", "object", "key: one run per key; on_conflict: skip or queue."),
}

// ActionCommon are the fields every action has besides `with`.
var ActionCommon = []Param{
	p("after", "string", "Which cards must be done first. A list means all of them (join)."),
	p("join", "enum", "all (default) or any: with several `after`, wait for all or run on the first.", []string{"all", "any"}),
	p("if", "expr", "Run only when this is true; otherwise the card is skipped, and so is what depends only on it."),
	p("on_error", "enum", "fail (default), continue or retry.", []string{"fail", "continue", "retry"}),
	p("retries", "number", "With on_error: retry. Default 2."),
	p("timeout", "duration", "How long the step may take."),
	p("max_visits", "number", "How many times a loop may enter this card in one run. Default 1."),
	p("approval", "enum", "ask or saved. Only where the type needs one.", []string{"ask", "saved"}),
}

// LimitInfo is one name `limits:` may set.
type LimitInfo struct {
	Name     string
	Default  any // int, or a duration string
	Help     string
	Duration bool
}

// Limits are the names a workflow's `limits:` may set, in the order shown.
var Limits = []LimitInfo{
	{"depth", 3, "How many workflow starts and messages may lead to one another (as for hooks).", false},
	{"agents", 5, "Agents one run may start.", false},
	{"steps", 50, "Card executions in one run, loops included.", false},
	{"runtime", "24h", "How long one run may live.", true},
	{"runs_per_hour", 10, "Runs one workflow may start in an hour.", false},
	{"concurrent", 3, "Runs of one workflow active at once.", false},
}

// ExpressionRoots may start an expression; Functions are the only calls.
var (
	ExpressionRoots = []string{"start", "event", "steps", "vars", "run"}
	Functions       = []string{"len", "startsWith", "contains", "endsWith"}
	RunFields       = []string{"id", "visits", "stopped_because", "started_at"}
)

// IsCustom says whether a type is custom.<name> with a valid name.
func IsCustom(t string) bool { return CustomPattern.MatchString(t) }

// EventType finds an event type; every custom.<name> is the one entry.
func EventType(name string) *Type {
	if IsCustom(name) {
		name = customName
	}
	for i := range EventTypes {
		if EventTypes[i].Name == name {
			return &EventTypes[i]
		}
	}
	return nil
}

// ActionType finds an action type.
func ActionType(name string) *Type {
	for i := range ActionTypes {
		if ActionTypes[i].Name == name {
			return &ActionTypes[i]
		}
	}
	return nil
}

func names(list []Type) string {
	out := make([]string, len(list))
	for i, t := range list {
		out[i] = t.Name
	}
	return strings.Join(out, ", ")
}

func fieldNames(fs []Field) []string {
	out := make([]string, len(fs))
	for i, x := range fs {
		out[i] = x.Name
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
