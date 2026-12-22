package hook_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/web"
)

// notices collects what the page would be told.
type notices struct {
	mu   sync.Mutex
	list []hook.Notice
}

func (n *notices) hear(x hook.Notice) { n.mu.Lock(); n.list = append(n.list, x); n.mu.Unlock() }
func (n *notices) texts() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, x := range n.list {
		if x.Kind == hook.NoticeNotify {
			out = append(out, x.Text)
		}
	}
	return out
}

// withG adds a second provider, "g" with model "m2", where agents can go.
func withG(t *testing.T, e *env) {
	t.Helper()
	if _, err := e.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "g", Kind: "fake", APIKey: "k", Models: []string{"m2"}}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) save(req hook.SaveRequest) hook.Hook {
	e.t.Helper()
	req.WorkspaceID, req.Enabled = ws, true
	h, err := e.s.Hooks.Save(req)
	if err != nil {
		e.t.Fatalf("save %+v: %v", req, err)
	}
	return h
}

func (e *env) agents() map[int64]agent.Agent {
	e.t.Helper()
	snap, err := e.s.Agents.Roster(ws)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[int64]agent.Agent{}
	for _, a := range snap.Agents {
		out[a.ID] = a
	}
	return out
}

func (e *env) modelOf(id int64) string {
	a := e.agents()[id]
	return a.Provider + " " + a.Model
}

func (e *env) emit(kind string, agentID int64, data map[string]any) {
	e.s.HookEngine.Emit(hook.Event{Kind: kind, WorkspaceID: ws, AgentID: agentID, Data: data})
	e.flush()
}

// lastRun is the newest run of the hook.
func (e *env) lastRun(h hook.Hook) hook.Run {
	e.t.Helper()
	for _, r := range e.runs() {
		if r.HookID == h.ID {
			return r
		}
	}
	e.t.Fatalf("hook %q never ran", h.Name)
	return hook.Run{}
}

func (e *env) runsOf(h hook.Hook) []hook.Run {
	var out []hook.Run
	for _, r := range e.runs() {
		if r.HookID == h.ID {
			out = append(out, r)
		}
	}
	return out
}

// ---- every action takes every event and every project --------------------------------

func TestEveryActionTakesEveryEventAndProject(t *testing.T) {
	e := setup(t)
	withG(t, e)
	actions := map[string]hook.Options{
		hook.ActionNotify:       {Message: "$XHAOS_EVENT"},
		hook.ActionStartAgent:   {Task: "look at $XHAOS_AGENT", Provider: "f", Model: "m1"},
		hook.ActionSwitchModel:  {Provider: "g", Model: "m2", Who: hook.WhoProviderAgents},
		hook.ActionMessageAgent: {Message: "hello $XHAOS_AGENT", Target: hook.TargetParent},
	}
	for action, opts := range actions {
		for _, k := range hook.Kinds {
			for _, project := range []int64{0, e.proj.ID} {
				req := hook.SaveRequest{WorkspaceID: ws, Event: k.Kind, ProjectID: project, Action: action, Options: opts, Enabled: true}
				if k.Delay {
					req.AfterSecs = 3600
				}
				h, err := e.s.Hooks.Save(req)
				if err != nil {
					t.Fatalf("%s on %s in %d: %v", action, k.Kind, project, err)
				}
				if !h.Enabled || h.Options != opts {
					t.Fatalf("%s on %s: saved as %+v", action, k.Kind, h)
				}
			}
		}
	}
	o, _ := e.s.Hooks.Hooks(ws)
	if want := len(actions) * len(hook.Kinds) * 2; len(o.Hooks) != want {
		t.Fatalf("%d hooks, want %d", len(o.Hooks), want)
	}
}

