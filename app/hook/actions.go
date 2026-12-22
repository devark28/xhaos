package hook

// The actions that are not a command and not a cleaner: tell the owner, start
// an agent, move agents to another model. Like every action they work with
// every event and every project scope; what they need of the event they read
// from it, and what it lacks they say in the run's message.
//
// Their text fields are templates: $XHAOS_AGENT, $XHAOS_EVENT… (the names a
// command hook gets, see Env, plus $XHAOS_AGENT_URL) are replaced by the
// event's values in one pass. A value is never read again as a template, and
// a name that is not known stays as typed.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// Who a switch_model hook moves.
const (
	WhoEventAgent     = "event_agent"     // the agent the event is about
	WhoProviderAgents = "provider_agents" // every agent of the event's provider
	WhoMoveBack       = "move_back"       // the agents this kind of hook moved off the event's provider, back to where they were
)

// Options are the settings of the notify, start_agent and switch_model actions.
type Options struct {
	// Message (notify): the text, a template. Empty: the event and the agent.
	Message string `json:"message,omitempty"`
	// WebhookURL (notify): also POST the message as JSON here.
	WebhookURL string `json:"webhookUrl,omitempty"`
	// Task (start_agent): what the new agent is asked, a template.
	Task string `json:"task,omitempty"`
	// ProjectID (start_agent): where it works; 0: the event's project.
	ProjectID int64 `json:"projectId,omitempty"`
	// Provider and Model: the new agent's (start_agent), or where agents go (switch_model).
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Who (switch_model): one of the Who constants.
	Who string `json:"who,omitempty"`
	// Target (message_agent): one of the Target constants; TargetAgent is the
	// agent number for TargetAgent. The text is Message, a template.
	Target      string `json:"target,omitempty"`
	TargetAgent int64  `json:"targetAgent,omitempty"`
}

// Who a message_agent hook writes to.
const (
	TargetEventAgent = "event_agent" // the agent the event is about
	TargetParent     = "parent"      // its parent
	TargetAgent      = "agent"       // the agent with the number in Options.TargetAgent
)

const (
	maxMessage = 2000
	maxTask    = 8000
	maxURL     = 2000
)

// Actions is what the engine needs of the agents to start and move them.
type Actions interface {
	Create(agent.CreateRequest) (agent.Agent, error)
	SetModel(agent.ModelRequest) (agent.Agent, error)
	Message(agent.MessageRequest) ([]eventlog.Event, error)
	Roster(workspaceID string) (agent.Snapshot, error)
}

// Models says which models are set up and whether a provider can be used now.
type Models interface {
	// Has: the provider has this model in Settings → Providers.
	Has(ws, provider, model string) bool
	// Blocked: why the provider's model cannot be used right now ("" when it can).
	Blocked(ws, provider, model string) string
}

// ---- checking what the owner typed ------------------------------------------------

