package workflow

import (
	"strings"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/hook"
)

// startable are the events that can start a run: the ones the hook engine
// makes, and the ones the workflow engine makes itself (agent.idle from its
// timers, webhook.received from its inbox links, workflow.run_finished at a
// run's end). custom.<name> is any name (Startable).
var startable = map[string]bool{
	hook.AgentCreated:         true,
	hook.AgentStarted:         true,
	hook.AgentTurnEnded:       true,
	hook.AgentCompleted:       true,
	hook.AgentWaiting:         true,
	hook.AgentTerminated:      true,
	hook.WorktreeCreated:      true,
	hook.ProviderLimitWarning: true,
	hook.ProviderLimitReached: true,
	hook.ProviderLimitReset:   true,
	hook.MemorySaved:          true,
	hook.AgentIdle:            true,
	WebhookReceived:           true,
	ManualRun:                 true,
	RunFinished:               true,
}

// The kinds the workflow engine makes itself.
const (
	WebhookReceived = "webhook.received"
	ManualRun       = "manual.run"
	RunFinished     = "workflow.run_finished"
)

// Startable says whether an event type can start a run now.
func Startable(kind string) bool { return startable[kind] || IsCustom(kind) }

// A Lookup finds what an event is about.
type Lookup struct {
	// Agent returns an agent.
	Agent func(ws string, id int64) (agent.Agent, error)
	// ProjectName returns a project's name ("" when unknown).
	ProjectName func(ws string, id int64) string
}

// view turns a hook event into the `event.…` shape of docs section 4.4. One
// function, so the checker's field lists and the runtime agree (a test walks
// every startable type). depth and chain say how many workflow starts led to
// the agent the event is about.
func (l Lookup) view(ev hook.Event) (view map[string]any, depth int, chain []string) {
	view = map[string]any{}
	d := ev.Data
	str := func(k string) string { s, _ := d[k].(string); return s }
	// What the engine made itself carries its depth and chain in its data.
	carried := func() {
		if n, ok := number(d["depth"]); ok {
			depth = int(n)
		}
		switch c := d["chain"].(type) {
		case []string:
			chain = c
		case []any:
			for _, x := range c {
				if s, ok := x.(string); ok {
					chain = append(chain, s)
				}
			}
		}
	}
	switch {
	case IsCustom(ev.Kind):
		carried()
		view["name"], view["data"], view["emitted_by"], view["project"] = strings.TrimPrefix(ev.Kind, "custom."), d["data"], str("emitted_by"), str("project")
		view["emitter"] = d["emitter"]
		return view, depth, chain
	case ev.Kind == RunFinished:
		carried()
		view["workflow"], view["run"], view["status"] = str("workflow"), d["run"], str("status")
		return view, depth, chain
	case ev.Kind == ManualRun:
		view["by"], view["data"], view["workflow"] = str("by"), d["data"], str("workflow")
		return view, depth, chain
	case ev.Kind == WebhookReceived:
		view["body"], view["name"], view["workflow"] = d["body"], str("name"), str("workflow")
		return view, depth, chain
	}
	switch {
	case strings.HasPrefix(ev.Kind, "agent.") || ev.Kind == hook.WorktreeCreated || ev.AgentID != 0:
		a := map[string]any{"id": ev.AgentID, "title": ev.AgentTitle, "parent": ev.ParentID, "project": "", "provider": "", "model": "", "origin": "owner", "workflow": ""}
		if l.ProjectName != nil && ev.ProjectID != 0 {
			a["project"] = l.ProjectName(ev.WorkspaceID, ev.ProjectID)
		}
		if l.Agent != nil && ev.AgentID != 0 {
			if ag, err := l.Agent(ev.WorkspaceID, ev.AgentID); err == nil {
				a["provider"], a["model"] = ag.Provider, ag.Model
				if ag.StartedByHook != 0 {
					// Hooks and workflows are one thing to a workflow's `where`.
					a["origin"], a["workflow"] = "workflow", ag.StartedByHookName
					depth = ag.HookDepth
					if ag.HookChain != "" {
						chain = strings.Split(ag.HookChain, " → ")
					}
				}
			}
		}
		view["agent"] = a
		view["git"] = map[string]any{"branch": "", "worktree": "", "head": "", "changed_files": []any{}}
		view["result"] = nil
	}
	switch ev.Kind {
	case hook.AgentTurnEnded:
		view["outcome"] = str("outcome")
	case hook.WorktreeCreated:
		view["path"], view["repo"] = str("path"), str("repo")
	case hook.ProviderLimitWarning, hook.ProviderLimitReached, hook.ProviderLimitReset:
		view["provider"], view["window"], view["resets_at"] = str("provider"), str("window"), d["resetsAt"]
		if ev.Kind == hook.ProviderLimitWarning {
			view["utilization"] = d["utilization"]
		}
	case hook.MemorySaved:
		view["id"], view["source"] = d["id"], d["source"]
	}
	return view, depth, chain
}