func TestActionOptionsAreChecked(t *testing.T) {
	e := setup(t)
	withG(t, e)
	for name, req := range map[string]hook.SaveRequest{
		"start without a task":          {Action: hook.ActionStartAgent, Options: hook.Options{Provider: "f", Model: "m1"}},
		"start without a model":         {Action: hook.ActionStartAgent, Options: hook.Options{Task: "x"}},
		"start on an unknown model":     {Action: hook.ActionStartAgent, Options: hook.Options{Task: "x", Provider: "f", Model: "nope"}},
		"start in a stranger's project": {Action: hook.ActionStartAgent, Options: hook.Options{Task: "x", Provider: "f", Model: "m1", ProjectID: 999}},
		"switch without a model":        {Action: hook.ActionSwitchModel, Options: hook.Options{Who: hook.WhoEventAgent}},
		"switch to an unknown provider": {Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "zz", Model: "m1"}},
		"switch of nobody":              {Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "g", Model: "m2", Who: "everyone"}},
		"webhook is ftp":                {Action: hook.ActionNotify, Options: hook.Options{WebhookURL: "ftp://x.example/hook"}},
		"webhook has a password":        {Action: hook.ActionNotify, Options: hook.Options{WebhookURL: "https://u:p@x.example/hook"}},
		"message too long":              {Action: hook.ActionNotify, Options: hook.Options{Message: strings.Repeat("x", 3000)}},
		"message agent without text":    {Action: hook.ActionMessageAgent, Options: hook.Options{Target: hook.TargetParent}},
		"message agent of nobody":       {Action: hook.ActionMessageAgent, Options: hook.Options{Message: "x", Target: "everyone"}},
		"message agent without number":  {Action: hook.ActionMessageAgent, Options: hook.Options{Message: "x", Target: hook.TargetAgent}},
	} {
		req.WorkspaceID, req.Event = ws, hook.AgentCompleted
		if _, err := e.s.Hooks.Save(req); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	// A move back needs no model; what a hook does not use is not kept.
	h := e.save(hook.SaveRequest{Event: hook.ProviderLimitReset, Action: hook.ActionSwitchModel, Options: hook.Options{Who: hook.WhoMoveBack, Provider: "g", Model: "m2", Task: "x"}})
	if h.Options != (hook.Options{Who: hook.WhoMoveBack}) {
		t.Fatalf("options = %+v", h.Options)
	}
	n := e.save(hook.SaveRequest{Event: hook.AgentCompleted, Action: hook.ActionNotify, Options: hook.Options{Message: "hi", Task: "kept?", Provider: "f"}, Command: "echo x"})
	if n.Options != (hook.Options{Message: "hi"}) || n.Command != "" {
		t.Fatalf("notify = %+v", n)
	}
	m := e.save(hook.SaveRequest{Event: hook.AgentCompleted, Action: hook.ActionMessageAgent, Options: hook.Options{Message: "hi", Target: hook.TargetParent, TargetAgent: 7, Task: "x"}})
	if m.Options != (hook.Options{Message: "hi", Target: hook.TargetParent}) || !strings.HasPrefix(m.Name, "Message an agent: ") {
		t.Fatalf("message hook = %+v", m)
	}
	if !strings.HasPrefix(n.Name, "Notify me: ") || !strings.HasPrefix(h.Name, "Switch model: ") {
		t.Fatalf("names %q, %q", n.Name, h.Name)
	}
}

// ---- notify ------------------------------------------------------------------------------

func TestNotifyTellsThePageAndLogsTheRun(t *testing.T) {
	var heard notices
	e := setup(t, func(o *backend.Options) { o.HookLive = heard.hear; o.NodeURL = "https://xhaos.example/" })
	h := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionNotify, Options: hook.Options{Message: "Done: $XHAOS_AGENT_TITLE (#$XHAOS_AGENT) $XHAOS_AGENT_URL — $UNKNOWN $XHAOS_EVENT"}})
	plain := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionNotify})
	a := e.agentWith("notify me", auto)
	e.terminate(a)
	texts := heard.texts()
	want := fmt.Sprintf("Done: notify me (#%d) https://xhaos.example/#agents=%d — $UNKNOWN agent.terminated", a.ID, a.ID)
	wantPlain := fmt.Sprintf("An agent is terminated — agent #%d “notify me” https://xhaos.example/#agents=%d", a.ID, a.ID)
	if len(texts) != 2 || texts[0] != want || texts[1] != wantPlain {
		t.Fatalf("notices = %q\nwant %q and %q", texts, want, wantPlain)
	}
	for _, n := range heard.list {
		if n.Kind == hook.NoticeNotify && n.AgentID != a.ID {
			t.Fatalf("notice is about agent %d", n.AgentID)
		}
	}
	for _, x := range []hook.Hook{h, plain} {
		if r := e.lastRun(x); r.Status != hook.RunOK || r.Action != hook.ActionNotify || r.Event != hook.AgentTerminated || r.AgentID != a.ID {
			t.Fatalf("run = %+v", r)
		}
	}
}