func (s *Service) validateOptions(ws, action string, o Options) (Options, error) {
	trim := strings.TrimSpace
	o.Message, o.WebhookURL, o.Task = trim(o.Message), trim(o.WebhookURL), trim(o.Task)
	o.Provider, o.Model, o.Who, o.Target = trim(o.Provider), trim(o.Model), trim(o.Who), trim(o.Target)
	model := func() error {
		if o.Provider == "" || o.Model == "" {
			return fmt.Errorf("%w: choose a provider and a model", apperr.Invalid)
		}
		if s.engine != nil && s.engine.Models != nil && !s.engine.Models.Has(ws, o.Provider, o.Model) {
			return fmt.Errorf("%w: %s %s is not set up in Settings → Providers", apperr.Invalid, o.Provider, o.Model)
		}
		return nil
	}
	switch action {
	case ActionNotify:
		if len([]rune(o.Message)) > maxMessage {
			return o, fmt.Errorf("%w: the message is too long (at most %d characters)", apperr.Invalid, maxMessage)
		}
		if o.WebhookURL != "" {
			if err := checkWebhook(o.WebhookURL); err != nil {
				return o, err
			}
		}
		return Options{Message: o.Message, WebhookURL: o.WebhookURL}, nil
	case ActionMessageAgent:
		if o.Message == "" {
			return o, fmt.Errorf("%w: write the message the agent gets", apperr.Invalid)
		}
		if len([]rune(o.Message)) > maxMessage {
			return o, fmt.Errorf("%w: the message is too long (at most %d characters)", apperr.Invalid, maxMessage)
		}
		switch o.Target {
		case "":
			o.Target = TargetEventAgent
		case TargetEventAgent, TargetParent:
		case TargetAgent:
			if o.TargetAgent <= 0 {
				return o, fmt.Errorf("%w: give the number of the agent to message", apperr.Invalid)
			}
		default:
			return o, fmt.Errorf("%w: unknown choice of agent %q", apperr.Invalid, o.Target)
		}
		if o.Target != TargetAgent {
			o.TargetAgent = 0
		}
		return Options{Message: o.Message, Target: o.Target, TargetAgent: o.TargetAgent}, nil
	case ActionStartAgent:
		if o.Task == "" {
			return o, fmt.Errorf("%w: write the task the new agent is given", apperr.Invalid)
		}
		if len([]rune(o.Task)) > maxTask {
			return o, fmt.Errorf("%w: the task is too long (at most %d characters)", apperr.Invalid, maxTask)
		}
		if err := model(); err != nil {
			return o, err
		}
		if o.ProjectID != 0 {
			if _, err := project.Get(s.db, ws, o.ProjectID); err != nil {
				return o, err
			}
		}
		return Options{Task: o.Task, ProjectID: o.ProjectID, Provider: o.Provider, Model: o.Model}, nil
	case ActionSwitchModel:
		switch o.Who {
		case "":
			o.Who = WhoEventAgent
		case WhoEventAgent, WhoProviderAgents, WhoMoveBack:
		default:
			return o, fmt.Errorf("%w: unknown choice of agents %q", apperr.Invalid, o.Who)
		}
		if o.Who == WhoMoveBack {
			return Options{Who: o.Who}, nil
		}
		if err := model(); err != nil {
			return o, err
		}
		return Options{Provider: o.Provider, Model: o.Model, Who: o.Who}, nil
	}
	return Options{}, nil
}

// checkWebhook accepts an http(s) address with a host and no password. Where
// it points is checked again, on the socket, each time it is called.
func checkWebhook(raw string) error {
	if len(raw) > maxURL {
		return fmt.Errorf("%w: the webhook address is too long", apperr.Invalid)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%w: the webhook must be an http or https address", apperr.Invalid)
	}
	if u.User != nil {
		return fmt.Errorf("%w: leave the user name and password out of the webhook address", apperr.Invalid)
	}
	return nil
}

// ---- templates ---------------------------------------------------------------------

var placeholder = regexp.MustCompile(`\$\{([A-Z][A-Z0-9_]*)\}|\$([A-Z][A-Z0-9_]*)`)

// Expand replaces $NAME and ${NAME} by the value in vars, once. Unknown names stay.
func Expand(text string, vars map[string]string) string {
	return placeholder.ReplaceAllStringFunc(text, func(m string) string {
		name := strings.Trim(m, "${}")
		if v, ok := vars[name]; ok {
			return v
		}
		return m
	})
}

// valueLimit bounds one value put into a message or a task.
const valueLimit = 4000

// templateVars are the names a template may use: the ones of Env, a link to the agent, and the kind's words.
func (e *Engine) templateVars(h Hook, ev Event) map[string]string {
	vars := map[string]string{}
	for _, kv := range Env(h, ev) {
		k, v, _ := strings.Cut(kv, "=")
		if k == "XHAOS_EVENT_JSON" {
			continue
		}
		if len(v) > valueLimit {
			v = v[:valueLimit]
		}
		vars[k] = v
	}
	vars["XHAOS_AGENT_URL"] = e.agentLink(ev.AgentID)
	vars["XHAOS_EVENT_LABEL"] = eventLabel(ev.Kind)
	return vars
}

// agentLink is the address of an agent's card on the page, or "" when the
// server does not know its own address or the event has no agent.
func (e *Engine) agentLink(id int64) string {
	if id == 0 || e.BaseURL == "" {
		return ""
	}
	return strings.TrimRight(e.BaseURL, "/") + "/#agents=" + strconv.FormatInt(id, 10)
}

