package hook

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/timer"
	"github.com/devark28/xhaos/app/tool"
)

// idleTimer is the timer kind that carries "agent X has rested for hook Y's delay".
const idleTimer = "hook.idle"

// Agents is what the engine needs to know about an agent.
type Agents interface {
	Get(workspaceID string, id int64) (agent.Agent, error)
}

// Engine turns the event log into hook Events, tells its subscribers, and
// runs the hooks that match. Create it with NewEngine, set the fields, and
// start it with Run.
type Engine struct {
	db     *sql.DB
	agents Agents
	timers *timer.Service

	// Sandbox confines command hooks, as it confines the agent's own commands.
	Sandbox sandbox.Config
	// ProjectRoot maps a project to its folder.
	ProjectRoot func(workspaceID string, projectID int64) (string, error)
	// Now is the clock (tests).
	Now func() time.Time
	// Actions starts agents and moves them (the start_agent and switch_model
	// actions); Models says which models exist; Webhook is the client that
	// calls a notify hook's webhook (it must refuse private addresses, see
	// web.Client); BaseURL is the server's public address, for links to agents.
	Actions Actions
	Models  Models
	Webhook *http.Client
	BaseURL string
	// Live, when set, is told whenever a run is logged or an event stored
	// (see Notice: the page reloads its first page, only while it is shown).
	Live Notifier

	startedMu sync.Mutex
	started   startedHere // agents hooks started from the events being handled (guard.go)

	mu      sync.Mutex
	subs    []func(Event)
	last    map[agentKey]string // each agent's last status seen
	in      []input             // waiting for the translator
	jobs    []job               // waiting for the runner
	busy    int                 // inputs and jobs not yet finished
	inWake  chan struct{}
	jobWake chan struct{}
}

type agentKey struct {
	ws string
	id int64
}

// input is a committed log event, or a timer that came due, for the translator.
type input struct {
	log  *eventlog.Event
	idle *idlePayload
	out  *Event // an event another package emitted (Emit)
}

type idlePayload struct {
	Workspace string `json:"workspace"`
	Agent     int64  `json:"agent"`
	Hook      int64  `json:"hook"`
}

type job struct {
	hook Hook
	ev   Event
}

// NewEngine returns an engine over db. timers may be nil (no idle events).
func NewEngine(db *sql.DB, agents Agents, timers *timer.Service) *Engine {
	e := &Engine{db: db, agents: agents, timers: timers, Now: time.Now, last: map[agentKey]string{},
		inWake: make(chan struct{}, 1), jobWake: make(chan struct{}, 1)}
	if timers != nil {
		timers.Handle(idleTimer, func(t timer.Timer) {
			var p idlePayload
			if json.Unmarshal(t.Payload, &p) == nil {
				e.push(input{idle: &p})
			}
		})
	}
	return e
}

// SetAgents says where to look agents up (the engine is made before they exist).
func (e *Engine) SetAgents(a Agents) { e.agents = a }

// Subscribe adds a listener that sees every Event the engine makes, in order,
// on the engine's own goroutine; it must not block. The workflows feature is
// meant to subscribe here.
func (e *Engine) Subscribe(f func(Event)) {
	e.mu.Lock()
	e.subs = append(e.subs, f)
	e.mu.Unlock()
}

// Feed takes a committed log event (it is the engine's eventlog.Publisher).
// It returns at once: the work is done on the engine's goroutines.
func (e *Engine) Feed(ev eventlog.Event) {
	switch ev.Kind {
	case agent.EventCreated, agent.EventStatus:
	case agent.EventMessage:
		if !strings.Contains(string(ev.Data), `"`+agent.FromCompaction+`"`) {
			return
		}
	case agent.EventTool:
		if !strings.Contains(string(ev.Data), `"ask_user"`) {
			return
		}
	default:
		return
	}
	e.push(input{log: &ev})
}

func (e *Engine) push(in input) {
	e.mu.Lock()
	e.in = append(e.in, in)
	e.busy++
	e.mu.Unlock()
	select {
	case e.inWake <- struct{}{}:
	default:
	}
}

func (e *Engine) pushJob(j job) {
	e.mu.Lock()
	e.jobs = append(e.jobs, j)
	e.busy++
	e.mu.Unlock()
	select {
	case e.jobWake <- struct{}{}:
	default:
	}
}

func (e *Engine) done() {
	e.mu.Lock()
	e.busy--
	e.mu.Unlock()
}