func TestNotifyOnAnEventWithNoAgentAndInAProject(t *testing.T) {
	var heard notices
	e := setup(t, func(o *backend.Options) { o.HookLive = heard.hear })
	everywhere := e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionNotify})
	inProject := e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionNotify, ProjectID: e.proj.ID, Options: hook.Options{Message: "limit: $XHAOS_DATA_PROVIDER"}})
	e.emit(hook.ProviderLimitReached, 0, map[string]any{"provider": "f", "providerName": "Fake"})
	if got := heard.texts(); len(got) != 2 || got[0] != "A provider's usage limit is reached (Fake)" || got[1] != "limit: f" {
		t.Fatalf("notices = %q", got)
	}
	for _, h := range []hook.Hook{everywhere, inProject} {
		if r := e.lastRun(h); r.Status != hook.RunOK {
			t.Fatalf("run = %+v", r)
		}
	}
}

func TestNotifyWebhook(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			status = http.StatusBadRequest
		}
		bodies = append(bodies, b)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	e := setup(t, func(o *backend.Options) { o.HookWebhook = web.Client(true); o.NodeURL = "https://xhaos.example" })
	h := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionNotify, Options: hook.Options{Message: "ended #$XHAOS_AGENT", WebhookURL: srv.URL + "/secret-token"}})
	a := e.agentWith("hooked", auto)
	e.terminate(a)
	r := e.lastRun(h)
	if r.Status != hook.RunOK || !strings.Contains(r.Message, "sent (200)") || strings.Contains(r.Message, "secret-token") {
		t.Fatalf("run = %+v", r)
	}
	mu.Lock()
	b := bodies[0]
	mu.Unlock()
	if b["text"] != fmt.Sprintf("ended #%d", a.ID) || b["content"] != b["text"] || b["event"] != "agent.terminated" || b["agentTitle"] != "hooked" ||
		b["link"] != fmt.Sprintf("https://xhaos.example/#agents=%d", a.ID) || b["agent"] != float64(a.ID) {
		t.Fatalf("webhook body = %v", b)
	}
	// The receiver refuses: the run fails, and says so.
	mu.Lock()
	status = http.StatusForbidden
	mu.Unlock()
	e.terminate(e.agentWith("hooked again", auto))
	if r := e.runsOf(h)[0]; r.Status != hook.RunFailed || !strings.Contains(r.Message, "403") || !strings.Contains(r.Message, "Shown on the page") {
		t.Fatalf("run = %+v", r)
	}
}

func TestNotifyWebhookRefusesPrivateAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("a private address was called") }))
	defer srv.Close()
	e := setup(t) // the default client: public addresses only
	h := e.save(hook.SaveRequest{Event: hook.ProviderLimitReset, Action: hook.ActionNotify, Options: hook.Options{WebhookURL: srv.URL + "/secret-token"}})
	e.emit(hook.ProviderLimitReset, 0, map[string]any{"provider": "f"})
	r := e.lastRun(h)
	if r.Status != hook.RunFailed || !strings.Contains(r.Message, "not a public address") || strings.Contains(r.Message, "secret-token") {
		t.Fatalf("run = %+v", r)
	}
}

// ---- start an agent ----------------------------------------------------------------------

func TestStartAnAgentOnAnEvent(t *testing.T) {
	e := setup(t)
	h := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionStartAgent,
		Options: hook.Options{Task: "Review what #$XHAOS_AGENT ($XHAOS_AGENT_TITLE) left.", Provider: "f", Model: "m1"}})
	a := e.agentWith("original work", auto)
	e.terminate(a)
	r := e.lastRun(h)
	if r.Status != hook.RunOK || r.AgentID != a.ID || !strings.HasPrefix(r.Message, "Started agent #") {
		t.Fatalf("run = %+v", r)
	}
	var started agent.Agent
	for id, x := range e.agents() {
		if id != a.ID {
			started = x
		}
	}
	if started.ID == 0 || started.ParentID != 0 || started.ProjectID != e.proj.ID || started.Provider != "f" || started.Model != "m1" || started.Role != "" {
		t.Fatalf("started = %+v", started)
	}
	if started.Policy != e.agents()[a.ID].Policy && started.Policy.Access == "" {
		t.Fatalf("policy = %+v", started.Policy)
	}
	e.wait(started.ID, agent.StatusComplete)
	e.mu.Lock()
	log := strings.Join(e.log, "\n")
	e.mu.Unlock()
	if !strings.Contains(log, fmt.Sprintf("Review what #%d (original work) left.", a.ID)) {
		t.Fatalf("the task was not the first message:\n%s", log)
	}
}

