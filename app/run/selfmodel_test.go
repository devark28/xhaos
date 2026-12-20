package run_test

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/provider"
)

// limits is a LimitSource a test sets.
type limits struct {
	mu sync.Mutex
	by map[string]provider.Limit
}

func (l *limits) Limit(_, id string) provider.Limit {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.by[id]
}

func (l *limits) set(id string, lim provider.Limit) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.by[id] = lim
}

// selfSetup has two providers, "f" on claude-sonnet-5-5 and "g" on
// claude-opus-5-5 and a model with no price, and an agent on f.
func selfSetup(t *testing.T, steps ...[]llm.ToolCall) (*harness, *limits, agent.Agent) {
	t.Helper()
	lim := &limits{by: map[string]provider.Limit{}}
	h := setupIn(t, t.TempDir(), toolModel(steps...), func(o *backend.Options) { o.Limits = lim })
	for id, models := range map[string][]string{"f": {"claude-sonnet-5-5"}, "g": {"claude-opus-5-5", "mystery"}} {
		if _, err := h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: id, Name: "Provider " + id, Kind: "fake", APIKey: "k", Models: models}); err != nil {
			t.Fatal(err)
		}
	}
	auto := policy.Policy{Access: "rw", Review: "auto", Commit: "allowed"}
	a, err := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Title: "Self switch", Provider: "f", Model: "claude-sonnet-5-5", Policy: &auto})
	if err != nil {
		t.Fatal(err)
	}
	return h, lim, a
}

func (h *harness) ask(t *testing.T, a agent.Agent, key string) {
	t.Helper()
	h.mu.Lock()
	h.events = nil
	h.mu.Unlock()
	if _, err := h.s.Agents.Message(agent.MessageRequest{IdempotencyKey: key, WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: "go"}); err != nil {
		t.Fatal(err)
	}
}

func switchCall(id, prov, model, why string) llm.ToolCall {
	return tc(id, "set_model", map[string]any{"provider": prov, "model": model, "reason": why})
}

