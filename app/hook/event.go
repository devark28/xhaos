// Package hook runs owner-configured actions when things happen in Xhaos.
//
// # The event model
//
// Everything a hook (or, later, a workflow step) can react to is a typed
// Event: a Kind, the time, the workspace, the agent and project it concerns,
// the paths the agent created or touched, and a few kind-specific Data
// fields. The engine derives events from what Xhaos already records (the
// agent.* entries of the event log) and from timers (package timer); nothing
// in the runner has to say "an event happened".
//
// Kinds are strings of the form "<subject>.<what>". The agent kinds are:
//
//	agent.created            a new agent (or subagent) exists
//	agent.forked             the new agent is a fork (after its agent.created;
//	                         Data: source, forkSeq, sourceWorktrees)
//	agent.started            a turn began: the agent went from not running to running
//	agent.turn_ended         a turn ended: running to anything but terminated
//	                         (Data.outcome: complete, attention, paused or idle)
//	agent.compacted          its older conversation was summarized (Data.covers)
//	agent.waiting            it needs the owner: an approval, a question, an error
//	agent.completed          a turn ended with its answer (status complete)
//	agent.terminated         the owner ended it for good (and its subagents)
//	agent.question_answered  the owner answered its ask_user question (Data.call)
//	worktree.created         an agent made a git worktree (Data.path, repo, agent)
//	agent.idle               it has rested (completed, paused or idle) for
//	                         Data.after seconds; a timer event, see below
//
// The provider kinds come from package limit through Engine.Emit; the
// agent fields are set when the call was an agent's:
//
//	provider.usage          a model call finished (Data: provider, kind, model,
//	                        purpose, inputTokens, cacheReadTokens,
//	                        cacheWriteTokens, outputTokens, cost, costSource)
//	provider.limit_warning  a window crossed its threshold, or the provider
//	                        said allowed_warning (Data: provider, window,
//	                        utilization, resetsAt, status)
//	provider.limit_reached  a call was refused for a used-up limit or an
//	                        empty balance (Data: provider, window, credit,
//	                        resetsAt, message)
//	provider.limit_reset    a limit's reset time passed; a timer event
//	                        (Data: provider, window)
//
// The memory kinds come from package memory through Engine.Emit (Data: id,
// source; memory.suggested adds replaces, the workspace memory the edit is
// for; memory.saved adds suggest when the agent asked the owner to share it):
//
//	memory.saved       an agent saved a private note
//	memory.suggested   an agent proposed an edit to a workspace memory
//	memory.shared      the owner shared an agent's note with the workspace
//
// An agent that is completed is not finished: the owner may send a follow-up.
// Cleaning on agent.completed would throw a cache away just before it is
// needed again, so the suggested hooks clean on agent.terminated and on
// agent.idle (24 h by default).
//
// Timer events come from package timer, which keeps due times in SQLite and
// survives restarts. agent.idle is the first: when an agent starts resting,
// a timer is set for every distinct delay that an enabled agent.idle hook
// asks for; it is cancelled when the agent runs again or is terminated.
//
// # Adding kinds
//
// A new kind needs a constant and an entry in Kinds (its label, and whether
// it takes a delay), and a place that calls Engine.Emit. Hooks match on the
// kind string, so nothing else changes. Event.Data is open for the fields a
// kind needs; the environment of a command hook carries the whole event as
// JSON, so new fields reach scripts without a new variable.
//
// # Subscribers
//
// Engine.Subscribe adds a listener that sees every event, in order, on the
// engine's goroutine. The hooks are one such listener; the workflows feature
// is meant to be another: it can start or advance a run on an event without
// the engine knowing about workflows. A listener must not block.
//
// # Actions
//
// A hook names one action. "command" runs a shell command the owner
// approved when saving it (see Hook.Command). "clean_caches" removes build
// caches from the worktrees the agent created (see clean.go). Both write
// their outcome to the run log. "set_env" adds environment variables to the
// agent's commands (see envhook.go); it runs when a command starts, not from
// the queue, and logs nothing (one line per command would drown the log).
package hook

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// Event kinds.
const (
	AgentCreated          = "agent.created"
	AgentForked           = "agent.forked"
	AgentStarted          = "agent.started"
	AgentTurnEnded        = "agent.turn_ended"
	AgentCompacted        = "agent.compacted"
	AgentWaiting          = "agent.waiting"
	AgentCompleted        = "agent.completed"
	AgentTerminated       = "agent.terminated"
	AgentQuestionAnswered = "agent.question_answered"
	AgentIdle             = "agent.idle"

	// WorktreeCreated: an agent's command created a git worktree (the engine
	// sees `git worktree add` in its bash calls and checks the folder on
	// disk). Data: path (the new worktree), repo (the project's folder it
	// belongs to), agent (the agent's number); Paths.Worktrees is [path].
	WorktreeCreated = "worktree.created"

	// CommandStarting is not emitted to the engine's queue like the others:
	// Xhaos itself evaluates it, in the call that builds an agent's shell
	// command, for the "Set environment variables" hooks (envhook.go). It
	// is the only event such a hook has, and they are its only hooks.
	CommandStarting = "command.starting"

	// Memory kinds: what happens to agents' notes (package memory). Their data
	// carries ids and the writer, never the note's text.
	MemorySaved     = "memory.saved"
	MemoryShared    = "memory.shared"
	MemorySuggested = "memory.suggested"

	// Provider kinds: what model providers report (package limit).
	ProviderUsage        = "provider.usage"
	ProviderLimitWarning = "provider.limit_warning"
	ProviderLimitReached = "provider.limit_reached"
	ProviderLimitReset   = "provider.limit_reset"
)