func eventLabel(kind string) string {
	if k, ok := kindInfo(kind); ok {
		return k.Label
	}
	return kind
}

// describe is the notification's text when the hook has no message of its own.
func (e *Engine) describe(ev Event) string {
	text := eventLabel(ev.Kind)
	if name, _ := ev.Data["providerName"].(string); name != "" {
		text += " (" + name + ")"
	} else if p, _ := ev.Data["provider"].(string); p != "" {
		text += " (" + p + ")"
	}
	if ev.AgentID != 0 {
		text += fmt.Sprintf(" — agent #%d", ev.AgentID)
		if ev.AgentTitle != "" {
			text += " “" + ev.AgentTitle + "”"
		}
		if link := e.agentLink(ev.AgentID); link != "" {
			text += " " + link
		}
	}
	return text
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// current re-reads the hook: what runs is what is saved now.
func (e *Engine) current(h Hook) (Hook, string) {
	cur, err := getHook(e.db, h.WorkspaceID, h.ID)
	if err != nil || !cur.Enabled || cur.Action != h.Action {
		return cur, "The hook was changed, turned off or deleted before it ran."
	}
	return cur, ""
}

// ---- notify ------------------------------------------------------------------------

// notify tells the owner: a line on the page (and, when the page is hidden and
// the owner allowed it, the browser's own notification), and the webhook.
func (e *Engine) notify(ctx context.Context, h Hook, ev Event) (status, msg string) {
	h, why := e.current(h)
	if why != "" {
		return RunSkipped, why
	}
	text := e.describe(ev)
	if h.Options.Message != "" {
		text = strings.TrimSpace(Expand(h.Options.Message, e.templateVars(h, ev)))
	}
	text = clipRunes(text, maxMessage)
	if text == "" {
		return RunSkipped, "The message came out empty."
	}
	if e.Live != nil {
		e.Live(Notice{WorkspaceID: h.WorkspaceID, Kind: NoticeNotify, Text: clipRunes(text, 300), AgentID: ev.AgentID})
	}
	msg = "Shown on the page: " + text
	if h.Options.WebhookURL != "" {
		host := hostOf(h.Options.WebhookURL)
		code, err := e.postWebhook(ctx, h, ev, text)
		if err != nil {
			return RunFailed, msg + "\nWebhook " + host + ": " + err.Error()
		}
		msg += fmt.Sprintf("\nWebhook %s: sent (%d).", host, code)
	}
	return RunOK, msg
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return "?"
}

// webhookBody is what the webhook receives. text and content are the same
// line, so that chat services that read either one show it.
type webhookBody struct {
	Text       string    `json:"text"`
	Content    string    `json:"content"`
	Event      string    `json:"event"`
	EventLabel string    `json:"eventLabel"`
	At         time.Time `json:"at"`
	Workspace  string    `json:"workspace"`
	Agent      int64     `json:"agent,omitempty"`
	AgentTitle string    `json:"agentTitle,omitempty"`
	Project    int64     `json:"project,omitempty"`
	Link       string    `json:"link,omitempty"`
}

func (e *Engine) postWebhook(ctx context.Context, h Hook, ev Event, text string) (int, error) {
	if e.Webhook == nil {
		return 0, fmt.Errorf("webhooks are not available here")
	}
	body, _ := json.Marshal(webhookBody{Text: text, Content: text, Event: ev.Kind, EventLabel: eventLabel(ev.Kind), At: ev.At, Workspace: ev.WorkspaceID,
		Agent: ev.AgentID, AgentTitle: ev.AgentTitle, Project: ev.ProjectID, Link: e.agentLink(ev.AgentID)})
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.Options.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("not a usable address")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Xhaos hook")
	resp, err := e.Webhook.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the address itself may hold a token: leave it out
		}
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, fmt.Errorf("answered %s", resp.Status)
	}
	return resp.StatusCode, nil
}

// ---- start an agent ----------------------------------------------------------------