func (h *harness) agentNow(t *testing.T, id int64) agent.Agent {
	t.Helper()
	a, err := agent.NewStore(h.s.DB(), nil).Get(ws, id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Whatever its policy, an agent's set_model waits for the owner, shows from,
// to, the reason, the cost and the limits, and only an allow switches it; the
// switch applies from the next turn and is recorded as the agent's own.
func TestAgentSwitchesItselfOnlyWithTheOwnersApproval(t *testing.T) {
	h, lim, a := selfSetup(t, []llm.ToolCall{switchCall("s", "g", "claude-opus-5-5", "the task needs a stronger model")})
	lim.set("g", provider.Limit{State: provider.LimitNear, Detail: "80% of the 5-hour window used"})
	h.ask(t, a, "m1")
	h.waitStatus(t, a.ID, agent.StatusAttention)

	st := h.tools(t, a.ID)["s"]
	if st.State != agent.ToolPending || st.Effect != "model" {
		t.Fatalf("call = %+v: an auto-review, commit-allowed agent must still ask", st)
	}
	for _, want := range []string{"From: f · claude-sonnet-5-5", "To: g · claude-opus-5-5", "Why: the task needs a stronger model",
		"Cost: about 2× the cost per token", "$4 in / $20 out per million, now $2 / $10", "Provider g is close to its limit: 80% of the 5-hour window used", "next turn"} {
		if !strings.Contains(st.Preview, want) {
			t.Errorf("approval lacks %q:\n%s", want, st.Preview)
		}
	}
	if now := h.agentNow(t, a.ID); now.Provider != "f" {
		t.Fatalf("switched before the owner decided: %s %s", now.Provider, now.Model)
	}

	if _, err := h.s.Agents.Decide(agent.DecideRequest{IdempotencyKey: "d", WorkspaceID: ws, AgentID: a.ID, CallID: "s", Allow: true}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if now := h.agentNow(t, a.ID); now.Provider != "g" || now.Model != "claude-opus-5-5" {
		t.Fatalf("agent is on %s %s", now.Provider, now.Model)
	}
	// This turn's remaining model call used the old model; the agent was told so.
	h.fake.mu.Lock()
	for _, turn := range h.fake.turns {
		if turn.Model != "claude-sonnet-5-5" {
			t.Errorf("a call of the running turn used %s", turn.Model)
		}
	}
	h.fake.mu.Unlock()
	if got := h.lastReply(t); !strings.Contains(got, "applies from your next turn") {
		t.Errorf("the agent was told %q", got)
	}
	// History: who, from, to, why.
	var found bool
	h.mu.Lock()
	events := append([]eventlog.Event(nil), h.events...)
	h.mu.Unlock()
	for _, e := range events {
		if e.AgentID != a.ID || e.Kind != agent.EventModel {
			continue
		}
		found = true
		for _, want := range []string{`"byAgent":` + strconv.FormatInt(a.ID, 10), `"fromModel":"claude-sonnet-5-5"`, `"model":"claude-opus-5-5"`, `"reason":"the task needs a stronger model"`, `"running":true`} {
			if !strings.Contains(string(e.Data), want) {
				t.Errorf("model event %s lacks %s", e.Data, want)
			}
		}
	}
	if !found {
		t.Fatal("no model event")
	}
	h.ask(t, a, "m2")
	h.waitStatus(t, a.ID, agent.StatusComplete)
	h.fake.mu.Lock()
	last := h.fake.turns[len(h.fake.turns)-1].Model
	h.fake.mu.Unlock()
	if last != "claude-opus-5-5" {
		t.Errorf("the next turn used %s", last)
	}
}

func TestSelfSwitchDeniedChangesNothing(t *testing.T) {
	h, _, a := selfSetup(t, []llm.ToolCall{switchCall("s", "g", "claude-opus-5-5", "stronger")})
	h.ask(t, a, "m1")
	h.waitStatus(t, a.ID, agent.StatusAttention)
	h.s.Agents.Decide(agent.DecideRequest{IdempotencyKey: "d", WorkspaceID: ws, AgentID: a.ID, CallID: "s", Allow: false})
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if now := h.agentNow(t, a.ID); now.Provider != "f" || now.Model != "claude-sonnet-5-5" {
		t.Fatalf("denied, yet on %s %s", now.Provider, now.Model)
	}
}

// Dangerously allow runs what would ask, but never this.
func TestSelfSwitchAsksEvenUnderDangerouslyAllow(t *testing.T) {
	h, _, a := selfSetup(t, []llm.ToolCall{switchCall("s", "g", "claude-opus-5-5", "stronger")})
	if err := agent.NewStore(h.s.DB(), nil).SetDanger(ws, a.ID, &agent.Danger{Until: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	h.ask(t, a, "m1")
	h.waitStatus(t, a.ID, agent.StatusAttention)
	if st := h.tools(t, a.ID)["s"]; st.State != agent.ToolPending || st.By == "danger" {
		t.Fatalf("under dangerously allow: %+v", st)
	}
}

// Each guardrail refuses the call before it ever asks the owner.
func TestSelfSwitchGuardrails(t *testing.T) {
	cases := []struct {
		name   string
		call   llm.ToolCall
		setup  func(h *harness, lim *limits, a agent.Agent)
		wantIn []string
	}{
		{"a provider known to be out of quota", switchCall("s", "g", "claude-opus-5-5", "x"),
			func(h *harness, lim *limits, a agent.Agent) {
				lim.set("g", provider.Limit{State: provider.LimitOut, Detail: "credit used up"})
			}, []string{"Provider g is known to be out of quota (credit used up)", "Allowed (provider · model): f"}},
		{"a model the project does not allow", switchCall("s", "g", "mystery", "x"),
			func(h *harness, lim *limits, a agent.Agent) {
				allow(t, h, a, project.ModelRef{Provider: "g", Model: "claude-opus-5-5"})
			}, []string{"g mystery is not a model you may switch to", "Allowed (provider · model): g · claude-opus-5-5."}},
		{"a project that allows none", switchCall("s", "g", "claude-opus-5-5", "x"),
			func(h *harness, lim *limits, a agent.Agent) { allow(t, h, a) }, []string{"allows no model for this project"}},
		{"a model that does not exist", switchCall("s", "g", "nope", "x"), nil, []string{"g nope is not a model you may switch to", "g · claude-opus-5-5"}},
		{"the model it already runs on", switchCall("s", "f", "claude-sonnet-5-5", "x"), nil, []string{"already run on f claude-sonnet-5-5"}},
		{"no reason", tc("s", "set_model", map[string]any{"provider": "g", "model": "claude-opus-5-5"}), nil, []string{"give a reason"}},
		{"a reason too long", switchCall("s", "g", "claude-opus-5-5", strings.Repeat("why ", 200)), nil, []string{"keep it to 400"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, lim, a := selfSetup(t, []llm.ToolCall{c.call})
			if c.setup != nil {
				c.setup(h, lim, a)
			}
			h.ask(t, a, "m1")
			h.waitStatus(t, a.ID, agent.StatusComplete) // it never waited for the owner
			st := h.tools(t, a.ID)["s"]
			if st.State != agent.ToolFailed {
				t.Fatalf("call = %+v", st)
			}
			for _, w := range c.wantIn {
				if !strings.Contains(st.Output, w) {
					t.Errorf("refusal lacks %q: %s", w, st.Output)
				}
			}
			if now := h.agentNow(t, a.ID); now.Provider != "f" {
				t.Errorf("agent moved to %s", now.Provider)
			}
		})
	}
}

func allow(t *testing.T, h *harness, a agent.Agent, models ...project.ModelRef) {
	t.Helper()
	if models == nil {
		models = []project.ModelRef{}
	}
	if _, err := h.s.Projects.SetSwitchModels(project.SwitchModelsRequest{WorkspaceID: ws, ProjectID: a.ProjectID, Models: &models}); err != nil {
		t.Fatal(err)
	}
}

// Unknown limits never block: only a known "out" does. And a limit hit while
// the call waits for the owner refuses it when it would run.
func TestSelfSwitchLimitStates(t *testing.T) {
	h, lim, a := selfSetup(t, []llm.ToolCall{switchCall("s", "g", "mystery", "cheaper")})
	h.ask(t, a, "m1")
	h.waitStatus(t, a.ID, agent.StatusAttention)
	st := h.tools(t, a.ID)["s"]
	if st.State != agent.ToolPending || !strings.Contains(st.Preview, "Limits: nothing known about Provider g's limits") || !strings.Contains(st.Preview, "no price known for mystery") {
		t.Fatalf("unknown limit and price: %+v", st)
	}
	lim.set("g", provider.Limit{State: provider.LimitOut, Detail: "rate limited"})
	h.s.Agents.Decide(agent.DecideRequest{IdempotencyKey: "d", WorkspaceID: ws, AgentID: a.ID, CallID: "s", Allow: true})
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if st := h.tools(t, a.ID)["s"]; st.State != agent.ToolFailed || !strings.Contains(st.Output, "out of quota (rate limited)") {
		t.Fatalf("after the limit hit: %+v", st)
	}
	if now := h.agentNow(t, a.ID); now.Provider != "f" {
		t.Fatalf("moved to %s", now.Provider)
	}
}

// With no list set, every configured model is allowed; the owner's list narrows it.
func TestSelfSwitchDefaultsToEveryConfiguredModel(t *testing.T) {
	h, _, a := selfSetup(t, []llm.ToolCall{switchCall("s", "g", "mystery", "x")})
	ps, _ := h.s.Projects.Projects(ws)
	if len(ps) == 0 || ps[0].SwitchModels != nil {
		t.Fatalf("a new project must list no limit: %+v", ps)
	}
	h.ask(t, a, "m1")
	h.waitStatus(t, a.ID, agent.StatusAttention)
	if st := h.tools(t, a.ID)["s"]; st.State != agent.ToolPending {
		t.Fatalf("%+v", st)
	}
}

func TestProjectSwitchModelsRoundTrip(t *testing.T) {
	h, _, a := selfSetup(t)
	want := []project.ModelRef{{Provider: "g", Model: "mystery"}}
	if _, err := h.s.Projects.SetSwitchModels(project.SwitchModelsRequest{WorkspaceID: ws, ProjectID: a.ProjectID, Models: &want}); err != nil {
		t.Fatal(err)
	}
	ps, _ := h.s.Projects.Projects(ws)
	if ps[0].SwitchModels == nil || len(*ps[0].SwitchModels) != 1 || (*ps[0].SwitchModels)[0] != want[0] {
		t.Fatalf("listed %+v", ps[0].SwitchModels)
	}
	bad := []project.ModelRef{{Provider: "g"}}
	if _, err := h.s.Projects.SetSwitchModels(project.SwitchModelsRequest{WorkspaceID: ws, ProjectID: a.ProjectID, Models: &bad}); err == nil {
		t.Fatal("accepted a model with no name")
	}
	if _, err := h.s.Projects.SetSwitchModels(project.SwitchModelsRequest{WorkspaceID: ws, ProjectID: a.ProjectID}); err != nil {
		t.Fatal(err)
	}
	if ps, _ = h.s.Projects.Projects(ws); ps[0].SwitchModels != nil {
		t.Fatalf("lifting the limit left %+v", ps[0].SwitchModels)
	}
}
