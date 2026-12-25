package workflow

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/timer"
)

// Engine starts runs on events and walks them. It listens to the hook
// engine (hook.Engine.Subscribe): an event is copied onto a queue and the
// listener returns, so a workflow never slows an agent's turn.
type Engine struct {
	db    *sql.DB
	hooks *hook.Engine
	Lookup
	// Now is the clock (tests).
	Now func() time.Time
	// Roots lists the project folders of a workspace: where a command may run
	// (set by the backend; nil: the event's project only).
	Roots func(ws string) []string

	mu     sync.Mutex
	queue  []hook.Event
	wake   chan struct{}
	busy   int // events not yet handled, runs not yet finished
	ctx    context.Context
	active map[int64]*activeRun
	parsed map[string]*Workflow // by text hash
	// lst are the runs listening for an event: the waits (wait.go).
	lst listeners
	// emitted: when each custom name was emitted in the last minute.
	emitMu  sync.Mutex
	emitted map[string][]time.Time
	// Timers holds the idle timers (idle.go); nil: no agent.idle events.
	Timers *timer.Service
	// jobs are what the engine's goroutine does besides the queue of events.
	jobs []func()

	// startMu serializes deciding whether a run may start with a run's end
	// releasing the next one waiting on its key.
	startMu sync.Mutex
	slots   chan struct{}
	idle    *sync.Cond
	runs    sync.WaitGroup // runs in flight, for a clean stop
}

type activeRun struct {
	cancel context.CancelFunc
	reason string // why it was stopped from outside ("" while it runs)
}

// NewEngine returns an engine that runs its steps with hooks' runners and
// listens to its events. Start it with Run.
func NewEngine(db *sql.DB, hooks *hook.Engine, l Lookup) *Engine {
	e := &Engine{db: db, hooks: hooks, Lookup: l, Now: time.Now, wake: make(chan struct{}, 1),
		active: map[int64]*activeRun{}, parsed: map[string]*Workflow{}, slots: make(chan struct{}, MaxActiveRuns), ctx: context.Background()}
	e.idle = sync.NewCond(&e.mu)
	if hooks != nil {
		hooks.Subscribe(e.Handle)
	}
	return e
}

// Handle is the hook engine's listener: it must not block.
func (e *Engine) Handle(ev hook.Event) {
	// The hook engine's own idle events belong to its hooks; a workflow's
	// agent.idle comes from its own timers (idle.go), each with its idle_for.
	if !Startable(ev.Kind) || ev.Kind == hook.AgentIdle {
		return
	}
	e.enqueue(ev)
}

func (e *Engine) enqueue(ev hook.Event) {
	e.mu.Lock()
	e.queue = append(e.queue, ev)
	e.busy++
	e.mu.Unlock()
	e.poke()
}

// later runs f on the engine's goroutine, after the events already queued.
func (e *Engine) later(f func()) {
	e.mu.Lock()
	e.jobs = append(e.jobs, f)
	e.busy++
	e.mu.Unlock()
	e.poke()
}

func (e *Engine) poke() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Run recovers the runs a restart left, then handles events until ctx ends.
// Runs that are still going when ctx ends stay `running` in the database and
// are picked up by the next Run.
func (e *Engine) Run(ctx context.Context) {
	e.mu.Lock()
	e.ctx = ctx
	e.mu.Unlock()
	e.recover()
	for {
		for {
			e.mu.Lock()
			if len(e.queue) == 0 && len(e.jobs) == 0 {
				e.mu.Unlock()
				break
			}
			if len(e.queue) > 0 {
				ev := e.queue[0]
				e.queue = e.queue[1:]
				e.mu.Unlock()
				e.dispatch(ev)
			} else {
				f := e.jobs[0]
				e.jobs = e.jobs[1:]
				e.mu.Unlock()
				f()
			}
			e.done()
		}
		select {
		case <-ctx.Done():
			e.runs.Wait()
			return
		case <-e.wake:
		}
	}
}

func (e *Engine) done() {
	e.mu.Lock()
	e.busy--
	e.idle.Broadcast()
	e.mu.Unlock()
}

// Flush waits until every event is handled and every run has ended, for tests
// and shutdown. It reports whether that happened within timeout.
func (e *Engine) Flush(timeout time.Duration) bool {
	t := time.AfterFunc(timeout, func() { e.mu.Lock(); e.idle.Broadcast(); e.mu.Unlock() })
	defer t.Stop()
	deadline := time.Now().Add(timeout)
	e.mu.Lock()
	defer e.mu.Unlock()
	for e.busy > 0 {
		if time.Now().After(deadline) {
			return false
		}
		e.idle.Wait()
	}
	return true
}

func (e *Engine) context() context.Context {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ctx
}

// Changed is told that a workflow was saved, switched or deleted.
func (e *Engine) Changed(ws string) {
	// A run that waits on a key may be free to go now.
	e.releaseQueued()
	// A saved or switched workflow may add or drop an agent.idle entry.
	if e.Timers != nil {
		e.later(func() { e.catchUpIdle(ws) })
	}
}

