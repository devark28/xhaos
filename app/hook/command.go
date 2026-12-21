package hook

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/tool"
)

// command runs a command hook: the command the owner approved, in the
// sandbox, in the agent's project, with the event in its environment.
//
// It gets no more than the agent has. It is checked against the agent's
// policy as the agent's own command would be: a read-only agent's hook may
// only run read-only commands, and a hook that commits or pushes needs an
// agent whose commits are not blocked. What would only ask the owner runs,
// because the owner approved this command when saving it. It has no secrets
// (the call names none), and the sandbox is the agent's.
//
// Nothing of the event is put into the command text. It reaches the command
// as environment variables only, so a title or a path cannot become code.
func (e *Engine) command(ctx context.Context, h Hook, ev Event) (status, msg string) {
	// The hook may have been edited, turned off or deleted since the event
	// was queued: what runs is what is approved now.
	if cur, err := getHook(e.db, h.WorkspaceID, h.ID); err != nil || !cur.Enabled || cur.Command != h.Command {
		return RunSkipped, "The hook was changed, turned off or deleted before it ran."
	}
	if !h.Approved {
		return RunSkipped, "The command is not approved: open the hook and approve it."
	}
	if ev.ProjectRoot == "" {
		return RunSkipped, "The agent has no project folder to run in."
	}
	// Approval covers the scripts the command names, by content.
	if diff := scriptDiff(approvedFiles(e.db, h.ID)[ev.ProjectRoot], scriptSet(ev.ProjectRoot, h.Command)); len(diff) > 0 {
		e.revoke(h)
		return RunBlocked, "Script changed since approval: " + strings.Join(diff, ", ") + ". Not run. The hook is switched off: read the script, then switch the hook on to approve it again."
	}
	a, err := e.agents.Get(ev.WorkspaceID, ev.AgentID)
	if err != nil {
		return RunFailed, err.Error()
	}
	raw, _ := json.Marshal(map[string]string{"command": h.Command})
	call, err := tool.Prepare(ev.ProjectRoot, llm.ToolCall{ID: "hook-" + ev.ID, Name: "bash", Input: raw})
	if err != nil {
		return RunFailed, err.Error()
	}
	if verdict, why := a.Policy.Gate(call.Effect, call.Commit); verdict == policy.Deny {
		return RunSkipped, "Not run: " + why + "."
	}
	env := Env(h, ev)
	if ev.ProjectRoot != "" {
		env = append(env, "XHAOS_PROJECT_CACHE="+e.Sandbox.ProjectCache(ev.ProjectRoot))
	}
	out, err := tool.ExecuteWith(ctx, ev.ProjectRoot, e.Sandbox, sandbox.Extra{Env: env}, call)
	if err != nil {
		return RunFailed, err.Error()
	}
	return RunOK, out
}

// revoke switches a command hook off and takes its approval away, so that
// it needs the owner again.
func (e *Engine) revoke(h Hook) {
	if _, err := e.db.Exec(`UPDATE hooks SET enabled = 0, approved_hash = '', approved_files = '' WHERE id = ?`, h.ID); err != nil {
		slog.Warn("hook: switch off", "hook", h.ID, "err", err)
		return
	}
	if h.Event == AgentIdle {
		e.ForgetIdle(h.WorkspaceID, h.ID)
	}
}

// envLimit bounds one variable, which the kernel limits to 128 KiB.
const envLimit = 60_000

// Env is the environment a command hook receives for an event.
//
//	XHAOS_EVENT         the kind, e.g. agent.terminated
//	XHAOS_EVENT_ID      a unique id for this event
//	XHAOS_HOOK          the hook's id
//	XHAOS_WORKSPACE     the workspace
//	XHAOS_AGENT         the agent's number (0: none)
//	XHAOS_AGENT_TITLE   its title
//	XHAOS_PARENT        its parent's number (0: none)
//	XHAOS_PROJECT       the project's id (0: none)
//	XHAOS_PROJECT_ROOT  the project's folder
//	XHAOS_PROJECT_CACHE the project's folder in the sandbox cache (set by the command hook runner)
//	XHAOS_WORKTREES     the worktrees the agent created, one per line
//	XHAOS_TOUCHED       the files it wrote, one per line
//	XHAOS_EVENT_JSON    the whole event as JSON (left out when very large)
func Env(h Hook, ev Event) []string {
	clip := func(s string) string {
		if len(s) > envLimit {
			return s[:envLimit]
		}
		return s
	}
	env := []string{
		"XHAOS_EVENT=" + ev.Kind,
		"XHAOS_EVENT_ID=" + ev.ID,
		"XHAOS_HOOK=" + strconv.FormatInt(h.ID, 10),
		"XHAOS_WORKSPACE=" + ev.WorkspaceID,
		"XHAOS_AGENT=" + strconv.FormatInt(ev.AgentID, 10),
		"XHAOS_AGENT_TITLE=" + strings.ReplaceAll(ev.AgentTitle, "\x00", ""),
		"XHAOS_PARENT=" + strconv.FormatInt(ev.ParentID, 10),
		"XHAOS_PROJECT=" + strconv.FormatInt(ev.ProjectID, 10),
		"XHAOS_PROJECT_ROOT=" + ev.ProjectRoot,
		"XHAOS_WORKTREES=" + clip(strings.Join(ev.Paths.Worktrees, "\n")),
		"XHAOS_TOUCHED=" + clip(strings.Join(ev.Paths.Touched, "\n")),
	}
	if b, err := json.Marshal(ev); err == nil && len(b) <= envLimit {
		env = append(env, "XHAOS_EVENT_JSON="+string(b))
	}
	for k, v := range ev.Data {
		if s, ok := v.(string); ok || v != nil {
			if list, isList := v.([]string); isList {
				s = strings.Join(list, "\n") // paths, one per line like XHAOS_WORKTREES
			} else if !ok {
				s = fmt.Sprint(v)
			}
			name := strings.ToUpper(strings.Map(func(r rune) rune {
				if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
					return r
				}
				return '_'
			}, k))
			env = append(env, "XHAOS_DATA_"+name+"="+clip(s))
		}
	}
	return env
}