// Flush waits until every event fed so far has been handled and its hooks
// have run (for tests, and for a clean shutdown); it reports false at timeout.
func (e *Engine) Flush(timeout time.Duration) bool {
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		e.mu.Lock()
		n := e.busy
		e.mu.Unlock()
		if n == 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// Run handles events and runs hooks until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	e.seed()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); e.translate(ctx) }()
	go func() { defer wg.Done(); e.execute(ctx) }()
	wg.Wait()
}

// seed learns every agent's status, so a restart does not make a running
// agent look new.
func (e *Engine) seed() {
	rows, err := e.db.Query(`SELECT workspace_id, id, status FROM agents`)
	if err != nil {
		slog.Warn("hook: read agent statuses", "err", err)
		return
	}
	defer rows.Close()
	e.mu.Lock()
	defer e.mu.Unlock()
	for rows.Next() {
		var k agentKey
		var s string
		if rows.Scan(&k.ws, &k.id, &s) == nil {
			e.last[k] = s
		}
	}
}

func (e *Engine) translate(ctx context.Context) {
	for {
		e.mu.Lock()
		var in input
		have := len(e.in) > 0
		if have {
			in, e.in = e.in[0], e.in[1:]
		}
		e.mu.Unlock()
		if !have {
			select {
			case <-ctx.Done():
				return
			case <-e.inWake:
			}
			continue
		}
		e.handle(in)
		e.done()
	}
}

func (e *Engine) execute(ctx context.Context) {
	for {
		e.mu.Lock()
		var j job
		have := len(e.jobs) > 0
		if have {
			j, e.jobs = e.jobs[0], e.jobs[1:]
		}
		e.mu.Unlock()
		if !have {
			select {
			case <-ctx.Done():
				return
			case <-e.jobWake:
			}
			continue
		}
		e.runHook(ctx, j.hook, j.ev)
		e.done()
	}
}

func resting(status string) bool {
	return status == agent.StatusComplete || status == agent.StatusPaused || status == agent.StatusIdle
}

// handle turns one log event or timer into hook Events.
func (e *Engine) handle(in input) {
	if in.out != nil {
		e.deliver(*in.out)
		return
	}
	if in.idle != nil {
		e.fireIdle(*in.idle)
		return
	}
	le := *in.log
	k := agentKey{le.WorkspaceID, le.AgentID}
	a, err := e.agents.Get(le.WorkspaceID, le.AgentID)
	if err != nil {
		slog.Warn("hook: unknown agent", "agent", le.AgentID, "err", err)
		return
	}
	switch le.Kind {
	case agent.EventCreated:
		e.setLast(k, agent.StatusIdle)
		e.emit(a, AgentCreated, nil, nil)
		if a.ForkOf != 0 {
			// The fork's paths are still empty; its source's worktrees are
			// what a hook may want (the fork must not write there).
			wt, err := Worktrees(e.db, a.WorkspaceID, a.ForkOf)
			if err != nil || wt == nil {
				wt = []string{}
				if err != nil {
					slog.Warn("hook: source worktrees", "agent", a.ForkOf, "err", err)
				}
			}
			e.emit(a, AgentForked, map[string]any{"source": a.ForkOf, "forkSeq": a.ForkSeq, "sourceWorktrees": wt}, nil)
		}
	case agent.EventMessage:
		var m agent.MessageData
		if json.Unmarshal(le.Data, &m) == nil && m.From == agent.FromCompaction {
			e.emit(a, AgentCompacted, map[string]any{"covers": m.Covers}, nil)
		}
	case agent.EventTool:
		var d agent.ToolData
		if json.Unmarshal(le.Data, &d) == nil && d.Name == "ask_user" && d.State == agent.ToolDone && d.By == agent.FromOwner {
			e.emit(a, AgentQuestionAnswered, map[string]any{"call": d.CallID}, nil)
		}
	case agent.EventStatus:
		var d agent.StatusData
		if json.Unmarshal(le.Data, &d) != nil {
			return
		}
		prev := e.setLast(k, d.Status)
		if prev == d.Status {
			return
		}
		e.status(a, prev, d.Status)
	}
}

func (e *Engine) setLast(k agentKey, status string) (prev string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	prev = e.last[k]
	e.last[k] = status
	return prev
}

