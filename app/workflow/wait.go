package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/devark28/xhaos/app/hook"
)

// KindWake is the held event a wait schedules, addressed to its run
// (docs section 4.8). It is written to the event log when it is scheduled,
// when it fires and when it is cancelled.
const KindWake = "workflow.wake"

// MaxOffered bounds the events a listener keeps for a wait that has not begun.
const MaxOffered = 50

// offered is an event a listener saw: its view (`incoming.…`) and its kind.
type offered struct {
	Kind string
	View map[string]any
	ID   string
}

// A listener is a run that waits (or is about to wait) for an event kind. It
// is registered from the moment the action before the wait began, so an agent
// that completes between the two is not missed (docs section 4.10).
type listener struct {
	ws     string
	run    int64
	action string
	visit  int
	kind   string // "" until the wait begins; then the event kind
	buf    []offered
	poke   chan struct{}
}

type lkey struct {
	run    int64
	action string
	visit  int
}

// listeners are the open listeners, under their own lock.
type listeners struct {
	mu sync.Mutex
	m  map[lkey]*listener
}

func (l *listeners) get(k lkey) *listener {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.m[k]
}

// arm registers a listener (once) and returns it.
func (e *Engine) arm(ws string, k lkey) *listener {
	e.lst.mu.Lock()
	defer e.lst.mu.Unlock()
	if e.lst.m == nil {
		e.lst.m = map[lkey]*listener{}
	}
	if l := e.lst.m[k]; l != nil {
		return l
	}
	l := &listener{ws: ws, run: k.run, action: k.action, visit: k.visit, poke: make(chan struct{}, 1)}
	e.lst.m[k] = l
	return l
}

// disarm drops one listener.
func (e *Engine) disarm(k lkey) {
	e.lst.mu.Lock()
	delete(e.lst.m, k)
	e.lst.mu.Unlock()
}

// disarmRun drops every listener of a run (it ended).
func (e *Engine) disarmRun(run int64) {
	e.lst.mu.Lock()
	for k := range e.lst.m {
		if k.run == run {
			delete(e.lst.m, k)
		}
	}
	e.lst.mu.Unlock()
}

// offer hands an event to every listener of its workspace. The listener
// keeps it; the waiting run decides, on its own goroutine, whether it is the
// one (its `where` reads the run's own actions).
func (e *Engine) offer(ev hook.Event, view map[string]any) {
	e.lst.mu.Lock()
	defer e.lst.mu.Unlock()
	for _, l := range e.lst.m {
		if l.ws != ev.WorkspaceID || (l.kind != "" && l.kind != ev.Kind) {
			continue
		}
		l.buf = append(l.buf, offered{Kind: ev.Kind, View: view, ID: ev.ID})
		if len(l.buf) > MaxOffered {
			l.buf = l.buf[len(l.buf)-MaxOffered:]
		}
		select {
		case l.poke <- struct{}{}:
		default:
		}
	}
}

// take returns what a listener has seen since the last take.
func (e *Engine) take(l *listener) []offered {
	e.lst.mu.Lock()
	defer e.lst.mu.Unlock()
	out := l.buf
	l.buf = nil
	return out
}

// armAfter registers a listener for every wait on an event that follows the
// thing that is about to begin (an action, or the entry that started the run).
func (x *executor) armAfter(ref Ref) {
	for i := range x.w.Parts {
		c := &x.w.Parts[i]
		if c.Kind != "action" || c.Type != "wait" || plainWith(*c)["event"] == nil {
			continue
		}
		follows := false
		for _, r := range x.edges.Before[c.ID] {
			if r == ref {
				follows = true
			}
		}
		if !follows {
			continue
		}
		visit := x.visits[c.ID] + 1
		if _, ok := getWait(x.e.db, x.run.ID, c.ID, visit); ok {
			continue
		}
		now := x.e.Now()
		x.e.arm(x.run.WorkspaceID, lkey{x.run.ID, c.ID, visit})
		if err := putWait(x.e.db, Wait{RunID: x.run.ID, Action: c.ID, Visit: visit, Kind: "event", SinceAt: now, DueAt: now, Status: WaitArmed, Needed: 1}); err != nil {
			slog.Warn("workflow: arm wait", "run", x.run.ID, "action", c.ID, "err", err)
		}
	}
}