func TestStartAnAgentInAnotherProject(t *testing.T) {
	e := setup(t)
	other, _ := e.s.Projects.Add(project.AddRequest{WorkspaceID: ws, Path: t.TempDir(), Name: "other"})
	h := e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionStartAgent, ProjectID: e.proj.ID,
		Options: hook.Options{Task: "Check the provider limit.", Provider: "f", Model: "m1", ProjectID: other.ID}})
	e.emit(hook.ProviderLimitReached, 0, map[string]any{"provider": "f"})
	if r := e.lastRun(h); r.Status != hook.RunOK {
		t.Fatalf("run = %+v", r)
	}
	found := false
	for _, a := range e.agents() {
		found = found || a.ProjectID == other.ID
	}
	if !found {
		t.Fatalf("no agent in the chosen project: %+v", e.agents())
	}
}

func TestAHookChainStopsThreeDeep(t *testing.T) {
	e := setup(t)
	h := e.save(hook.SaveRequest{Event: hook.AgentCompleted, Action: hook.ActionStartAgent,
		Options: hook.Options{Task: "Follow up on #$XHAOS_AGENT.", Provider: "f", Model: "m1"}})
	first := e.agentWith("the first", auto)
	// Each agent that completes fires the hook again: three starts, then the fourth is refused.
	for end := 0; end < 400 && len(e.runsOf(h)) < hook.MaxDepth+2; end++ {
		e.flush()
		sleepMs(20)
	}
	e.flush()
	var ok, blocked []hook.Run
	for _, r := range e.runsOf(h) {
		switch r.Status {
		case hook.RunOK:
			ok = append(ok, r)
		case hook.RunBlocked:
			blocked = append(blocked, r)
		}
	}
	if len(ok) != hook.MaxDepth || len(blocked) != 1 || len(e.agents()) != hook.MaxDepth+1 {
		t.Fatalf("ok %d, blocked %d, agents %d, runs %+v", len(ok), len(blocked), len(e.agents()), e.runsOf(h))
	}
	// The refusal names the rule and the chain.
	m := blocked[0].Message
	for _, want := range []string{"Not started", "Rule:", "3 deep", "Chain:", fmt.Sprintf("#%d → hook “%s” → #%d", first.ID, h.Name, first.ID+1)} {
		if !strings.Contains(m, want) {
			t.Fatalf("message lacks %q:\n%s", want, m)
		}
	}
	// Depths: the hand-started agent 0, then 1, 2, 3; each says which hook started it.
	for id, a := range e.agents() {
		want := int(id - first.ID)
		if a.HookDepth != want || (want > 0 && (a.StartedByHook != h.ID || a.StartedByHookName != h.Name)) || (want == 0 && a.StartedByHook != 0) {
			t.Fatalf("agent #%d: depth %d, started by %d %q", id, a.HookDepth, a.StartedByHook, a.StartedByHookName)
		}
	}
}

// fill logs n runs of an action for the hook in the last hour, as if it had done them.
func (e *env) fill(h hook.Hook, action string, n int) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		if _, err := e.s.DB().Exec(`INSERT INTO hook_runs (workspace_id, hook_id, hook_name, event, agent_id, project_id, action, status, message, bytes_freed, at, millis)
			VALUES (?, ?, ?, 'x', 0, 0, ?, 'ok', '', 0, ?, 0)`, ws, h.ID, h.Name, action, sqlitedb.Stamp(time.Now())); err != nil {
			e.t.Fatal(err)
		}
	}
}

func TestStartsAreCappedPerHourPerHook(t *testing.T) {
	e := setup(t)
	h := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionStartAgent, Options: hook.Options{Task: "More.", Provider: "f", Model: "m1"}})
	e.fill(h, hook.ActionStartAgent, hook.StartsPerHour)
	e.terminate(e.agentWith("rate", auto))
	r := e.lastRun(h)
	if r.Status != hook.RunBlocked || !strings.Contains(r.Message, "at most 10 agents an hour") || !strings.Contains(r.Message, "Chain:") || len(e.agents()) != 1 {
		t.Fatalf("run = %+v, %d agents", r, len(e.agents()))
	}
	// Another hook is not held back by it, and the owner's own agents never count.
	other := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionStartAgent, Options: hook.Options{Task: "Other.", Provider: "f", Model: "m1"}})
	e.terminate(e.agentWith("rate 2", auto))
	if r := e.lastRun(other); r.Status != hook.RunOK {
		t.Fatalf("run = %+v", r)
	}
}

