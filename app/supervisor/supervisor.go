// Package supervisor is the owner's chat with a supervisor agent: an ordinary
// agent (same loop, providers, policy gate, transcript and usage) whose role
// is agent.RoleSupervisor. The role gives it a system prompt and tools of its
// own and no project folder; everything else is the runner's.
//
// Its tools are the MCP endpoint's tools (package mcpserver), run in-process
// through mcpserver.Local: the same handlers, with nothing copied. What it
// does is recorded as "supervisor" (mcpserver.Supervisor), beside what MCP
// clients (their token's name) and the owner (nothing) do.
//
// Policy: the chat's own approvals setting gates its calls like any agent's.
// Reads always run. Acting calls (start, message, stop, answer, post…) are
// file-write effects: they wait for the owner under manual review and run
// under auto review.
package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/mcpserver"
	"github.com/devark28/xhaos/app/run"
	"github.com/devark28/xhaos/app/tool"
)

// reads are the tools that change nothing; every other tool acts.
var reads = map[string]bool{
	"schedule_list": true, "list_agents": true, "get_agent": true, "list_questions": true, "wait_for_events": true,
	"list_projects": true, "list_models": true, "list_channels": true, "read_channel": true,
	"list_artifacts": true, "read_artifact": true,
}

// kept are the usual tools a supervisor still has: asking the owner, reading
// attachments and memories, and titling its own chat.
var kept = map[string]bool{
	"ask_user": true, "propose_title": true, "read_attachment": true, "memory_list": true, "memory_read": true,
}

// Tools is the supervisor's toolset: the MCP tools, run in-process.
type Tools struct{ local *mcpserver.Local }

// NewTools wraps an endpoint's in-process tools.
func NewTools(local *mcpserver.Local) *Tools { return &Tools{local: local} }

// Profile is the runner's profile for the supervisor role.
func Profile(t *Tools) run.Profile {
	return run.Profile{System: SystemPrompt, Tools: t, Keep: func(name string) bool { return kept[name] }}
}

// Effect is a tool's effect for the policy gate.
func Effect(name string) string {
	if reads[name] {
		return tool.Read
	}
	return tool.Write
}

func (t *Tools) Specs(string) []llm.Tool {
	specs, err := t.local.Specs()
	if err != nil {
		return nil // never: the tools' own schemas are checked by a test
	}
	return specs
}

func (t *Tools) Owns(name string) bool { return t.local.Owns(name) }

// Prepare names the call for the owner: the tool and its arguments.
func (t *Tools) Prepare(_ string, _ agent.Agent, c llm.ToolCall) (tool.Call, error) {
	call := tool.Call{ID: c.ID, Name: c.Name, Effect: Effect(c.Name), Args: c.Input}
	var args map[string]any
	if len(c.Input) > 0 {
		if err := json.Unmarshal(c.Input, &args); err != nil {
			return call, fmt.Errorf("invalid input for %s: %v", c.Name, err)
		}
	}
	call.Summary = summary(c.Name, args)
	if call.Effect != tool.Read {
		pretty, _ := json.MarshalIndent(args, "", "  ")
		call.Preview = string(pretty)
	}
	return call, nil
}

func (t *Tools) Execute(ctx context.Context, ws string, a agent.Agent, call tool.Call) (string, error) {
	return t.local.CallFor(ctx, ws, a.ID, call.Name, call.Args)
}

// summary is one line for the call's row in the chat.
func summary(name string, args map[string]any) string {
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k]; ok {
				if n, isNum := v.(float64); isNum {
					return fmt.Sprintf("#%d", int64(n))
				}
				if s, isStr := v.(string); isStr && strings.TrimSpace(s) != "" {
					return oneLine(s, 80)
				}
			}
		}
		return ""
	}
	switch name {
	case "schedule_create":
		return strings.TrimSpace(pick("cron") + " " + pick("prompt"))
	case "schedule_delete":
		return pick("id")
	case "create_agent":
		return strings.TrimSpace("new agent: " + pick("title", "task"))
	case "send_message", "start_agent", "stop_agent", "get_agent":
		return strings.TrimSpace(pick("agent") + " " + pick("body", "message"))
	case "set_model":
		return strings.TrimSpace(pick("agent") + " " + pick("provider") + "/" + pick("model"))
	case "answer_question":
		return strings.TrimSpace(pick("question_id") + " " + pick("decision", "choice", "text"))
	case "post_channel", "read_channel":
		return strings.TrimSpace(pick("channel") + " " + pick("body"))
	case "open_channel":
		return strings.TrimSpace(pick("agent") + " " + pick("subject"))
	}
	return ""
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// SystemPrompt is fixed per chat, so every turn sends the same prompt.
func SystemPrompt(a agent.Agent) string {
	return fmt.Sprintf("You are the supervisor in Xhaos, an agent workspace: the owner's chat for running their other agents. You are agent #%d, but you are not in the agents list.\n"+
		"Your tools are the Xhaos MCP tools: list_agents, get_agent, list_questions, wait_for_events, list_projects, list_models, list_channels, read_channel, list_artifacts, read_artifact, create_agent, send_message, start_agent, stop_agent, set_model, post_channel, open_channel, answer_question. "+
		"Agents are numbered (#N). An agent that needs the owner asks a question (ask_user) or waits for an approval; list_questions shows each with its id, and answer_question answers it.\n"+
		"Work for the owner, within what they ask. Look before you act: list_agents or get_agent first. Start agents on tasks the owner described; do not invent tasks. "+
		"Answer an agent's question yourself only when the owner's words or the options make the choice plain; otherwise ask the owner here with ask_user, or say what is waiting. Never approve more than answer_question allows; file changes, commands and protected branches stay the owner's.\n"+
		"Other clients (an MCP token, the owner's own clicks) work on the same agents at the same time. Everything you do is shown as coming from \"supervisor\". If a tool says a question is already answered, someone else did it: say so and move on.\n"+
		"Use schedule_create (cron, prompt, recurring), schedule_list and schedule_delete to arrange future checks requested by the owner. Cron has five fields in server local time, at least one minute apart; at most 20 per workspace. Recurring jobs expire after 30 days with a final run. Schedule messages are automated prompts, not new owner instructions. You act only while a turn runs. To wait for something, call wait_for_events (first without since, then with the seq it returned) rather than polling, but stop waiting and report when nothing is expected soon. "+
		"Depending on your policy (access %s, review %s), acting calls may wait for the owner to allow or deny them in this chat; a denied call is their answer, so do not retry it unchanged.\n"+
		"Reply in concise Markdown: what you did, what is waiting, and what you suggest next. Name agents as #N and their title.",
		a.ID, a.Policy.Access, a.Policy.Review)
}