// startAgent creates a top-level agent with the task, as one started by hand:
// the workspace's default policy, the chosen model.
func (e *Engine) startAgent(h Hook, ev Event) (status, msg string) {
	h, why := e.current(h)
	if why != "" {
		return RunSkipped, why
	}
	if e.Actions == nil {
		return RunFailed, "Starting agents is not available here."
	}
	o := h.Options
	origin, refused := e.guard(h, ev, ActionStartAgent)
	if refused != "" {
		return RunBlocked, "Not started. " + refused + " → (new agent)"
	}
	if e.Models != nil && !e.Models.Has(h.WorkspaceID, o.Provider, o.Model) {
		return RunFailed, fmt.Sprintf("%s %s is not set up in Settings → Providers.", o.Provider, o.Model)
	}
	projectID := o.ProjectID
	if projectID == 0 {
		projectID = ev.ProjectID
	}
	if projectID == 0 {
		projectID = h.ProjectID
	}
	prompt := clipRunes(strings.TrimSpace(Expand(o.Task, e.templateVars(h, ev))), maxTask)
	a, err := e.Actions.Create(agent.CreateRequest{IdempotencyKey: fmt.Sprintf("hook-%d-%s", h.ID, ev.ID), WorkspaceID: h.WorkspaceID,
		ProjectID: projectID, Prompt: prompt, Provider: o.Provider, Model: o.Model, Hook: &origin})
	if err != nil {
		return RunFailed, err.Error()
	}
	e.noteStarted(ev, a.ID)
	return RunOK, fmt.Sprintf("Started agent #%d “%s” on %s %s.", a.ID, a.Title, o.Provider, o.Model)
}

// ---- message an agent --------------------------------------------------------------

// messageAgent sends an agent an owner message, shown as coming from the hook,
// which wakes the agent. The guard (guard.go) decides first.
func (e *Engine) messageAgent(h Hook, ev Event) (status, msg string) {
	h, why := e.current(h)
	if why != "" {
		return RunSkipped, why
	}
	if e.Actions == nil || e.agents == nil {
		return RunFailed, "Messaging agents is not available here."
	}
	o := h.Options
	var id int64
	switch o.Target {
	case TargetAgent:
		id = o.TargetAgent
	case TargetParent:
		if ev.AgentID == 0 {
			return RunSkipped, "The event has no agent, so it has no parent."
		}
		a, err := e.agents.Get(h.WorkspaceID, ev.AgentID)
		if err != nil {
			return RunFailed, err.Error()
		}
		if a.ParentID == 0 {
			return RunSkipped, fmt.Sprintf("Agent #%d has no parent.", a.ID)
		}
		id = a.ParentID
	default:
		if ev.AgentID == 0 {
			return RunSkipped, "The event has no agent."
		}
		id = ev.AgentID
	}
	a, err := e.agents.Get(h.WorkspaceID, id)
	if err != nil {
		return RunFailed, err.Error()
	}
	if a.Status == agent.StatusTerminated {
		return RunSkipped, fmt.Sprintf("Agent #%d is terminated.", id)
	}
	if !inScope(h, a) && h.ProjectID != 0 && o.Target != TargetAgent {
		return RunSkipped, fmt.Sprintf("Agent #%d is not in this hook's project.", id)
	}
	body := clipRunes(strings.TrimSpace(Expand(o.Message, e.templateVars(h, ev))), maxMessage)
	if body == "" {
		return RunSkipped, "The message came out empty."
	}
	if e.wasStarted(ev, id) {
		return RunBlocked, fmt.Sprintf("Not sent. Rule: a hook never messages an agent a hook just started from the same event. Chain: agent #%d, started by a hook from this event.", id)
	}
	origin, refused := e.guard(h, ev, ActionMessageAgent)
	if refused != "" {
		return RunBlocked, fmt.Sprintf("Not sent. %s → #%d", refused, id)
	}
	if _, err := e.Actions.Message(agent.MessageRequest{IdempotencyKey: fmt.Sprintf("hook-%d-%s-%d", h.ID, ev.ID, id), WorkspaceID: h.WorkspaceID,
		AgentIDs: []int64{id}, Body: body, Hook: &origin}); err != nil {
		return RunFailed, err.Error()
	}
	return RunOK, fmt.Sprintf("Sent to agent #%d “%s”: %s", id, a.Title, clipRunes(body, 200))
}

// ---- switch the model ------------------------------------------------------------------