// workflowOf parses a stored text once per hash.
func (e *Engine) workflowOf(hash, text string) *Workflow {
	e.mu.Lock()
	w, ok := e.parsed[hash]
	e.mu.Unlock()
	if ok {
		return w
	}
	p := Parse(text)
	if !p.OK {
		w = nil
	} else {
		w = p.Workflow
	}
	e.mu.Lock()
	if len(e.parsed) > 200 {
		e.parsed = map[string]*Workflow{}
	}
	e.parsed[hash] = w
	e.mu.Unlock()
	return w
}

// dispatch finds the workflows an event starts a run in.
func (e *Engine) dispatch(ev hook.Event) {
	e.trackIdle(ev)
	e.dispatchEvent(ev, nil)
}

// started is what dispatching an event did: the runs it started or queued,
// and how many starts were refused (each is written as a refused run).
type started struct {
	Runs    []int64
	Refused int
}

// dispatchEvent offers the event to the runs that wait for it, then starts a
// run for every entry of an enabled workflow that matches it. only, when
// given, narrows which entries may (an idle timer or a webhook belongs to one).
func (e *Engine) dispatchEvent(ev hook.Event, only func(Row, *Part) bool) (res started) {
	view, depth, chain := e.Lookup.view(ev)
	e.offer(ev, view) // the runs that wait for this kind
	rows, err := listRows(e.db, `workspace_id = ? AND enabled = 1`, ev.WorkspaceID)
	if err != nil {
		slog.Warn("workflow: list", "err", err)
		return res
	}
	for _, row := range rows {
		w := e.workflowOf(row.Hash, row.Text)
		if w == nil || !w.Enabled || unsupported(w) != "" {
			continue
		}
		for i := range w.Parts {
			c := &w.Parts[i]
			if c.Kind != "event" || c.Type != ev.Kind || !paramsMatch(c.Data, view) || (only != nil && !only(row, c)) {
				continue
			}
			roots := map[string]any{"event": view, "actions": map[string]any{}, "vars": w.Vars, "run": map[string]any{}}
			if where := strString(c.Data["where"]); where != "" {
				ok, err := Condition(where, roots)
				if err != nil {
					e.refuse(row, ev, c.ID, view, depth, chain, "", fmt.Sprintf("the `where` of events.%s could not be read: %v", c.ID, err))
					res.Refused++
					continue
				}
				if !ok {
					continue
				}
			}
			switch id := e.start(row, w, *c, ev, view, depth+1, chain); {
			case id > 0:
				res.Runs = append(res.Runs, id)
			case id < 0:
				res.Refused++
			}
		}
	}
	return res
}

// paramsMatch checks the settings of an event entry (or of a wait): project,
// outcome, provider, window, and for the workflow kinds workflow and status.
// A setting that is empty matches everything.
func paramsMatch(settings map[string]any, view map[string]any) bool {
	for _, k := range []string{"project", "outcome", "provider", "window", "workflow", "status", "name"} {
		want, _ := settings[k].(string)
		if want == "" {
			continue
		}
		var got string
		switch k {
		case "project":
			if a, ok := view["agent"].(map[string]any); ok {
				got, _ = a["project"].(string)
			} else {
				got, _ = view["project"].(string) // a custom event is emitted for a project
			}
		default:
			got, _ = view[k].(string)
		}
		if got != want {
			return false
		}
	}
	return true
}

// limit is a workflow's limit: the text's, which may only lower the default.
func limit(w *Workflow, name string) int {
	def := 0
	if info := limitInfo(name); info != nil {
		def, _ = info.Default.(int)
	}
	if n, ok := number(w.Limits[name]); ok && int(n) >= 1 && int(n) < def {
		return int(n)
	}
	return def
}

// runtimeLimit is the run's lifetime: the text's, or the default, when shorter.
func runtimeLimit(w *Workflow) time.Duration {
	def, _ := ParseDuration("24h")
	if s, ok := w.Limits["runtime"].(string); ok {
		if d, err := ParseDuration(s); err == nil && d > 0 && d < def {
			return d
		}
	}
	return def
}