// ---- message an agent ---------------------------------------------------------------------

func TestMessageAnAgentFromTheHook(t *testing.T) {
	e := setup(t)
	b := e.agentWith("the one to tell", auto)
	h := e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionMessageAgent,
		Options: hook.Options{Message: "$XHAOS_EVENT: $XHAOS_DATA_PROVIDER ran out.", Target: hook.TargetAgent, TargetAgent: b.ID}})
	e.emit(hook.ProviderLimitReached, 0, map[string]any{"provider": "f"})
	r := e.lastRun(h)
	if r.Status != hook.RunOK || !strings.Contains(r.Message, fmt.Sprintf("agent #%d", b.ID)) {
		t.Fatalf("run = %+v", r)
	}
	var body string
	for end := 0; end < 100 && body == ""; end++ {
		e.mu.Lock()
		for _, l := range e.log {
			if strings.HasPrefix(l, "agent.message ") && strings.Contains(l, `"hookName":"`+h.Name+`"`) {
				body = l
			}
		}
		e.mu.Unlock()
		sleepMs(10)
	}
	for _, want := range []string{`provider.limit_reached: f ran out.`, `"from":"owner"`, fmt.Sprintf(`"hookId":%d`, h.ID), `"hookDepth":1`} {
		if !strings.Contains(body, want) {
			t.Fatalf("the message lacks %s:\n%s", want, body)
		}
	}
	e.wait(b.ID, agent.StatusComplete) // it was woken and answered
	e.flush()
	if got := e.agents()[b.ID]; got.HookDepth != 1 || got.StartedByHook != 0 {
		t.Fatalf("agent = %+v", got)
	}
}

func TestMessageTheParent(t *testing.T) {
	e := setup(t)
	parent := e.agentWith("the parent", auto)
	child, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "child", WorkspaceID: ws, ParentID: parent.ID, Title: "child", Provider: "f", Model: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	h := e.save(hook.SaveRequest{Event: hook.AgentCompleted, Action: hook.ActionMessageAgent,
		Options: hook.Options{Message: "Your helper #$XHAOS_AGENT is done.", Target: hook.TargetParent}})
	e.emit(hook.AgentCompleted, child.ID, nil)
	var sent hook.Run
	for _, r := range e.runsOf(h) {
		if r.AgentID == child.ID {
			sent = r
		}
	}
	if sent.Status != hook.RunOK || !strings.Contains(sent.Message, fmt.Sprintf("agent #%d", parent.ID)) {
		t.Fatalf("runs = %+v", e.runsOf(h))
	}
	// An agent without a parent has nobody to tell, and an event without an agent neither.
	e.emit(hook.AgentCompleted, parent.ID, nil)
	var none hook.Run
	for _, r := range e.runsOf(h) {
		if r.AgentID == parent.ID && r.Status == hook.RunSkipped {
			none = r
		}
	}
	if !strings.Contains(none.Message, "no parent") {
		t.Fatalf("runs = %+v", e.runsOf(h))
	}
}

func TestAMessageLoopStopsThreeDeep(t *testing.T) {
	e := setup(t)
	h := e.save(hook.SaveRequest{Event: hook.AgentCompleted, Action: hook.ActionMessageAgent, Options: hook.Options{Message: "Anything more?"}})
	a := e.agentWith("talkative", auto)
	// Each answer completes the agent again, which fires the hook again.
	for end := 0; end < 400 && len(e.runsOf(h)) < hook.MaxDepth+1; end++ {
		e.flush()
		sleepMs(20)
	}
	e.wait(a.ID, agent.StatusComplete)
	e.flush()
	sleepMs(200)
	e.flush()
	var ok, blocked []hook.Run
	for _, r := range e.runsOf(h) {
		switch r.Status {
		case hook.RunOK:
			ok = append(ok, r)
		case hook.RunBlocked:
			blocked = append(blocked, r)
		}
	}
	if len(ok) != hook.MaxDepth || len(blocked) != 1 {
		t.Fatalf("ok %d, blocked %d: %+v", len(ok), len(blocked), e.runsOf(h))
	}
	for _, want := range []string{"Not sent", "Rule:", "3 deep", "Chain:", fmt.Sprintf("#%d → hook “%s” → #%d", a.ID, h.Name, a.ID)} {
		if !strings.Contains(blocked[0].Message, want) {
			t.Fatalf("message lacks %q:\n%s", want, blocked[0].Message)
		}
	}
	// The owner speaking to it starts the count again.
	if got := e.agents()[a.ID]; got.HookDepth != hook.MaxDepth {
		t.Fatalf("depth = %d", got.HookDepth)
	}
	if _, err := e.s.Agents.Message(agent.MessageRequest{IdempotencyKey: "owner", WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: "Carry on."}); err != nil {
		t.Fatal(err)
	}
	if got := e.agents()[a.ID]; got.HookDepth != 0 || got.HookChain != "" {
		t.Fatalf("agent = %+v", got)
	}
}

