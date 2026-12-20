package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/tool"
)

const setModel = "set_model"

// maxReason is the longest reason an agent may give for a switch.
const maxReason = 400

// ModelSwitch is what an agent needs to switch its own model (set_model, the
// internal half of the tool that MCP also has, see package mcpserver). The
// runner offers the tool only when this is set.
type ModelSwitch struct {
	// Apply makes the switch (agent.Service.SetModel); the runner calls it
	// once the owner approved.
	Apply func(agent.ModelRequest) (agent.Agent, error)
	// Allowed lists the models agents of a project may switch themselves to;
	// restricted is false when the owner set no list (every configured
	// model is allowed).
	Allowed func(ws string, projectID int64) (list []project.ModelRef, restricted bool, err error)
	// Price is a model's USD price per million input and output tokens, for
	// the approval card's relative cost.
	Price func(model string) (in, out float64, ok bool)
	// Limits is the hook for provider usage and limit events (see
	// provider.LimitSource). Nil: every provider's state is unknown.
	Limits provider.LimitSource
}

// selfModel is set_model for an agent's own use. Whatever the agent's policy,
// and even under dangerously allow, every call waits for the owner (effect
// model): the card shows from and to, the agent's reason, the relative cost
// and the target provider's limit state. The switch applies from the agent's
// next turn, like the owner's own (agent.Service.SetModel).
type selfModel struct{ r *Runner }

func (t selfModel) on() bool { return t.r.ModelSwitch != nil && t.r.ModelSwitch.Apply != nil }

func (t selfModel) Owns(name string) bool { return t.on() && name == setModel }

func (t selfModel) Specs(string) []llm.Tool {
	if !t.on() {
		return nil
	}
	return []llm.Tool{{Name: setModel,
		Description: fmt.Sprintf("Ask the owner to switch YOUR OWN provider and model, keeping your history, for example because your provider is out of credit or limited, or the task needs a stronger or a cheaper model. The owner always decides: the call waits for their approval, and they see where from and to, your reason, the cost and the provider's limits. You may only choose models the owner allowed for this project (the error lists them), and a provider known to be out of quota is refused. The switch applies from your next turn, not mid-call: after the tool answers, finish your turn with a plain reply (no tool call) for it to take effect. provider and model: from the list the error gives. reason: one short sentence for the owner, at most %d characters.", maxReason),
		Schema:      llm.ToolSchema{Properties: map[string]any{"provider": str, "model": str, "reason": str}, Required: []string{"provider", "model", "reason"}}}}
}

// Catalog describes the tool for the Tools panel. It is also in the MCP
// endpoint's list: the two halves are one tool for two callers.
func (t selfModel) Catalog() []tool.Info {
	var out []tool.Info
	for _, s := range t.Specs("") {
		out = append(out, tool.Info{Name: s.Name, Description: s.Description, Effect: tool.Model, Source: "built-in", Audience: tool.Both})
	}
	return out
}

type selfModelInput struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Reason   string `json:"reason"`
}

// choice is a checked switch: where to and why.
type choice struct {
	in       selfModelInput
	to       provider.Provider
	from     provider.Provider
	fromName string
	limit    provider.Limit
}

// check applies every guardrail. It runs when the call is prepared (so a bad
// call fails without asking the owner) and again right before it runs (so
// what changed while the call waited, a limit hit or a narrowed list, still
// refuses it).
func (t selfModel) check(ws string, a agent.Agent, raw json.RawMessage) (choice, error) {
	var c choice
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c.in); err != nil {
		return c, fmt.Errorf("invalid input for %s: %v", setModel, err)
	}
	c.in.Provider, c.in.Model, c.in.Reason = strings.TrimSpace(c.in.Provider), strings.TrimSpace(c.in.Model), strings.Join(strings.Fields(c.in.Reason), " ")
	if c.in.Provider == "" || c.in.Model == "" {
		return c, errors.New("give both provider and model")
	}
	if c.in.Reason == "" {
		return c, errors.New("give a reason: the owner reads it when they decide")
	}
	if n := len([]rune(c.in.Reason)); n > maxReason {
		return c, fmt.Errorf("the reason is %d characters; keep it to %d", n, maxReason)
	}
	choices, err := t.choices(ws, a)
	if err != nil {
		return c, err
	}
	var from, to *provider.Provider
	list, _ := t.r.providers.List(ws)
	for i := range list {
		if list[i].ID == a.Provider {
			from = &list[i]
		}
		if list[i].ID == c.in.Provider {
			to = &list[i]
		}
	}
	allowed := slices.ContainsFunc(choices, func(m project.ModelRef) bool { return m.Provider == c.in.Provider && m.Model == c.in.Model })
	if !allowed {
		return c, fmt.Errorf("%s %s is not a model you may switch to. %s", c.in.Provider, c.in.Model, offered(choices))
	}
	if c.in.Provider == a.Provider && c.in.Model == a.Model {
		return c, fmt.Errorf("you already run on %s %s", a.Provider, a.Model)
	}
	if to == nil { // the list came from the same providers; only a race gets here
		return c, fmt.Errorf("provider %q is no longer set up", c.in.Provider)
	}
	c.to = *to
	if from != nil {
		c.from = *from
	}
	c.fromName = a.Provider
	if c.limit = t.limit(ws, c.in.Provider); c.limit.State == provider.LimitOut {
		why := c.limit.Detail
		if why == "" {
			why = "it is out of credit or at its usage limit"
		}
		msg := fmt.Sprintf("%s is known to be out of quota (%s); choose another model. %s", to.Name, why, offered(without(choices, c.in.Provider)))
		if !c.limit.ResetsAt.IsZero() {
			msg = fmt.Sprintf("%s is known to be out of quota (%s; resets %s); choose another model. %s", to.Name, why, c.limit.ResetsAt.Format("Mon 15:04"), offered(without(choices, c.in.Provider)))
		}
		return c, errors.New(msg)
	}
	return c, nil
}

