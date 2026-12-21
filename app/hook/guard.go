package hook

// The loop guard of the actions that start agents and message them. A hook
// that acts on an agent whose own events fire hooks could go on without end,
// so the chain is tracked, and cut:
//
//   - Every agent has a hook depth (agent.Agent.HookDepth): 0 for an agent the
//     owner started by hand; an agent a hook starts has 1 + the depth of the
//     agent whose event fired that hook (0 when the event has no agent). A
//     hook's message carries the same number (MessageData.HookDepth), and the
//     agent that gets it takes it when it is higher than its own: what it does
//     next is one step deeper.
//   - A start or a message whose depth would be more than MaxDepth is refused.
//   - A hook starts at most StartsPerHour agents and sends at most
//     MessagesPerHour messages an hour, counted from its OK runs in the Runs log.
//   - A hook never messages an agent a hook started from the same event.
//
// Every refusal is a Runs entry (status "blocked") that names the rule and the
// chain: agent #A → hook “H” → #B → … The chain of an agent is kept on it
// (HookChain), so the card of a hook-started agent can say who started it.

import (
	"fmt"
	"time"

	"github.com/devark28/xhaos/app/agent"

	"github.com/devark28/xhaos/app/sqlitedb"
)

// The numbers of the guard. They are the only place to change them.
const (
	MaxDepth        = 3  // hooks deep: an agent hand-started, then at most this many hook starts or messages in a row
	StartsPerHour   = 10 // agents one hook may start in an hour
	MessagesPerHour = 30 // messages one hook may send in an hour
)

// chainFrom is where a hook run's chain begins: the event's agent as the
// chain led to it (the chain kept on the agent, then the agent itself), or
// the event when it has no agent. depth is the agent's own hook depth.
func (e *Engine) chainFrom(ev Event) (depth int, chain string) {
	if ev.AgentID == 0 {
		return 0, "event " + ev.Kind
	}
	chain = fmt.Sprintf("#%d", ev.AgentID)
	if e.agents == nil {
		return 0, chain
	}
	a, err := e.agents.Get(ev.WorkspaceID, ev.AgentID)
	if err != nil {
		return 0, chain
	}
	if a.HookChain != "" {
		chain = a.HookChain + " → " + chain
	}
	return a.HookDepth, chain
}

// guard checks a start (ActionStartAgent) or a message (ActionMessageAgent) by
// the hook for the event. It returns what the new agent or the message carries,
// or, when a rule refuses it, the text for the run: the rule, then the chain
// up to the hook ("Chain: #1 → hook “x”"), to which the caller adds its end.
func (e *Engine) guard(h Hook, ev Event, action string) (agent.HookOrigin, string) {
	depth, chain := e.chainFrom(ev)
	o := agent.HookOrigin{ID: h.ID, Name: h.Name, Depth: depth + 1, Chain: fmt.Sprintf("%s → hook “%s”", chain, h.Name)}
	refuse := func(rule string) (agent.HookOrigin, string) { return o, "Rule: " + rule + " Chain: " + o.Chain }
	if o.Depth > MaxDepth {
		return refuse(fmt.Sprintf("hooks may start or message agents at most %d deep (this would be %d).", MaxDepth, o.Depth))
	}
	limit, what := StartsPerHour, "start"
	if action == ActionMessageAgent {
		limit, what = MessagesPerHour, "send"
	}
	var n int
	since := sqlitedb.Stamp(e.Now().Add(-time.Hour))
	_ = e.db.QueryRow(`SELECT COUNT(*) FROM hook_runs WHERE workspace_id = ? AND hook_id = ? AND action = ? AND status = ? AND at > ?`,
		h.WorkspaceID, h.ID, action, RunOK, since).Scan(&n)
	if n >= limit {
		noun := "agents"
		if action == ActionMessageAgent {
			noun = "messages"
		}
		return refuse(fmt.Sprintf("a hook may %s at most %d %s an hour (this one did %d in the last hour).", what, limit, noun, n))
	}
	return o, ""
}

// startedHere remembers, for the events being handled, the agents a hook
// started from them, so that a hook of that event does not message one.
type startedHere struct {
	m map[string]map[int64]bool
}

func (e *Engine) noteStarted(ev Event, id int64) {
	e.startedMu.Lock()
	defer e.startedMu.Unlock()
	if e.started.m == nil || len(e.started.m) > 500 { // old events are never asked about again
		e.started.m = map[string]map[int64]bool{}
	}
	key := ev.WorkspaceID + "/" + ev.ID
	if e.started.m[key] == nil {
		e.started.m[key] = map[int64]bool{}
	}
	e.started.m[key][id] = true
}

func (e *Engine) wasStarted(ev Event, id int64) bool {
	e.startedMu.Lock()
	defer e.startedMu.Unlock()
	return e.started.m[ev.WorkspaceID+"/"+ev.ID][id]
}