func TestMessagesAreCappedPerHourPerHook(t *testing.T) {
	e := setup(t)
	b := e.agentWith("target", auto)
	// An event the target's own turns never emit. provider.usage would not do: the message makes
	// the target take a turn, that turn emits a real provider.usage, and the hook fires again,
	// at a moment that depends on the machine (a blocked run #31 turned up before lastRun read).
	h := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionMessageAgent,
		Options: hook.Options{Message: "ping", Target: hook.TargetAgent, TargetAgent: b.ID}})
	e.fill(h, hook.ActionMessageAgent, hook.MessagesPerHour-1)
	e.emit(hook.AgentTerminated, 0, map[string]any{})
	if r := e.lastRun(h); r.Status != hook.RunOK {
		t.Fatalf("the last allowed message: %+v", r)
	}
	e.wait(b.ID, agent.StatusComplete)
	e.emit(hook.AgentTerminated, 0, map[string]any{})
	r := e.lastRun(h)
	if r.Status != hook.RunBlocked || !strings.Contains(r.Message, "at most 30 messages an hour") || !strings.Contains(r.Message, fmt.Sprintf("→ #%d", b.ID)) {
		t.Fatalf("run = %+v", r)
	}
	// The 29 filled in, the last allowed one and the blocked one: no run came from anywhere else.
	// (Counted in the table: the Runs log lists a page of ten.)
	var n int
	if err := e.s.DB().QueryRow(`SELECT COUNT(*) FROM hook_runs WHERE hook_id = ?`, h.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != hook.MessagesPerHour+1 {
		t.Fatalf("%d runs of the hook, want %d", n, hook.MessagesPerHour+1)
	}
}

func TestAHookNeverMessagesTheAgentItJustStarted(t *testing.T) {
	e := setup(t)
	e.agentWith("one", auto)
	victim := e.agentWith("two", auto)
	next := victim.ID + 1 // the agent the start hook is about to make
	start := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionStartAgent, Options: hook.Options{Task: "Fresh.", Provider: "f", Model: "m1"}})
	tell := e.save(hook.SaveRequest{Event: hook.AgentTerminated, Action: hook.ActionMessageAgent,
		Options: hook.Options{Message: "Welcome.", Target: hook.TargetAgent, TargetAgent: next}})
	e.terminate(victim)
	if r := e.lastRun(start); r.Status != hook.RunOK {
		t.Fatalf("start = %+v", r)
	}
	r := e.lastRun(tell)
	if r.Status != hook.RunBlocked || !strings.Contains(r.Message, "never messages an agent a hook just started from the same event") {
		t.Fatalf("message = %+v", r)
	}
	// From another event it may.
	e.terminate(e.agentWith("three", auto))
	if r := e.lastRun(tell); r.Status != hook.RunOK && r.Status != hook.RunBlocked {
		t.Fatalf("message = %+v", r)
	}
}

// ---- switch the model ----------------------------------------------------------------------