func (t selfModel) limit(ws, providerID string) provider.Limit {
	if t.r.ModelSwitch.Limits == nil {
		return provider.Limit{State: provider.LimitUnknown}
	}
	l := t.r.ModelSwitch.Limits.Limit(ws, providerID)
	if l.State == "" {
		l.State = provider.LimitUnknown
	}
	return l
}

// choices is every model the agent may switch to: the configured models,
// narrowed by the project's list when the owner set one, and not the one it
// already runs on.
func (t selfModel) choices(ws string, a agent.Agent) ([]project.ModelRef, error) {
	list, err := t.r.providers.List(ws)
	if err != nil {
		return nil, err
	}
	var allowed []project.ModelRef
	restricted := false
	if f := t.r.ModelSwitch.Allowed; f != nil && a.ProjectID != 0 {
		if allowed, restricted, err = f(ws, a.ProjectID); err != nil {
			return nil, err
		}
	}
	var out []project.ModelRef
	for _, p := range list {
		for _, m := range p.Models {
			ref := project.ModelRef{Provider: p.ID, Model: m}
			if restricted && !slices.Contains(allowed, ref) {
				continue
			}
			out = append(out, ref)
		}
	}
	return out, nil
}

func without(list []project.ModelRef, providerID string) []project.ModelRef {
	return slices.DeleteFunc(slices.Clone(list), func(m project.ModelRef) bool { return m.Provider == providerID })
}

func offered(list []project.ModelRef) string {
	if len(list) == 0 {
		return "The owner allows no model for this project, so you cannot switch."
	}
	var s []string
	for _, m := range list {
		s = append(s, m.Provider+" · "+m.Model)
	}
	return "Allowed (provider · model): " + strings.Join(s, "; ") + "."
}

// cost says what the new model costs next to the current one, from the
// per-token prices; subscription kinds are not billed per token.
func (t selfModel) cost(c choice, a agent.Agent) string {
	price := t.r.ModelSwitch.Price
	billed := func(p provider.Provider) bool { return p.Kind != "claude-cli" && p.Kind != "codex-cli" }
	if price == nil {
		return "no price information"
	}
	inN, outN, okN := price(c.in.Model)
	inO, outO, okO := price(a.Model)
	var s string
	switch {
	case !okN:
		s = fmt.Sprintf("no price known for %s", c.in.Model)
	case !okO:
		s = fmt.Sprintf("$%s in / $%s out per million tokens (no price known for %s to compare)", num(inN), num(outN), a.Model)
	case inO+outO == 0:
		s = fmt.Sprintf("$%s in / $%s out per million tokens", num(inN), num(outN))
	default:
		r := (inN + outN) / (inO + outO)
		switch {
		case r > 0.95 && r < 1.05:
			s = "about the same per token"
		case r >= 1.05:
			s = fmt.Sprintf("about %s× the cost per token", num(r))
		default:
			s = fmt.Sprintf("about %s× the cost per token (cheaper)", num(r))
		}
		s += fmt.Sprintf(" ($%s in / $%s out per million, now $%s / $%s)", num(inN), num(outN), num(inO), num(outO))
	}
	if !billed(c.to) {
		s += "; on a subscription, which is not billed per token"
	}
	return s
}

func num(f float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", f), "0"), ".")
}

func limitText(c choice) string {
	name := c.to.Name
	if name == "" {
		name = c.to.ID
	}
	detail := ""
	if c.limit.Detail != "" {
		detail = ": " + c.limit.Detail
	}
	switch c.limit.State {
	case provider.LimitOK:
		return name + " has room left" + detail
	case provider.LimitNear:
		return name + " is close to its limit" + detail
	}
	return "nothing known about " + name + "'s limits"
}

// Prepare checks the switch against the guardrails and writes the owner's
// card. The effect is model: it always asks.
func (t selfModel) Prepare(ws string, a agent.Agent, c llm.ToolCall) (tool.Call, error) {
	call := tool.Call{ID: c.ID, Name: c.Name, Effect: tool.Model, Args: c.Input}
	ch, err := t.check(ws, a, c.Input)
	if err != nil {
		return call, err
	}
	call.Summary = fmt.Sprintf("%s · %s (now %s · %s)", ch.in.Provider, ch.in.Model, a.Provider, a.Model)
	call.Preview = fmt.Sprintf("From: %s · %s\nTo: %s · %s\nWhy: %s\nCost: %s\nLimits: %s\nApplies from its next turn; the history stays.",
		a.Provider, a.Model, ch.in.Provider, ch.in.Model, ch.in.Reason, t.cost(ch, a), limitText(ch))
	return call, nil
}

func (t selfModel) Execute(_ context.Context, ws string, a agent.Agent, call tool.Call) (string, error) {
	ch, err := t.check(ws, a, call.Args)
	if err != nil {
		return "", err
	}
	if _, err := t.r.ModelSwitch.Apply(agent.ModelRequest{IdempotencyKey: "selfswitch-" + call.ID, WorkspaceID: ws, AgentID: a.ID,
		Provider: ch.in.Provider, Model: ch.in.Model, SelfBy: a.ID, SelfReason: ch.in.Reason}); err != nil {
		return "", err
	}
	return fmt.Sprintf("The owner approved: you switch from %s %s to %s %s. It applies from your next turn, not this one (this turn goes on with %s). Finish this turn with a plain reply, no tool call, for it to take effect; your history stays.",
		a.Provider, a.Model, ch.in.Provider, ch.in.Model, a.Model), nil
}