// switchModel moves agents to the hook's provider and model, remembering where
// each came from so that a hook of the move-back kind can return them.
func (e *Engine) switchModel(h Hook, ev Event) (status, msg string) {
	h, why := e.current(h)
	if why != "" {
		return RunSkipped, why
	}
	if e.Actions == nil {
		return RunFailed, "Switching models is not available here."
	}
	o := h.Options
	from := e.eventProvider(ev)
	if o.Who == WhoMoveBack {
		return e.moveBack(h, ev, from)
	}
	if o.Provider == from && from != "" {
		return RunSkipped, fmt.Sprintf("%s is the provider the event is about: agents are not moved onto it.", from)
	}
	if e.Models != nil {
		if !e.Models.Has(h.WorkspaceID, o.Provider, o.Model) {
			return RunFailed, fmt.Sprintf("%s %s is not set up in Settings → Providers.", o.Provider, o.Model)
		}
		if why := e.Models.Blocked(h.WorkspaceID, o.Provider, o.Model); why != "" {
			return RunSkipped, fmt.Sprintf("%s cannot be used now: %s", o.Provider, why)
		}
	}
	var targets []agent.Agent
	switch o.Who {
	case WhoProviderAgents:
		if from == "" {
			return RunSkipped, "The event names no provider."
		}
		snap, err := e.Actions.Roster(h.WorkspaceID)
		if err != nil {
			return RunFailed, err.Error()
		}
		for _, a := range snap.Agents {
			if a.Provider == from && a.Status != agent.StatusTerminated && inScope(h, a) {
				targets = append(targets, a)
			}
		}
		if len(targets) == 0 {
			return RunSkipped, "No agent runs on " + from + "."
		}
	default:
		if ev.AgentID == 0 {
			return RunSkipped, "The event has no agent."
		}
		a, err := e.agents.Get(h.WorkspaceID, ev.AgentID)
		if err != nil {
			return RunFailed, err.Error()
		}
		if !inScope(h, a) {
			return RunSkipped, fmt.Sprintf("Agent #%d is not in this hook's project.", a.ID)
		}
		targets = []agent.Agent{a}
	}
	var moved, left, failed []string
	for _, a := range targets {
		if a.Status == agent.StatusTerminated {
			left = append(left, fmt.Sprintf("#%d is terminated", a.ID))
			continue
		}
		if a.Provider == o.Provider && a.Model == o.Model {
			left = append(left, fmt.Sprintf("#%d is on it already", a.ID))
			continue
		}
		if _, err := e.Actions.SetModel(agent.ModelRequest{IdempotencyKey: fmt.Sprintf("hook-%d-%s-%d", h.ID, ev.ID, a.ID), WorkspaceID: h.WorkspaceID,
			AgentID: a.ID, Provider: o.Provider, Model: o.Model, ByHook: h.Name}); err != nil {
			failed = append(failed, fmt.Sprintf("#%d: %v", a.ID, err))
			continue
		}
		e.rememberMove(h, a, o.Provider, o.Model)
		moved = append(moved, fmt.Sprintf("#%d", a.ID))
	}
	return switchResult(moved, left, failed, "Moved to "+o.Provider+" "+o.Model+": ")
}

// switchResult is the run's status and message: moved, left alone on purpose, failed.
func switchResult(moved, left, failed []string, head string) (string, string) {
	var lines []string
	if len(moved) > 0 {
		lines = append(lines, head+strings.Join(moved, ", ")+".")
	}
	if len(left) > 0 {
		lines = append(lines, "Left alone: "+strings.Join(left, "; ")+".")
	}
	if len(failed) > 0 {
		lines = append(lines, "Failed: "+strings.Join(failed, "; ")+".")
	}
	switch {
	case len(moved) > 0:
		return RunOK, strings.Join(lines, "\n")
	case len(failed) > 0:
		return RunFailed, strings.Join(lines, "\n")
	case len(left) > 0:
		return RunSkipped, strings.Join(lines, "\n")
	}
	return RunSkipped, "Nothing to move."
}

