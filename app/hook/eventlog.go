package hook

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

// The event log is a developer tool: with Settings → Developer → "Keep event
// log" on, every Event the engine emits is stored, whether or not a hook
// matches it, so what the engine saw (and what a workflow would see) can be
// read back. Off (the default), nothing is stored beyond the run log.
//
// It is per workspace, and capped: only the newest EventLogCap events of a
// workspace are kept. Turning it off stops recording but keeps what is
// there until the owner clears it.
const eventFieldLimit = 8 << 10 // bounds the stored data and paths of one event (bytes)

// EventLogCap is how many events a workspace's log keeps (tests lower it).
var EventLogCap = 2000

// LoggedEvent is one stored event, as the developer view shows it.
type LoggedEvent struct {
	ID          int64          `json:"id"`
	WorkspaceID string         `json:"workspaceId"`
	EventID     string         `json:"eventId"`
	Kind        string         `json:"kind"`
	At          time.Time      `json:"at"`
	AgentID     int64          `json:"agentId,omitempty"`
	ProjectID   int64          `json:"projectId,omitempty"`
	Data        map[string]any `json:"data,omitempty"`
	Paths       *Paths         `json:"paths,omitempty"`
}

func eventLogOn(q sqlitedb.Querier, ws string) bool {
	var on int
	if err := q.QueryRow(`SELECT event_log FROM hook_settings WHERE workspace_id = ?`, ws).Scan(&on); err != nil {
		return false
	}
	return on != 0
}

// clip returns the JSON of v, or a short note when it is larger than the limit.
func clip(v any) string { return clipTo(v, eventFieldLimit) }

func clipTo(v any, limit int) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	if len(b) > limit {
		return fmt.Sprintf(`{"clipped":%d}`, len(b))
	}
	return string(b)
}

// logEvent stores ev when its workspace keeps the event log, and trims the
// log to the cap. It returns the stored id (0: nothing stored).
func logEvent(db *sql.DB, ev Event) int64 {
	if !eventLogOn(db, ev.WorkspaceID) {
		return 0
	}
	return storeEvent(db, ev, eventFieldLimit)
}

