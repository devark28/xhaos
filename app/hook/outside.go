package hook

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/tool"
)

// The runners below are what a hook and a workflow step share, so the sandbox,
// the policy gate, the webhook rules and the cache settings are the same
// code, not copies. They do not look at a hook row: the caller has already
// decided that the run is allowed.

// Notify shows text on the page (and, when the page is hidden and the owner
// allowed it, in the browser) and posts it to webhook when that is not empty.
// ev is the event the text is about; it fills in the webhook's body and link.
func (e *Engine) Notify(ctx context.Context, ev Event, text, webhook string) (status, msg string) {
	if e.Live != nil {
		e.Live(Notice{WorkspaceID: ev.WorkspaceID, Kind: NoticeNotify, Text: clipRunes(text, 300), AgentID: ev.AgentID})
	}
	msg = "Shown on the page: " + text
	if webhook != "" {
		host := hostOf(webhook)
		code, err := e.postWebhook(ctx, webhook, ev, text)
		if err != nil {
			return RunFailed, msg + "\nWebhook " + host + ": " + err.Error()
		}
		msg += fmt.Sprintf("\nWebhook %s: sent (%d).", host, code)
	}
	return RunOK, msg
}

// CheckWebhook says why an address may not be a webhook ("" when it may).
func CheckWebhook(raw string) error { return checkWebhook(raw) }

// AgentLink is the address of an agent's card on the page ("" when unknown).
func (e *Engine) AgentLink(id int64) string { return e.agentLink(id) }

// CommandRun is one command to run in the sandbox.
type CommandRun struct {
	// Event is the event the run belongs to; its project folder is the default
	// place to run, and it fills the XHAOS_* variables.
	Event Event
	// Dir is the folder to run in; empty: the event's project folder.
	Dir string
	// Command is the text. Nothing of the event is put into it.
	Command string
	// Policy gates the command as an agent's own would be: read-only runs only
	// read-only commands, and a commit or push needs a policy that allows it.
	Policy policy.Policy
	// Hook is the hook that runs it (zero for a workflow: XHAOS_HOOK is 0).
	Hook Hook
	// Env: more variables, added to the event's (XHAOS_WORKFLOW, XHAOS_RUN, …).
	Env []string
	// ID names the call (for logs).
	ID string
	// Stdin is text the command reads on its standard input (a workflow's
	// `input`, as one JSON object). Empty: nothing is fed.
	Stdin string
}

// RunCommand runs a command the owner approved, in the sandbox, with the event
// in its environment and no secrets. status is RunOK, RunFailed (the command
// failed: output says how) or RunSkipped (the gate refused it).
func (e *Engine) RunCommand(ctx context.Context, r CommandRun) (status, output string) {
	dir := r.Dir
	if dir == "" {
		dir = r.Event.ProjectRoot
	}
	if dir == "" {
		return RunSkipped, "There is no project folder to run in."
	}
	call, err := tool.Prepare(dir, llm.ToolCall{ID: "wf-" + r.ID, Name: "bash", Input: bashInput(r.Command)})
	if err != nil {
		return RunFailed, err.Error()
	}
	if verdict, why := r.Policy.Gate(call.Effect, call.Commit); verdict == policy.Deny {
		return RunSkipped, "Not run: " + why + "."
	}
	env := append(Env(r.Hook, r.Event), r.Env...)
	env = append(env, "XHAOS_PROJECT_CACHE="+e.Sandbox.ProjectCache(dir))
	if r.Stdin != "" {
		// The gate above judged the command as written. What runs reads the
		// input from a variable, so the sandbox needs no stdin of its own.
		env = append(env, "XHAOS_STDIN="+r.Stdin)
		if call, err = tool.Prepare(dir, llm.ToolCall{ID: "wf-" + r.ID, Name: "bash", Input: bashInput("{\n" + r.Command + "\n} <<<\"$XHAOS_STDIN\"")}); err != nil {
			return RunFailed, err.Error()
		}
	}
	out, err := tool.ExecuteWith(ctx, dir, e.Sandbox, sandbox.Extra{Env: env}, call)
	if err != nil {
		return RunFailed, err.Error()
	}
	return RunOK, out
}

// ScriptSet is the fingerprint of the scripts a command names, by content.
func ScriptSet(root, command string) map[string]string { return scriptSet(root, command) }

// ScriptDiff names the scripts that differ between two fingerprints.
func ScriptDiff(approved, now map[string]string) []string { return scriptDiff(approved, now) }

// HashCommand is the hash an approval of a command text is kept as.
func HashCommand(c string) string { return hashCommand(c) }

// CleanCaches removes build caches for the event's agent, as a clean_caches
// hook does.
func (e *Engine) CleanCaches(ctx context.Context, ev Event) (status, msg string, freed int64) {
	return e.cleanCaches(ctx, ev.WorkspaceID, ev)
}

func bashInput(command string) []byte {
	b, _ := json.Marshal(map[string]string{"command": command})
	return b
}