// eventProvider is the provider an event is about: the one it names, else the
// one its agent runs on.
func (e *Engine) eventProvider(ev Event) string {
	if p, _ := ev.Data["provider"].(string); p != "" {
		return p
	}
	if ev.AgentID != 0 && e.agents != nil {
		if a, err := e.agents.Get(ev.WorkspaceID, ev.AgentID); err == nil {
			return a.Provider
		}
	}
	return ""
}

// inScope: the hook is for every project, or for the agent's.
func inScope(h Hook, a agent.Agent) bool { return h.ProjectID == 0 || a.ProjectID == h.ProjectID }

// rememberMove records where the agent came from. An agent moved again while
// it still sits where an earlier hook put it keeps its first home.
func (e *Engine) rememberMove(h Hook, before agent.Agent, toProvider, toModel string) {
	fromProvider, fromModel := before.Provider, before.Model
	var tp, tm, fp, fm string
	if err := e.db.QueryRow(`SELECT to_provider, to_model, from_provider, from_model FROM hook_moves WHERE workspace_id = ? AND agent_id = ?`, h.WorkspaceID, before.ID).Scan(&tp, &tm, &fp, &fm); err == nil && tp == before.Provider && tm == before.Model {
		fromProvider, fromModel = fp, fm
	}
	if _, err := e.db.Exec(`INSERT OR REPLACE INTO hook_moves (workspace_id, agent_id, from_provider, from_model, to_provider, to_model, hook_id, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		h.WorkspaceID, before.ID, fromProvider, fromModel, toProvider, toModel, h.ID, sqlitedb.Stamp(e.Now())); err != nil {
		slog.Warn("hook: remember move", "agent", before.ID, "err", err)
	}
}

// moveBack returns the agents that a hook moved off the provider to where they
// were, unless the owner has moved them since.
func (e *Engine) moveBack(h Hook, ev Event, from string) (status, msg string) {
	if from == "" {
		return RunSkipped, "The event names no provider."
	}
	rows, err := e.db.Query(`SELECT agent_id, from_provider, from_model, to_provider, to_model FROM hook_moves WHERE workspace_id = ? AND from_provider = ? ORDER BY agent_id`, h.WorkspaceID, from)
	if err != nil {
		return RunFailed, err.Error()
	}
	type move struct {
		id                                   int64
		fromProv, fromModel, toProv, toModel string
	}
	var all []move
	for rows.Next() {
		var m move
		if err := rows.Scan(&m.id, &m.fromProv, &m.fromModel, &m.toProv, &m.toModel); err != nil {
			rows.Close()
			return RunFailed, err.Error()
		}
		all = append(all, m)
	}
	rows.Close()
	if len(all) == 0 {
		return RunSkipped, "No agent was moved off " + from + " by a hook."
	}
	var moved, left, failed []string
	forget := func(id int64) {
		_, _ = e.db.Exec(`DELETE FROM hook_moves WHERE workspace_id = ? AND agent_id = ?`, h.WorkspaceID, id)
	}
	for _, m := range all {
		a, err := e.agents.Get(h.WorkspaceID, m.id)
		switch {
		case err != nil || a.Status == agent.StatusTerminated:
			forget(m.id)
			continue
		case !inScope(h, a):
			continue
		case a.Provider != m.toProv || a.Model != m.toModel:
			forget(m.id) // moved by someone since: it stays where it was put
			left = append(left, fmt.Sprintf("#%d was moved since", a.ID))
			continue
		}
		if e.Models != nil && !e.Models.Has(h.WorkspaceID, m.fromProv, m.fromModel) {
			failed = append(failed, fmt.Sprintf("#%d: %s %s is no longer set up", a.ID, m.fromProv, m.fromModel))
			continue
		}
		if _, err := e.Actions.SetModel(agent.ModelRequest{IdempotencyKey: fmt.Sprintf("hook-%d-%s-%d", h.ID, ev.ID, a.ID), WorkspaceID: h.WorkspaceID,
			AgentID: a.ID, Provider: m.fromProv, Model: m.fromModel, ByHook: h.Name}); err != nil {
			failed = append(failed, fmt.Sprintf("#%d: %v", a.ID, err))
			continue
		}
		forget(m.id)
		moved = append(moved, fmt.Sprintf("#%d", a.ID))
	}
	return switchResult(moved, left, failed, "Moved back to "+from+": ")
}