// start decides whether a run may begin and writes it down. A refusal is
// written as a run too, so the owner sees it (docs section 9).
func (e *Engine) start(row Row, w *Workflow, c Part, ev hook.Event, view map[string]any, depth int, chain []string) int64 {
	e.startMu.Lock()
	defer e.startMu.Unlock()
	now := e.Now()
	key := ""
	if cc, ok := c.Data["concurrency"].(map[string]any); ok {
		roots := map[string]any{"event": view, "actions": map[string]any{}, "vars": w.Vars, "run": map[string]any{}}
		k, err := ExpandText(strString(cc["key"]), roots)
		if err != nil {
			e.refuse(row, ev, c.ID, view, depth, chain, "", fmt.Sprintf("the concurrency key of “%s” could not be read: %v", c.ID, err))
			return -1
		}
		key = k
	}
	info := RunInfo{Cause: &Cause{ID: ev.ID, Kind: ev.Kind, At: ev.At, Entry: c.ID, View: view, Event: &ev}, StartedBy: c.Ref(), Depth: depth, Chain: append(append([]string{}, chain...), w.ID), Key: key}
	info.Deadline = now.Add(runtimeLimit(w))
	refuse := func(why string) { e.refuseInfo(row, info, why) }
	// refused is what start returns when the owner will see a refused run.
	const refused = -1

	if depth > limit(w, "depth") {
		refuse(fmt.Sprintf("limit depth (%d) reached: %s", limit(w, "depth"), strings.Join(info.Chain, " → ")))
		return refused
	}
	runs, err := listRuns(e.db, `workflow_id = ? AND (status IN ('queued','running','waiting') OR started_at >= ?)`, row.ID, sqlitedb.Stamp(now.Add(-time.Hour-time.Minute)))
	if err != nil {
		slog.Warn("workflow: count runs", "err", err)
		return 0
	}
	hour, live := 0, 0
	status := RunRunning
	for _, r := range runs {
		if r.Status != RunRefused && !r.StartedAt.Before(now.Add(-time.Hour)) {
			hour++
		}
		if r.Status == RunRunning || r.Status == RunWaiting {
			live++
		}
		if key != "" && r.Info.Key == key && (r.Status == RunQueued || r.Status == RunRunning || r.Status == RunWaiting) {
			if cc, _ := c.Data["concurrency"].(map[string]any); cc["on_conflict"] == "queue" {
				status = RunQueued
			} else {
				refuse(fmt.Sprintf("concurrency key “%s” is busy (run %d); skipped", key, r.ID))
				return refused
			}
		}
	}
	if hour >= limit(w, "runs_per_hour") {
		refuse(fmt.Sprintf("limit runs_per_hour (%d) reached", limit(w, "runs_per_hour")))
		return refused
	}
	if live >= limit(w, "concurrent") && status != RunQueued {
		refuse(fmt.Sprintf("limit concurrent (%d) reached", limit(w, "concurrent")))
		return refused
	}
	run := Run{WorkspaceID: row.WorkspaceID, WorkflowID: row.ID, Slug: row.Slug, TextHash: row.Hash, Status: status, StartedAt: now, Info: info}
	id, err := e.insert(row, run)
	if err != nil {
		slog.Warn("workflow: start run", "err", err)
		return 0
	}
	run.ID = id
	if status == RunRunning {
		e.launch(run)
	}
	return id
}

// refuse writes a run that never started because the event could not be read.
func (e *Engine) refuse(row Row, ev hook.Event, entry string, view map[string]any, depth int, chain []string, key, why string) {
	info := RunInfo{Cause: &Cause{ID: ev.ID, Kind: ev.Kind, At: ev.At, Entry: entry, View: view, Event: &ev}, StartedBy: refOf("event", entry), Depth: depth, Chain: chain, Key: key}
	e.refuseInfo(row, info, why)
}

func (e *Engine) refuseInfo(row Row, info RunInfo, why string) {
	now := e.Now()
	info.StoppedBecause = why
	run := Run{WorkspaceID: row.WorkspaceID, WorkflowID: row.ID, Slug: row.Slug, TextHash: row.Hash, Status: RunRefused, StartedAt: now, EndedAt: now, Info: info}
	if _, err := e.insert(row, run); err != nil {
		slog.Warn("workflow: log refused run", "err", err)
	}
}

func (e *Engine) insert(row Row, run Run) (int64, error) {
	tx, err := e.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := keepText(tx, row.Hash, row.Text); err != nil {
		return 0, err
	}
	id, err := insertRun(tx, run)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// releaseQueued starts the oldest queued run of each key that is free.
func (e *Engine) releaseQueued() {
	e.startMu.Lock()
	defer e.startMu.Unlock()
	queued, err := listRuns(e.db, `status = 'queued' ORDER BY id`)
	if err != nil {
		slog.Warn("workflow: list queued", "err", err)
		return
	}
	for _, q := range queued {
		busy, _ := listRuns(e.db, `workflow_id = ? AND status IN ('running','waiting')`, q.WorkflowID)
		taken := false
		for _, r := range busy {
			if r.Info.Key == q.Info.Key {
				taken = true
			}
		}
		if taken {
			continue
		}
		q.Status = RunRunning
		if err := updateRun(e.db, q); err != nil {
			slog.Warn("workflow: release", "err", err)
			continue
		}
		e.launch(q)
	}
}

// Stop ends a run from outside: queued ones at once, running ones at their
// next action (a command in flight is killed).
func (e *Engine) Stop(r Run) error {
	reason := "stopped by you at " + e.Now().Format("15:04")
	e.mu.Lock()
	a := e.active[r.ID]
	if a != nil {
		a.reason = reason
		a.cancel()
	}
	e.mu.Unlock()
	if a != nil {
		return nil
	}
	cur, err := getRun(e.db, r.WorkspaceID, r.ID)
	if err != nil {
		return err
	}
	if cur.Status != RunQueued && cur.Status != RunRunning && cur.Status != RunWaiting {
		return nil
	}
	cur.Status, cur.EndedAt, cur.Info.StoppedBecause = RunStopped, e.Now(), reason
	return updateRun(e.db, cur)
}