func TestSwitchTheEventsAgentAndBack(t *testing.T) {
	e := setup(t)
	withG(t, e)
	toG := e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "g", Model: "m2", Who: hook.WhoEventAgent}})
	back := e.save(hook.SaveRequest{Event: hook.ProviderLimitReset, Action: hook.ActionSwitchModel, Options: hook.Options{Who: hook.WhoMoveBack}})
	a := e.agentWith("limited", auto)
	b := e.agentWith("bystander", auto)
	e.emit(hook.ProviderLimitReached, a.ID, map[string]any{"provider": "f"})
	if r := e.lastRun(toG); r.Status != hook.RunOK || !strings.Contains(r.Message, fmt.Sprintf("#%d", a.ID)) || r.AgentID != a.ID {
		t.Fatalf("run = %+v", r)
	}
	if e.modelOf(a.ID) != "g m2" || e.modelOf(b.ID) != "f m1" {
		t.Fatalf("a on %s, b on %s", e.modelOf(a.ID), e.modelOf(b.ID))
	}
	// The history says who did it.
	e.mu.Lock()
	log := strings.Join(e.log, "\n")
	e.mu.Unlock()
	if !strings.Contains(log, `by the hook \"`+toG.Name+`\".`) || !strings.Contains(log, `"byHook":"`+toG.Name+`"`) {
		t.Fatalf("the model event does not name the hook:\n%s", log)
	}
	// Its limit resets: it goes home.
	e.emit(hook.ProviderLimitReset, 0, map[string]any{"provider": "f", "window": "5h"})
	if r := e.lastRun(back); r.Status != hook.RunOK || !strings.Contains(r.Message, fmt.Sprintf("#%d", a.ID)) {
		t.Fatalf("run = %+v", r)
	}
	if e.modelOf(a.ID) != "f m1" {
		t.Fatalf("a is on %s", e.modelOf(a.ID))
	}
	// Nothing is left to move back.
	e.emit(hook.ProviderLimitReset, 0, map[string]any{"provider": "f"})
	if r := e.lastRun(back); r.Status != hook.RunSkipped {
		t.Fatalf("run = %+v", r)
	}
}

func TestSwitchEveryAgentOfTheProvider(t *testing.T) {
	e := setup(t)
	withG(t, e)
	toG := e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "g", Model: "m2", Who: hook.WhoProviderAgents}})
	back := e.save(hook.SaveRequest{Event: hook.ProviderLimitReset, Action: hook.ActionSwitchModel, Options: hook.Options{Who: hook.WhoMoveBack}})
	a, b, gone, already := e.agentWith("one", auto), e.agentWith("two", auto), e.agentWith("three", auto), e.agentWith("four", auto)
	e.terminate(gone)
	if _, err := e.s.Agents.SetModel(agent.ModelRequest{IdempotencyKey: "pre", WorkspaceID: ws, AgentID: already.ID, Provider: "g", Model: "m2"}); err != nil {
		t.Fatal(err)
	}
	e.emit(hook.ProviderLimitReached, a.ID, map[string]any{"provider": "f"})
	if e.modelOf(a.ID) != "g m2" || e.modelOf(b.ID) != "g m2" || e.modelOf(gone.ID) != "f m1" || e.modelOf(already.ID) != "g m2" {
		t.Fatalf("models: %s %s %s %s", e.modelOf(a.ID), e.modelOf(b.ID), e.modelOf(gone.ID), e.modelOf(already.ID))
	}
	if r := e.lastRun(toG); r.Status != hook.RunOK || strings.Contains(r.Message, fmt.Sprintf("#%d,", already.ID)) {
		t.Fatalf("run = %+v", r)
	}
	// The owner moves b on by hand before the reset: it stays where they put it.
	if _, err := e.s.Agents.SetModel(agent.ModelRequest{IdempotencyKey: "by hand", WorkspaceID: ws, AgentID: b.ID, Provider: "f", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	e.emit(hook.ProviderLimitReset, 0, map[string]any{"provider": "f"})
	if e.modelOf(a.ID) != "f m1" || e.modelOf(already.ID) != "g m2" {
		t.Fatalf("models: %s %s", e.modelOf(a.ID), e.modelOf(already.ID))
	}
	if r := e.lastRun(back); r.Status != hook.RunOK || !strings.Contains(r.Message, "was moved since") {
		t.Fatalf("run = %+v", r)
	}
}

func TestSwitchTwiceGoesBackToTheFirstHome(t *testing.T) {
	e := setup(t)
	withG(t, e)
	if _, err := e.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "h", Kind: "fake", APIKey: "k", Models: []string{"m3"}}); err != nil {
		t.Fatal(err)
	}
	e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "g", Model: "m2", Who: hook.WhoProviderAgents}})
	e.save(hook.SaveRequest{Event: hook.ProviderLimitWarning, Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "h", Model: "m3", Who: hook.WhoProviderAgents}})
	e.save(hook.SaveRequest{Event: hook.ProviderLimitReset, Action: hook.ActionSwitchModel, Options: hook.Options{Who: hook.WhoMoveBack}})
	a := e.agentWith("travels", auto)
	e.emit(hook.ProviderLimitReached, a.ID, map[string]any{"provider": "f"}) // f -> g
	e.emit(hook.ProviderLimitWarning, a.ID, map[string]any{"provider": "g"}) // g -> h
	if e.modelOf(a.ID) != "h m3" {
		t.Fatalf("a is on %s", e.modelOf(a.ID))
	}
	e.emit(hook.ProviderLimitReset, 0, map[string]any{"provider": "f"})
	if e.modelOf(a.ID) != "f m1" {
		t.Fatalf("a is on %s", e.modelOf(a.ID))
	}
}

