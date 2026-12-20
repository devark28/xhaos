package hook

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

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
func clip(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	if len(b) > eventFieldLimit {
		return fmt.Sprintf(`{"clipped":%d}`, len(b))
	}
	return string(b)
}

// logEvent stores ev when its workspace keeps the event log, and trims the
// log to the cap.
func logEvent(db *sql.DB, ev Event) {
	if !eventLogOn(db, ev.WorkspaceID) {
		return
	}
	data := ""
	if len(ev.Data) > 0 {
		data = clip(ev.Data)
	}
	if _, err := db.Exec(`INSERT INTO hook_events (workspace_id, event_id, kind, at, agent_id, project_id, data, paths) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.WorkspaceID, ev.ID, ev.Kind, sqlitedb.Stamp(ev.At), ev.AgentID, ev.ProjectID, data, clip(ev.Paths)); err != nil {
		slog.Warn("hook: store event", "err", err)
		return
	}
	if _, err := db.Exec(`DELETE FROM hook_events WHERE workspace_id = ? AND id <= COALESCE((SELECT id FROM hook_events WHERE workspace_id = ? ORDER BY id DESC LIMIT 1 OFFSET ?), 0)`,
		ev.WorkspaceID, ev.WorkspaceID, EventLogCap); err != nil {
		slog.Warn("hook: trim event log", "err", err)
	}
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

// EventsRequest asks for the stored events.
type EventsRequest struct {
	WorkspaceID string `json:"workspaceId"`
	// Kind, when set, shows only that kind; AgentID only that agent.
	Kind    string `json:"kind,omitempty"`
	AgentID int64  `json:"agentId,omitempty"`
	Limit   int    `json:"limit,omitempty"` // 0: 200
}

// EventList is the stored events, newest first.
type EventList struct {
	Keeping bool          `json:"keeping"`
	Cap     int           `json:"cap"`
	Total   int           `json:"total"`
	Events  []LoggedEvent `json:"events"`
}

// Events returns the stored events, newest first.
func (s *Service) Events(req EventsRequest) (EventList, error) {
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return EventList{}, err
	}
	out := EventList{Keeping: eventLogOn(s.db, req.WorkspaceID), Cap: EventLogCap, Events: []LoggedEvent{}}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM hook_events WHERE workspace_id = ?`, req.WorkspaceID).Scan(&out.Total); err != nil {
		return out, err
	}
	limit := req.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT id, event_id, kind, at, agent_id, project_id, data, paths FROM hook_events
		WHERE workspace_id = ? AND (? = '' OR kind = ?) AND (? = 0 OR agent_id = ?) ORDER BY id DESC LIMIT ?`,
		req.WorkspaceID, req.Kind, req.Kind, req.AgentID, req.AgentID, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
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
	return out, rows.Err()
}

// ClearEvents deletes the stored events of the workspace.
func (s *Service) ClearEvents(workspaceID string) error {
	if _, err := workspace.Get(s.db, workspaceID); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM hook_events WHERE workspace_id = ?`, workspaceID)
	return err
}