// wake writes the held event's state to the event log.
func (x *executor) wake(c *Part, visit int, due time.Time, state string) {
	if x.e.hooks == nil {
		return
	}
	x.e.hooks.RecordEvent(hook.Event{Kind: KindWake, WorkspaceID: x.run.WorkspaceID, Data: map[string]any{
		"run": x.run.ID, "workflow": x.run.Slug, "action": c.ID, "visit": visit, "due_at": due.UTC().Format(time.RFC3339), "state": state}})
}

// setStatus moves the run between running and waiting, for the Runs tab. A
// waiting run says which action it waits at.
func (x *executor) setStatus(status, at string) {
	x.run.Status = status
	x.run.Info.AtAction = at
	if err := updateRun(x.e.db, x.run); err != nil {
		slog.Warn("workflow: run status", "run", x.run.ID, "err", err)
	}
}

// wait is the `wait` action. It holds the run until a matching event comes or
// the held timer (the delay, or the timeout) is due, whichever is first. The
// times are absolute and stored, so a restart goes on from them.
func (x *executor) wait(ctx context.Context, c *Part, visit int, in map[string]any) (map[string]any, string, error) {
	e := x.e
	now := e.Now()
	eventKind := strString(in["event"])
	where := strString(in["where"])
	needed := 1
	if u, ok := in["until"].(map[string]any); ok {
		if n, ok := number(u["count"]); ok && n >= 1 {
			needed = int(n)
		}
	}
	span, err := x.span(in, eventKind != "")
	if err != nil {
		return nil, "", err
	}
	k := lkey{x.run.ID, c.ID, visit}
	row, had := getWait(e.db, x.run.ID, c.ID, visit)
	switch {
	case had && (row.Status == WaitMatched || row.Status == WaitTimedOut):
		return x.waitResult(c, in, row), "", x.waitError(c, row, in, span)
	case !had || row.Status == WaitArmed || row.Status == WaitCancelled:
		kind := "delay"
		if eventKind != "" {
			kind = "event"
		}
		since := now
		if had && row.Status == WaitArmed {
			since = row.SinceAt
		}
		row = Wait{RunID: x.run.ID, Action: c.ID, Visit: visit, Kind: kind, EventType: eventKind, Filter: map[string]any{"where": where}, SinceAt: since, DueAt: now.Add(span), Status: WaitWaiting, Needed: needed}
		if err := putWait(e.db, row); err != nil {
			return nil, "", err
		}
		x.wake(c, visit, row.DueAt, "scheduled")
	}
	var l *listener
	if eventKind != "" {
		l = e.lst.get(k)
		if l == nil { // a restart: listen again, and read what the log kept meanwhile
			l = e.arm(x.run.WorkspaceID, k)
			if e.hooks != nil {
				for _, ev := range e.hooks.EventsSince(x.run.WorkspaceID, eventKind, row.SinceAt) {
					view, _, _ := e.Lookup.view(ev)
					e.offer1(l, ev, view)
				}
			}
		}
		e.lst.mu.Lock()
		l.kind = eventKind
		e.lst.mu.Unlock()
		defer e.disarm(k)
	}
	settings := map[string]any{}
	for key, v := range in {
		switch key {
		case "event", "where", "timeout", "delay", "until", "on_timeout":
		default:
			settings[key] = v
		}
	}

	if st, ok := x.last[c.ID]; ok && st.Status != StepWaiting {
		st.Status = StepWaiting
		x.last[c.ID] = st
		_ = putStep(e.db, st)
	}

	// A waiting run gives its slot back, and does not hold the engine busy.
	x.setStatus(RunWaiting, c.ID)
	if x.slot {
		<-e.slots
		x.slot = false
	}
	e.mu.Lock()
	e.busy--
	e.idle.Broadcast()
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.busy++
		e.mu.Unlock()
		select {
		case e.slots <- struct{}{}:
			x.slot = true
		case <-ctx.Done():
		}
		if x.slot && ctx.Err() == nil {
			x.setStatus(RunRunning, "")
		}
	}()

	timer := time.NewTimer(max(0, row.DueAt.Sub(e.Now())))
	defer timer.Stop()
	var last map[string]any
	var poke chan struct{}
	if l != nil {
		poke = l.poke
	}
	for {
		if l != nil {
			for _, o := range e.take(l) {
				// A webhook belongs to the workflow whose inbox link took it.
				// The same for a Run button: it is for one workflow.
				if (o.Kind == WebhookReceived || o.Kind == ManualRun) && o.View["workflow"] != x.run.Slug {
					continue
				}
				if !paramsMatch(settings, o.View) {
					continue
				}
				if where != "" {
					ok, err := Condition(where, x.env(map[string]any{"incoming": o.View}))
					if err != nil {
						return nil, "", fmt.Errorf("the `where` of the wait could not be read: %v", err)
					}
					if !ok {
						continue
					}
				}
				row.Matched++
				last = o.View
				if row.Matched >= row.Needed {
					row.Status, row.Result = WaitMatched, map[string]any{"event": last, "count": row.Matched}
					_ = putWait(e.db, row)
					x.wake(c, visit, row.DueAt, "cancelled")
					return x.waitResult(c, in, row), "matched " + eventKind, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil, "", errStopped
		case <-timer.C:
			x.wake(c, visit, row.DueAt, "fired")
			if row.Kind == "delay" {
				row.Status, row.Result = WaitMatched, map[string]any{}
				_ = putWait(e.db, row)
				return map[string]any{}, "waited " + span.String(), nil
			}
			row.Status, row.Result = WaitTimedOut, map[string]any{"count": row.Matched}
			if last != nil {
				row.Result["event"] = last
			}
			_ = putWait(e.db, row)
			return x.waitResult(c, in, row), "timed out", x.waitError(c, row, in, span)
		case <-poke:
		}
	}
}

// offer1 hands one event to one listener (the log's replay after a restart).
func (e *Engine) offer1(l *listener, ev hook.Event, view map[string]any) {
	e.lst.mu.Lock()
	defer e.lst.mu.Unlock()
	l.buf = append(l.buf, offered{Kind: ev.Kind, View: view, ID: ev.ID})
}

// span is how long the wait holds at most: its delay, or its timeout.
func (x *executor) span(in map[string]any, forEvent bool) (time.Duration, error) {
	key := "delay"
	if forEvent {
		key = "timeout"
	}
	s := strString(in[key])
	if s == "" {
		return 0, fmt.Errorf("the wait has no `%s`", key)
	}
	d, err := ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("`%s`: %v", key, err)
	}
	return d, nil
}

// waitResult is what later actions read: actions.<id>.event, .count, .timed_out.
func (x *executor) waitResult(c *Part, in map[string]any, row Wait) map[string]any {
	out := map[string]any{"count": row.Matched, "timed_out": row.Status == WaitTimedOut, "event": nil}
	if ev, ok := row.Result["event"]; ok {
		out["event"] = ev
	}
	if n, ok := number(row.Result["count"]); ok {
		out["count"] = int(n)
	}
	return out
}

// waitError is the failure of a wait that timed out: "timed out after 2h".
// `on_timeout: continue` goes on instead.
func (x *executor) waitError(c *Part, row Wait, in map[string]any, span time.Duration) error {
	if row.Status != WaitTimedOut || strString(in["on_timeout"]) == "continue" {
		return nil
	}
	return errors.New("timed out after " + strings.TrimSpace(strString(in["timeout"])))
}