func TestSwitchRefusals(t *testing.T) {
	e := setup(t)
	withG(t, e)
	a := e.agentWith("stays", auto)
	// Onto the provider the event is about.
	same := e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "f", Model: "m1", Who: hook.WhoEventAgent}})
	e.emit(hook.ProviderLimitReached, a.ID, map[string]any{"provider": "f"})
	if r := e.lastRun(same); r.Status != hook.RunSkipped || e.modelOf(a.ID) != "f m1" {
		t.Fatalf("run = %+v", r)
	}
	// An event with no agent, for a hook that moves the event's agent.
	noAgent := e.save(hook.SaveRequest{Event: hook.ProviderLimitReset, Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "g", Model: "m2", Who: hook.WhoEventAgent}})
	e.emit(hook.ProviderLimitReset, 0, map[string]any{"provider": "f"})
	if r := e.lastRun(noAgent); r.Status != hook.RunSkipped || !strings.Contains(r.Message, "no agent") {
		t.Fatalf("run = %+v", r)
	}
	// A hook for another project does not see this agent's events, and an
	// event of no project (a reset) leaves the agents of other projects alone.
	other, _ := e.s.Projects.Add(project.AddRequest{WorkspaceID: ws, Path: t.TempDir(), Name: "other"})
	scoped := e.save(hook.SaveRequest{Event: hook.ProviderLimitReached, Action: hook.ActionSwitchModel, ProjectID: other.ID, Options: hook.Options{Provider: "g", Model: "m2", Who: hook.WhoProviderAgents}})
	e.emit(hook.ProviderLimitReached, a.ID, map[string]any{"provider": "f"})
	if len(e.runsOf(scoped)) != 0 || e.modelOf(a.ID) != "f m1" {
		t.Fatalf("runs = %+v, a on %s", e.runsOf(scoped), e.modelOf(a.ID))
	}
	scopedReset := e.save(hook.SaveRequest{Event: hook.ProviderLimitReset, Action: hook.ActionSwitchModel, ProjectID: other.ID, Options: hook.Options{Provider: "g", Model: "m2", Who: hook.WhoProviderAgents}})
	e.emit(hook.ProviderLimitReset, 0, map[string]any{"provider": "f"})
	if r := e.lastRun(scopedReset); r.Status != hook.RunSkipped || e.modelOf(a.ID) != "f m1" {
		t.Fatalf("run = %+v, a on %s", r, e.modelOf(a.ID))
	}
	// A hook for the agent's own project moves it.
	mine := e.save(hook.SaveRequest{Event: hook.ProviderLimitWarning, Action: hook.ActionSwitchModel, ProjectID: e.proj.ID, Options: hook.Options{Provider: "g", Model: "m2", Who: hook.WhoEventAgent}})
	e.emit(hook.ProviderLimitWarning, a.ID, map[string]any{"provider": "f"})
	if r := e.lastRun(mine); r.Status != hook.RunOK || e.modelOf(a.ID) != "g m2" {
		t.Fatalf("run = %+v, a on %s", r, e.modelOf(a.ID))
	}
}

// Any event can switch the agent it is about, not only the provider's.
func TestSwitchOnAnAgentEvent(t *testing.T) {
	e := setup(t)
	withG(t, e)
	h := e.save(hook.SaveRequest{Event: hook.AgentCompleted, Action: hook.ActionSwitchModel, Options: hook.Options{Provider: "g", Model: "m2"}})
	a := e.agentWith("cheaper next", auto)
	e.flush()
	if r := e.lastRun(h); r.Status != hook.RunOK || e.modelOf(a.ID) != "g m2" {
		t.Fatalf("run = %+v, a on %s", r, e.modelOf(a.ID))
	}
}

func sleepMs(n int) { time.Sleep(time.Duration(n) * time.Millisecond) }