// status emits what a change of status means.
func (e *Engine) status(a agent.Agent, prev, now string) {
	// Whatever it does now, a rest that was counting down is over.
	if resting(prev) && !resting(now) {
		e.cancelIdle(a)
	}
	switch now {
	case agent.StatusRunning:
		e.emit(a, AgentStarted, nil, nil)
	case agent.StatusTerminated:
		e.emit(a, AgentTerminated, nil, nil)
		return
	case agent.StatusAttention:
		e.emit(a, AgentWaiting, nil, nil)
	}
	if prev == agent.StatusRunning && now != agent.StatusRunning {
		e.emit(a, AgentTurnEnded, map[string]any{"outcome": now}, nil)
	}
	if now == agent.StatusComplete {
		e.emit(a, AgentCompleted, nil, nil)
	}
	if resting(now) && !resting(prev) {
		e.startIdle(a, e.Now())
	}
}

// Emit tells the subscribers about an event another package made (the
// provider.* kinds) and queues the hooks that match its kind. It fills in the
// ID and time, and the agent's title, parent and project when ev.AgentID is
// set. It returns at once; the event is delivered in order with the others.
func (e *Engine) Emit(ev Event) {
	if ev.ID == "" {
		ev.ID = newID()
	}
	if ev.At.IsZero() {
		ev.At = e.Now()
	}
	if ev.AgentID != 0 && e.agents != nil {
		if a, err := e.agents.Get(ev.WorkspaceID, ev.AgentID); err == nil {
			ev.ParentID, ev.AgentTitle, ev.ProjectID = a.ParentID, a.Title, a.ProjectID
			if a.ProjectID != 0 && e.ProjectRoot != nil {
				if root, err := e.ProjectRoot(a.WorkspaceID, a.ProjectID); err == nil {
					ev.ProjectRoot = root
				}
			}
		}
	}
	if ev.Paths.Worktrees == nil {
		ev.Paths.Worktrees = []string{}
	}
	if ev.Paths.Touched == nil {
		ev.Paths.Touched = []string{}
	}
	e.push(input{out: &ev})
}

// deliver logs, announces and matches an event made by Emit.
func (e *Engine) deliver(ev Event) {
	logEvent(e.db, ev)
	e.mu.Lock()
	subs := append([]func(Event){}, e.subs...)
	e.mu.Unlock()
	for _, f := range subs {
		f(ev)
	}
	hooks, err := hooksFor(e.db, ev.WorkspaceID, ev.Kind, ev.ProjectID)
	if err != nil {
		slog.Warn("hook: find hooks", "err", err)
		return
	}
	for _, h := range hooks {
		e.pushJob(job{h, ev})
	}
}

// build makes the Event for an agent, with the paths it has recorded.
func (e *Engine) build(a agent.Agent, kind string, data map[string]any) Event {
	ev := Event{ID: newID(), Kind: kind, At: e.Now(), WorkspaceID: a.WorkspaceID, AgentID: a.ID, ParentID: a.ParentID,
		AgentTitle: a.Title, ProjectID: a.ProjectID, Data: data, Paths: Paths{Worktrees: []string{}, Touched: []string{}}}
	if a.ProjectID != 0 && e.ProjectRoot != nil {
		if root, err := e.ProjectRoot(a.WorkspaceID, a.ProjectID); err == nil {
			ev.ProjectRoot = root
		}
	}
	if p, err := pathsOf(e.db, a.WorkspaceID, a.ID); err == nil {
		ev.Paths = p
	}
	return ev
}

// emit tells the subscribers about an event and queues the hooks it matches
// (only those in only, when given: a timer event belongs to one hook).
func (e *Engine) emit(a agent.Agent, kind string, data map[string]any, only *Hook) {
	ev := e.build(a, kind, data)
	if id := logEvent(e.db, ev); id != 0 && e.Live != nil {
		e.Live(Notice{WorkspaceID: ev.WorkspaceID, Kind: NoticeEvents, ID: id})
	}
	e.mu.Lock()
	subs := append([]func(Event){}, e.subs...)
	e.mu.Unlock()
	for _, f := range subs {
		f(ev)
	}
	if only != nil {
		e.pushJob(job{*only, ev})
		return
	}
	if kind == AgentIdle {
		return
	}
	hooks, err := hooksFor(e.db, ev.WorkspaceID, kind, ev.ProjectID)
	if err != nil {
		slog.Warn("hook: find hooks", "err", err)
		return
	}
	for _, h := range hooks {
		e.pushJob(job{h, ev})
	}
}

// ---- idle timers ----------------------------------------------------------------

func idleKey(ws string, agentID, hookID int64) string {
	return fmt.Sprintf("%s/%d/%d", ws, agentID, hookID)
}