// KindInfo describes an event kind for the page.
type KindInfo struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	// Delay: the kind is a timer event and a hook sets how long to wait.
	Delay bool `json:"delay,omitempty"`
}

// Kinds lists every kind a hook can subscribe to, in the order the page shows them.
var Kinds = []KindInfo{
	{AgentTerminated, "An agent is terminated", false},
	{AgentIdle, "An agent has been idle for a while", true},
	{AgentCompleted, "An agent completes a turn", false},
	{AgentTurnEnded, "An agent's turn ends (any outcome)", false},
	{AgentWaiting, "An agent waits for you", false},
	{AgentStarted, "An agent starts a turn", false},
	{AgentCreated, "An agent is created", false},
	{AgentForked, "An agent is forked", false},
	{WorktreeCreated, "An agent creates a git worktree", false},
	{AgentCompacted, "An agent's conversation is compacted", false},
	{CommandStarting, "An agent's command starts", false},
	{AgentQuestionAnswered, "You answer an agent's question", false},
	{MemorySaved, "An agent saves a private note", false},
	{MemorySuggested, "An agent suggests an edit to a workspace memory", false},
	{MemoryShared, "You share an agent's note with the workspace", false},
	{ProviderLimitReached, "A provider's usage limit is reached", false},
	{ProviderLimitWarning, "A provider's usage limit is nearly reached", false},
	{ProviderLimitReset, "A provider's usage limit resets", false},
	{ProviderUsage, "A model call finishes (tokens and cost)", false},
}

func kindInfo(kind string) (KindInfo, bool) {
	for _, k := range Kinds {
		if k.Kind == kind {
			return k, true
		}
	}
	return KindInfo{}, false
}

// Paths are the folders an agent made or worked in, as absolute paths.
type Paths struct {
	// Worktrees are the git worktrees the agent created with `git worktree
	// add`, as it ran them. Only these are ever cleaned.
	Worktrees []string `json:"worktrees"`
	// Touched are files the agent wrote or edited with its file tools.
	Touched []string `json:"touched"`
}

// Event is one thing that happened. It is what hooks match and what a
// command hook receives (as environment variables and as JSON).
type Event struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	At          time.Time `json:"at"`
	WorkspaceID string    `json:"workspaceId"`
	AgentID     int64     `json:"agentId,omitempty"`
	ParentID    int64     `json:"parentId,omitempty"`
	AgentTitle  string    `json:"agentTitle,omitempty"`
	ProjectID   int64     `json:"projectId,omitempty"`
	// ProjectRoot is the project's folder; the sandbox of a command hook is this one.
	ProjectRoot string `json:"projectRoot,omitempty"`
	Paths       Paths  `json:"paths"`
	// Data holds what is particular to the kind (outcome, after, covers, call).
	Data map[string]any `json:"data,omitempty"`
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
