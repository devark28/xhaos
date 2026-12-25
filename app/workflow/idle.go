package workflow

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/timer"
)

// agent.idle (docs 4.4, 12.1): an agent has rested (completed, paused or idle)
// for an entry's `idle_for`. It is a timer, kept in the database, so a restart
// loses none. Each entry of each enabled workflow has its own timer for each
// resting agent, set when the agent comes to rest and again when a workflow is
// saved or switched (from the agent's last activity, as the hooks do), and
// cancelled when the agent works again or is terminated.

const idleTimer = "workflow.idle"

type idlePayload struct {
	Workspace string `json:"workspace"`
	Agent     int64  `json:"agent"`
	Workflow  string `json:"workflow"`
	Entry     string `json:"entry"`
}

func idleKey(ws string, agentID int64, slug, entry string) string {
	return fmt.Sprintf("%s/%d/%s/%s", ws, agentID, slug, entry)
}

func resting(status string) bool {
	return status == agent.StatusComplete || status == agent.StatusPaused || status == agent.StatusIdle
}

// SetTimers gives the engine the timer service and handles the idle timers.
func (e *Engine) SetTimers(t *timer.Service) {
	e.Timers = t
	if t == nil {
		return
	}
	t.Handle(idleTimer, func(tm timer.Timer) {
		var p idlePayload
		if json.Unmarshal(tm.Payload, &p) == nil {
			e.later(func() { e.fireIdle(p) })
		}
	})
}

// idleSpan is an entry's idle_for, or 0 when it has none that can be read.
func idleSpan(c *Part) time.Duration {
	d, err := ParseDuration(strString(c.Data["idle_for"]))
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// idleEntries are the agent.idle entries of the enabled workflows of ws.
func (e *Engine) idleEntries(ws string) (rows []Row, entries [][]*Part) {
	all, err := listRows(e.db, `workspace_id = ? AND enabled = 1`, ws)
	if err != nil {
		slog.Warn("workflow: list", "err", err)
		return nil, nil
	}
	for _, row := range all {
		w := e.workflowOf(row.Hash, row.Text)
		if w == nil || !w.Enabled || unsupported(w) != "" {
			continue
		}
		var mine []*Part
		for i := range w.Parts {
			if c := &w.Parts[i]; c.Kind == "event" && c.Type == hook.AgentIdle && idleSpan(c) > 0 {
				mine = append(mine, c)
			}
		}
		if len(mine) > 0 {
			rows, entries = append(rows, row), append(entries, mine)
		}
	}
	return rows, entries
}

// trackIdle follows the agent events that start and end a rest.
func (e *Engine) trackIdle(ev hook.Event) {
	if e.Timers == nil || ev.AgentID == 0 {
		return
	}
	switch ev.Kind {
	case hook.AgentStarted, hook.AgentTerminated:
		if _, err := e.Timers.CancelPrefix(idleTimer, fmt.Sprintf("%s/%d/", ev.WorkspaceID, ev.AgentID)); err != nil {
			slog.Warn("workflow: cancel idle timers", "err", err)
		}
	case hook.AgentTurnEnded:
		if o, _ := ev.Data["outcome"].(string); resting(o) {
			e.restFrom(ev.WorkspaceID, ev.AgentID, ev.At, ev)
		}
	}
}

// restFrom sets the idle timers of one agent that has rested since `since`.
// ev, when given, is the event that says so (to read the entry's project).
func (e *Engine) restFrom(ws string, agentID int64, since time.Time, ev hook.Event) {
	rows, entries := e.idleEntries(ws)
	if len(rows) == 0 {
		return
	}
	if ev.AgentID == 0 && e.hooks != nil && e.Lookup.Agent != nil {
		if a, err := e.Lookup.Agent(ws, agentID); err == nil {
			ev = e.hooks.EventFor(a, hook.AgentIdle, nil)
		}
	}
	view, _, _ := e.Lookup.view(ev)
	for i, row := range rows {
		for _, c := range entries[i] {
			if !paramsMatch(c.Data, view) {
				continue
			}
			payload, _ := json.Marshal(idlePayload{Workspace: ws, Agent: agentID, Workflow: row.Slug, Entry: c.ID})
			if err := e.Timers.Schedule(timer.Timer{WorkspaceID: ws, Kind: idleTimer, Key: idleKey(ws, agentID, row.Slug, c.ID), Due: since.Add(idleSpan(c)), Payload: payload}); err != nil {
				slog.Warn("workflow: schedule idle timer", "err", err)
			}
		}
	}
}

// catchUpIdle sets the idle timers again for every agent that rests already,
// counting from its last activity: it runs when a workflow is saved or
// switched, so a new `idle_for`, a workflow turned off or a new one all take
// effect, and a workflow switched on counts rests that began before it.
func (e *Engine) catchUpIdle(ws string) {
	if e.Timers == nil {
		return
	}
	if _, err := e.Timers.CancelPrefix(idleTimer, ws+"/"); err != nil {
		slog.Warn("workflow: cancel idle timers", "err", err)
		return
	}
	if rows, _ := e.idleEntries(ws); len(rows) == 0 {
		return
	}
	list, err := e.db.Query(`SELECT id FROM agents WHERE workspace_id = ? AND status IN (?, ?, ?) ORDER BY id`, ws, agent.StatusComplete, agent.StatusPaused, agent.StatusIdle)
	if err != nil {
		slog.Warn("workflow: list resting agents", "err", err)
		return
	}
	var ids []int64
	for list.Next() {
		var id int64
		if list.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	list.Close()
	for _, id := range ids {
		since := e.Now()
		var at string
		if err := e.db.QueryRow(`SELECT at FROM events WHERE workspace_id = ? AND agent_id = ? ORDER BY seq DESC LIMIT 1`, ws, id).Scan(&at); err == nil {
			if t, perr := time.Parse(time.RFC3339Nano, at); perr == nil {
				since = t
			}
		}
		e.restFrom(ws, id, since, hook.Event{})
	}
}

// fireIdle: the timer of one entry came due for one agent.
func (e *Engine) fireIdle(p idlePayload) {
	if e.Lookup.Agent == nil || e.hooks == nil {
		return
	}
	a, err := e.Lookup.Agent(p.Workspace, p.Agent)
	if err != nil || !resting(a.Status) {
		return // gone, or at work again (its timer was cancelled, or this is a late repeat)
	}
	row, err := getRowBySlug(e.db, p.Workspace, p.Workflow)
	if err != nil || !row.Enabled {
		return
	}
	w := e.workflowOf(row.Hash, row.Text)
	if w == nil || !w.Enabled || unsupported(w) != "" {
		return
	}
	var entry *Part
	for i := range w.Parts {
		if c := &w.Parts[i]; c.Kind == "event" && c.Type == hook.AgentIdle && c.ID == p.Entry && idleSpan(c) > 0 {
			entry = c
		}
	}
	if entry == nil {
		return
	}
	ev := e.hooks.EventFor(a, hook.AgentIdle, map[string]any{"after": int(idleSpan(entry).Seconds())})
	e.hooks.RecordEvent(ev)
	e.dispatchEvent(ev, func(r Row, c *Part) bool { return r.ID == row.ID && c.ID == entry.ID })
}