// storeEvent writes ev whether or not the workspace keeps the log, keeping
// at most limit bytes of its data.
func storeEvent(db *sql.DB, ev Event, limit int) int64 {
	data := ""
	if len(ev.Data) > 0 {
		data = clipTo(ev.Data, limit)
	}
	res, err := db.Exec(`INSERT INTO hook_events (workspace_id, event_id, kind, at, agent_id, project_id, data, paths) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.WorkspaceID, ev.ID, ev.Kind, sqlitedb.Stamp(ev.At), ev.AgentID, ev.ProjectID, data, clip(ev.Paths))
	if err != nil {
		slog.Warn("hook: store event", "err", err)
		return 0
	}
	id, _ := res.LastInsertId()
	if _, err := db.Exec(`DELETE FROM hook_events WHERE workspace_id = ? AND id <= COALESCE((SELECT id FROM hook_events WHERE workspace_id = ? ORDER BY id DESC LIMIT 1 OFFSET ?), 0)`,
		ev.WorkspaceID, ev.WorkspaceID, EventLogCap); err != nil {
		slog.Warn("hook: trim event log", "err", err)
	}
	return id
}

// EventLogRequest turns the event log on or off for a workspace.
type EventLogRequest struct {
	WorkspaceID string `json:"workspaceId"`
	On          bool   `json:"on"`
}

// SetEventLog switches the developer event log.
func (s *Service) SetEventLog(req EventLogRequest) (Settings, error) {
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return Settings{}, err
	}
	on := 0
	if req.On {
		on = 1
	}
	if _, err := s.db.Exec(`INSERT INTO hook_settings (workspace_id, caches, event_log) VALUES (?, '', ?)
		ON CONFLICT (workspace_id) DO UPDATE SET event_log = excluded.event_log`, req.WorkspaceID, on); err != nil {
		return Settings{}, err
	}
	return settingsOf(s.db, req.WorkspaceID)
}

// EventsRequest asks for a page of the stored events, newest first.
type EventsRequest struct {
	WorkspaceID string `json:"workspaceId"`
	// Kind, when set, shows only that kind; AgentID only that agent.
	Kind    string `json:"kind,omitempty"`
	AgentID int64  `json:"agentId,omitempty"`
	// BeforeID, when set, returns only events older than that id: the next
	// page is the one after the last id of this. AfterID, when set, returns
	// only newer ones (what arrived since the page was read).
	BeforeID int64 `json:"beforeId,omitempty"`
	AfterID  int64 `json:"afterId,omitempty"`
	Limit    int   `json:"limit,omitempty"` // 0: DefaultEventsPage
}

// DefaultEventsPage is how many events a page holds; MaxEventsPage the most one may.
const (
	DefaultEventsPage = 20
	MaxEventsPage     = 100
)

// EventList is a page of the stored events, newest first.
type EventList struct {
	Keeping bool `json:"keeping"`
	Cap     int  `json:"cap"`
	Total   int  `json:"total"`    // every stored event of the workspace
	Matches int  `json:"matching"` // those that pass Kind and AgentID
	// More: older events pass the filter beyond this page (ask again with
	// BeforeID set to the last id).
	More   bool          `json:"more"`
	Events []LoggedEvent `json:"events"`
	// Kinds and Agents are what the filter can choose from: the kinds and
	// agents that have events in the log.
	Kinds  []string `json:"kinds"`
	Agents []int64  `json:"agents"`
}

// Events returns a page of the stored events, newest first.
func (s *Service) Events(req EventsRequest) (EventList, error) {
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return EventList{}, err
	}
	out := EventList{Keeping: eventLogOn(s.db, req.WorkspaceID), Cap: EventLogCap, Events: []LoggedEvent{}, Kinds: []string{}, Agents: []int64{}}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM hook_events WHERE workspace_id = ?`, req.WorkspaceID).Scan(&out.Total); err != nil {
		return out, err
	}
	const match = `workspace_id = ? AND (? = '' OR kind = ?) AND (? = 0 OR agent_id = ?)`
	args := []any{req.WorkspaceID, req.Kind, req.Kind, req.AgentID, req.AgentID}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM hook_events WHERE `+match, args...).Scan(&out.Matches); err != nil {
		return out, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultEventsPage
	}
	limit = min(limit, MaxEventsPage)
	rows, err := s.db.Query(`SELECT id, event_id, kind, at, agent_id, project_id, data, paths FROM hook_events
		WHERE `+match+` AND (? = 0 OR id < ?) AND (? = 0 OR id > ?) ORDER BY id DESC LIMIT ?`,
		append(args, req.BeforeID, req.BeforeID, req.AfterID, req.AfterID, limit+1)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Events) == limit {
			out.More = true
			break
		}
		e := LoggedEvent{WorkspaceID: req.WorkspaceID}
		var at, data, paths string
		if err := rows.Scan(&e.ID, &e.EventID, &e.Kind, &at, &e.AgentID, &e.ProjectID, &data, &paths); err != nil {
			return out, err
		}
		e.At = sqlitedb.ParseStamp(at)
		if data != "" {
			json.Unmarshal([]byte(data), &e.Data)
		}
		var p Paths
		if paths != "" && json.Unmarshal([]byte(paths), &p) == nil && (len(p.Worktrees) > 0 || len(p.Touched) > 0) {
			e.Paths = &p
		}
		out.Events = append(out.Events, e)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	if err := s.facets(req.WorkspaceID, &out); err != nil {
		return out, err
	}
	return out, nil
}

// facets fills what the filter offers.
func (s *Service) facets(ws string, out *EventList) error {
	ks, err := s.db.Query(`SELECT DISTINCT kind FROM hook_events WHERE workspace_id = ? ORDER BY kind`, ws)
	if err != nil {
		return err
	}
	defer ks.Close()
	for ks.Next() {
		var k string
		if err := ks.Scan(&k); err != nil {
			return err
		}
		out.Kinds = append(out.Kinds, k)
	}
	ag, err := s.db.Query(`SELECT DISTINCT agent_id FROM hook_events WHERE workspace_id = ? AND agent_id <> 0 ORDER BY agent_id DESC LIMIT 100`, ws)
	if err != nil {
		return err
	}
	defer ag.Close()
	for ag.Next() {
		var id int64
		if err := ag.Scan(&id); err != nil {
			return err
		}
		out.Agents = append(out.Agents, id)
	}
	return nil
}

// ClearEvents deletes the stored events of the workspace.
func (s *Service) ClearEvents(workspaceID string) error {
	if _, err := workspace.Get(s.db, workspaceID); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM hook_events WHERE workspace_id = ?`, workspaceID)
	return err
}