// startIdle sets, for each enabled agent.idle hook that applies, the timer
// that fires when the agent has rested for the hook's delay after since.
func (e *Engine) startIdle(a agent.Agent, since time.Time) {
	if e.timers == nil {
		return
	}
	hooks, err := hooksFor(e.db, a.WorkspaceID, AgentIdle, a.ProjectID)
	if err != nil {
		slog.Warn("hook: find idle hooks", "err", err)
		return
	}
	for _, h := range hooks {
		e.scheduleIdle(a.WorkspaceID, a.ID, h, since)
	}
}

func (e *Engine) scheduleIdle(ws string, agentID int64, h Hook, since time.Time) {
	payload, _ := json.Marshal(idlePayload{Workspace: ws, Agent: agentID, Hook: h.ID})
	err := e.timers.Schedule(timer.Timer{WorkspaceID: ws, Kind: idleTimer, Key: idleKey(ws, agentID, h.ID),
		Due: since.Add(time.Duration(h.AfterSecs) * time.Second), Payload: payload})
	if err != nil {
		slog.Warn("hook: schedule idle timer", "err", err)
	}
}

func (e *Engine) cancelIdle(a agent.Agent) {
	if e.timers == nil {
		return
	}
	if _, err := e.timers.CancelPrefix(idleTimer, fmt.Sprintf("%s/%d/", a.WorkspaceID, a.ID)); err != nil {
		slog.Warn("hook: cancel idle timers", "err", err)
	}
}

// ForgetIdle drops the pending idle timers of a hook (it was deleted or turned off).
func (e *Engine) ForgetIdle(ws string, hookID int64) {
	if e.timers == nil {
		return
	}
	if _, err := e.timers.CancelSuffix(idleTimer, fmt.Sprintf("/%d", hookID), ws+"/"); err != nil {
		slog.Warn("hook: cancel idle timers", "err", err)
	}
}

// CatchUp sets the idle timers of a new or re-enabled agent.idle hook for the
// agents that are resting already, counting from their last activity: an
// agent that finished a week ago is cleaned at once, one that finished an
// hour ago in 23 hours.
func (e *Engine) CatchUp(h Hook) error {
	if e.timers == nil || h.Event != AgentIdle || !h.Enabled {
		return nil
	}
	rows, err := e.db.Query(`SELECT id FROM agents WHERE workspace_id = ? AND status IN (?, ?, ?) AND (? = 0 OR project_id = ?) ORDER BY id`,
		h.WorkspaceID, agent.StatusComplete, agent.StatusPaused, agent.StatusIdle, h.ProjectID, h.ProjectID)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		var at string
		err := e.db.QueryRow(`SELECT at FROM events WHERE workspace_id = ? AND agent_id = ? ORDER BY seq DESC LIMIT 1`, h.WorkspaceID, id).Scan(&at)
		since := e.Now()
		if err == nil {
			if t, perr := time.Parse(time.RFC3339Nano, at); perr == nil {
				since = t
			}
		}
		e.scheduleIdle(h.WorkspaceID, id, h, since)
	}
	return nil
}

// fireIdle: the timer of one hook came due for one agent.
func (e *Engine) fireIdle(p idlePayload) {
	a, err := e.agents.Get(p.Workspace, p.Agent)
	if err != nil || !resting(a.Status) {
		return // gone, or at work again (its timer was cancelled, or this is a late repeat)
	}
	h, err := getHook(e.db, p.Workspace, p.Hook)
	if err != nil || !h.Enabled || h.Event != AgentIdle || (h.ProjectID != 0 && h.ProjectID != a.ProjectID) {
		return
	}
	e.emit(a, AgentIdle, map[string]any{"after": h.AfterSecs}, &h)
}

// ---- what agents made ------------------------------------------------------------

// OnTool is the runner's OnTool callback: it remembers the worktrees an agent
// created and the files it wrote.
func (e *Engine) OnTool(ws string, a agent.Agent, root string, call tool.Call, runErr error) {
	now := e.Now()
	switch call.Name {
	case "bash":
		// A command that failed late may still have made the worktree: the
		// disk decides, not the exit code.
		for _, p := range WorktreesAdded(root, call.Summary) {
			real, err := filepath.EvalSymlinks(p)
			rootReal, rerr := filepath.EvalSymlinks(root)
			if err != nil || rerr != nil || !within(rootReal, real) || !IsLinkedWorktree(real) {
				continue
			}
			fresh, err := rememberNew(e.db, ws, a.ID, kindWorktree, p, now)
			if err != nil {
				slog.Warn("hook: remember worktree", "agent", a.ID, "err", err)
			}
			if fresh { // once per worktree, however many commands name it
				e.Emit(Event{Kind: WorktreeCreated, WorkspaceID: ws, AgentID: a.ID, Paths: Paths{Worktrees: []string{p}},
					Data: map[string]any{"path": p, "repo": root, "agent": a.ID}})
			}
		}
	case "write_file", "edit_file":
		if runErr != nil {
			return
		}
		if p, err := tool.Resolve(root, call.Summary); err == nil {
			if err := remember(e.db, ws, a.ID, kindTouched, p, now); err != nil {
				slog.Warn("hook: remember file", "agent", a.ID, "err", err)
			}
		}
	}
}