// RecordEvent writes an event to the event log (when the workspace keeps it)
// without delivering it to anyone: a workflow's held workflow.wake event, for
// instance, is written when it is scheduled and again when it fires or is
// cancelled.
func (e *Engine) RecordEvent(ev Event) {
	if ev.ID == "" {
		ev.ID = newID()
	}
	if ev.At.IsZero() {
		ev.At = e.Now()
	}
	if id := logEvent(e.db, ev); id != 0 && e.Live != nil {
		e.Live(Notice{WorkspaceID: ev.WorkspaceID, Kind: NoticeEvents, ID: id})
	}
}

// CustomEventFieldLimit bounds the stored data of a custom event: its payload
// (workflow.MaxEmitBytes) and what the engine adds to it.
const CustomEventFieldLimit = 24 << 10

// RecordAlways writes an event to the event log even when the workspace does
// not keep it, and tells the page. A custom event is one someone chose to
// emit, and "if nobody listens, the event stays in the log" (docs 4.4). It
// fills in the id and the time, and returns the event.
func (e *Engine) RecordAlways(ev Event) Event {
	if ev.ID == "" {
		ev.ID = newID()
	}
	if ev.At.IsZero() {
		ev.At = e.Now()
	}
	if id := storeEvent(e.db, ev, CustomEventFieldLimit); id != 0 && e.Live != nil {
		e.Live(Notice{WorkspaceID: ev.WorkspaceID, Kind: NoticeEvents, ID: id})
	}
	return ev
}

// EventFor makes the event of one agent, as the engine does for its own
// (title, parent, project, the paths it recorded), without delivering it.
func (e *Engine) EventFor(a agent.Agent, kind string, data map[string]any) Event {
	return e.build(a, kind, data)
}

// EventsSince returns the logged events of one kind at or after a time, oldest
// first, for a workflow that restarted while it waited. Nothing when the
// workspace does not keep the log.
func (e *Engine) EventsSince(ws, kind string, since time.Time) []Event {
	rows, err := e.db.Query(`SELECT event_id, kind, at, agent_id, project_id, data FROM hook_events WHERE workspace_id = ? AND kind = ? AND at >= ? ORDER BY id`, ws, kind, sqlitedb.Stamp(since))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var ev Event
		var at, data string
		if rows.Scan(&ev.ID, &ev.Kind, &at, &ev.AgentID, &ev.ProjectID, &data) != nil {
			continue
		}
		ev.WorkspaceID, ev.At = ws, sqlitedb.ParseStamp(at)
		_ = json.Unmarshal([]byte(data), &ev.Data)
		if ev.AgentID != 0 && e.agents != nil {
			if a, err := e.agents.Get(ws, ev.AgentID); err == nil {
				ev.ParentID, ev.AgentTitle = a.ParentID, a.Title
			}
		}
		out = append(out, ev)
	}
	return out
}