// ---- running hooks ---------------------------------------------------------------

func (e *Engine) runHook(ctx context.Context, h Hook, ev Event) {
	start := e.Now()
	status, msg, freed := RunFailed, "", int64(0)
	switch h.Action {
	case ActionCleanCaches:
		status, msg, freed = e.cleanCaches(ctx, h.WorkspaceID, ev)
	case ActionCommand:
		status, msg = e.command(ctx, h, ev)
	case ActionNotify:
		status, msg = e.notify(ctx, h, ev)
	case ActionStartAgent:
		status, msg = e.startAgent(h, ev)
	case ActionSwitchModel:
		status, msg = e.switchModel(h, ev)
	case ActionMessageAgent:
		status, msg = e.messageAgent(h, ev)
	default:
		msg = "unknown action " + h.Action
	}
	r := Run{WorkspaceID: h.WorkspaceID, HookID: h.ID, HookName: h.Name, Event: ev.Kind, AgentID: ev.AgentID, ProjectID: ev.ProjectID,
		Action: h.Action, Status: status, Message: msg, BytesFreed: freed, At: start, Millis: e.Now().Sub(start).Milliseconds()}
	id, err := logRun(e.db, r)
	if err != nil {
		slog.Warn("hook: log run", "err", err)
		return
	}
	if e.Live != nil {
		e.Live(Notice{WorkspaceID: h.WorkspaceID, Kind: NoticeRuns, ID: id})
	}
}

func (e *Engine) cleanCaches(ctx context.Context, ws string, ev Event) (status, msg string, freed int64) {
	if ev.ProjectRoot == "" {
		return RunSkipped, "The agent has no project folder.", 0
	}
	set, err := settingsOf(e.db, ws)
	if err != nil {
		return RunFailed, err.Error(), 0
	}
	// The project's cache folders in the list ($XHAOS_PROJECT_CACHE/…) are held
	// to the cap whether or not this agent made worktrees: nothing else ever
	// shrinks them.
	var capped []string
	if set.BuildCapGB > 0 {
		freed, capped = TrimProjectCaches(e.Sandbox.ProjectCache(ev.ProjectRoot), set.Caches, int64(set.BuildCapGB)<<30)
	}
	if len(ev.Paths.Worktrees) == 0 {
		if freed == 0 && len(capped) == 0 {
			return RunSkipped, "This agent created no worktrees.", 0
		}
		return RunOK, capSummary(freed, capped), freed
	}
	// Reload: the worktrees may have grown since the event was made.
	wts := ev.Paths.Worktrees
	if p, err := pathsOf(e.db, ev.WorkspaceID, ev.AgentID); err == nil {
		wts = p.Worktrees
	}
	res := Clean(ctx, ev.ProjectRoot, wts, worktreeCaches(set.Caches), func(wt string) string {
		others, err := othersUsing(e.db, ev.WorkspaceID, ev.AgentID, wt)
		if err != nil {
			return "could not check who else uses it: " + err.Error()
		}
		if len(others) > 0 {
			return fmt.Sprintf("agent #%d, still alive, made it too", others[0])
		}
		return ""
	})
	msg = res.Summary()
	if freed > 0 || len(capped) > 0 {
		msg += "\n" + capSummary(freed, capped)
	}
	return RunOK, msg, res.Freed + freed
}

// worktreeCaches are the entries of the list that name a folder in a worktree.
func worktreeCaches(list []CachePath) []CachePath {
	out := make([]CachePath, 0, len(list))
	for _, c := range list {
		if _, ok := inProjectCache(c.Path); !ok {
			out = append(out, c)
		}
	}
	return out
}

// capSummary is the part of a run's message about the project cache cap.
func capSummary(freed int64, lines []string) string {
	head := "Project cache folders over their cap"
	if freed > 0 {
		head += ", freed " + FormatBytes(freed)
	}
	return head + ":\n" + strings.Join(lines, "\n")
}
