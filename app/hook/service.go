package hook

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

// Service is the hooks API for the page: list, add, change, turn on and off,
// and read the log. Only the owner reaches it (it is bound to the page, not
// given to agents), which is what makes "the owner approved this command"
// mean something.
type Service struct {
	db     *sql.DB
	engine *Engine
}

// NewService returns the API; engine is told about hooks that need timers.
func NewService(db *sql.DB, engine *Engine) *Service { return &Service{db: db, engine: engine} }

// Overview is everything the settings section shows.
type Overview struct {
	Hooks    []Hook      `json:"hooks"`
	Kinds    []KindInfo  `json:"kinds"`
	Settings Settings    `json:"settings"`
	Defaults []CachePath `json:"defaultCaches"`
}

// Hooks returns the workspace's hooks, the events they can use, and its cache list.
func (s *Service) Hooks(workspaceID string) (Overview, error) {
	if _, err := workspace.Get(s.db, workspaceID); err != nil {
		return Overview{}, err
	}
	hooks, err := listHooks(s.db, `workspace_id = ?`, workspaceID)
	if err != nil {
		return Overview{}, err
	}
	set, err := settingsOf(s.db, workspaceID)
	if err != nil {
		return Overview{}, err
	}
	return Overview{Hooks: hooks, Kinds: Kinds, Settings: set, Defaults: DefaultCaches}, nil
}

// SaveRequest adds a hook (ID 0) or changes one.
type SaveRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ID          int64  `json:"id,omitempty"`
	ProjectID   int64  `json:"projectId"`
	Name        string `json:"name"`
	Event       string `json:"event"`
	AfterSecs   int64  `json:"afterSecs,omitempty"`
	Action      string `json:"action"`
	Command     string `json:"command,omitempty"`
	// Enabled is the wanted switch. A command hook is always saved off when
	// its command is new or changed: the owner turns it on with SetEnabled,
	// which is where the command is approved.
	Enabled bool `json:"enabled"`
}

const (
	minAfter   = 60                 // a minute
	maxAfter   = 365 * 24 * 60 * 60 // a year
	maxCommand = 4000
)

func (s *Service) validate(req SaveRequest) (SaveRequest, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Command = strings.TrimSpace(req.Command)
	info, ok := kindInfo(req.Event)
	if !ok {
		return req, fmt.Errorf("%w: unknown event %q", apperr.Invalid, req.Event)
	}
	switch {
	case info.Delay && (req.AfterSecs < minAfter || req.AfterSecs > maxAfter):
		return req, fmt.Errorf("%w: choose a delay between a minute and a year", apperr.Invalid)
	case !info.Delay:
		req.AfterSecs = 0
	}
	switch req.Action {
	case ActionCleanCaches:
		req.Command = ""
	case ActionCommand:
		if req.Command == "" {
			return req, fmt.Errorf("%w: give the command to run", apperr.Invalid)
		}
		if len(req.Command) > maxCommand {
			return req, fmt.Errorf("%w: the command is too long", apperr.Invalid)
		}
	default:
		return req, fmt.Errorf("%w: unknown action %q", apperr.Invalid, req.Action)
	}
	if req.ProjectID != 0 {
		if _, err := project.Get(s.db, req.WorkspaceID, req.ProjectID); err != nil {
			return req, err
		}
	}
	if req.Name == "" {
		req.Name = defaultName(req, info)
	}
	return req, nil
}

func defaultName(req SaveRequest, info KindInfo) string {
	what := "Clean build caches"
	if req.Action == ActionCommand {
		what = "Run a command"
	}
	when := strings.ToLower(info.Label)
	if info.Delay {
		when += " (" + FormatAfter(req.AfterSecs) + ")"
	}
	return what + ": " + when
}

// FormatAfter writes a delay in seconds as "24 h", "30 min", "2 d".
func FormatAfter(secs int64) string {
	plural := func(n int64, unit string) string {
		if n == 1 {
			return fmt.Sprintf("1 %s", unit)
		}
		return fmt.Sprintf("%d %ss", n, unit)
	}
	switch {
	case secs%86400 == 0:
		return plural(secs/86400, "day")
	case secs%3600 == 0:
		return plural(secs/3600, "hour")
	default:
		return plural(secs/60, "minute")
	}
}

// Save adds or changes a hook and returns it.
func (s *Service) Save(req SaveRequest) (Hook, error) {
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return Hook{}, err
	}
	req, err := s.validate(req)
	if err != nil {
		return Hook{}, err
	}
	var id int64
	if req.ID == 0 {
		if req.Action == ActionCommand {
			req.Enabled = false // a new command is not approved yet
		}
		res, err := s.db.Exec(`INSERT INTO hooks (workspace_id, project_id, name, event, after_secs, action, command, enabled, approved_hash, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, req.WorkspaceID, req.ProjectID, req.Name, req.Event, req.AfterSecs, req.Action, req.Command, b2i(req.Enabled), "", sqlitedb.Stamp(time.Now()))
		if err != nil {
			return Hook{}, err
		}
		id, _ = res.LastInsertId()
	} else {
		old, err := getHook(s.db, req.WorkspaceID, req.ID)
		if err != nil {
			return Hook{}, err
		}
		id = old.ID
		// The approval belongs to the exact command: keep it only while the
		// command is the same. A changed command is off and unapproved until
		// the owner turns it on (SetEnabled), as is one that stops being a
		// command.
		var hash string
		_ = s.db.QueryRow(`SELECT approved_hash FROM hooks WHERE id = ?`, id).Scan(&hash)
		if req.Action != ActionCommand || hash != hashCommand(req.Command) {
			hash = ""
		}
		if req.Action == ActionCommand && hash == "" {
			req.Enabled = false
		}
		if _, err := s.db.Exec(`UPDATE hooks SET project_id = ?, name = ?, event = ?, after_secs = ?, action = ?, command = ?, enabled = ?, approved_hash = ? WHERE id = ?`,
			req.ProjectID, req.Name, req.Event, req.AfterSecs, req.Action, req.Command, b2i(req.Enabled), hash, id); err != nil {
			return Hook{}, err
		}
		s.forget(old)
	}
	h, err := getHook(s.db, req.WorkspaceID, id)
	if err != nil {
		return h, err
	}
	s.catchUp(h)
	return h, nil
}

func (s *Service) forget(h Hook) {
	if s.engine != nil && h.Event == AgentIdle {
		s.engine.ForgetIdle(h.WorkspaceID, h.ID)
	}
}

func (s *Service) catchUp(h Hook) {
	if s.engine != nil {
		_ = s.engine.CatchUp(h)
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// EnableRequest turns a hook on or off.
type EnableRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ID          int64  `json:"id"`
	Enabled     bool   `json:"enabled"`
	// Approve: with Enabled, the owner approves the command as it is now.
	Approve bool `json:"approve,omitempty"`
}

// SetEnabled turns a hook on or off. Turning a command hook on needs its
// command approved, here or earlier.
func (s *Service) SetEnabled(req EnableRequest) (Hook, error) {
	h, err := getHook(s.db, req.WorkspaceID, req.ID)
	if err != nil {
		return h, err
	}
	if req.Enabled && h.Action == ActionCommand && !h.Approved && !req.Approve {
		return h, fmt.Errorf("%w: approve the command to turn this hook on", apperr.Invalid)
	}
	if req.Enabled && h.Action == ActionCommand && req.Approve {
		if _, err := s.db.Exec(`UPDATE hooks SET approved_hash = ? WHERE id = ?`, hashCommand(h.Command), h.ID); err != nil {
			return h, err
		}
	}
	if _, err := s.db.Exec(`UPDATE hooks SET enabled = ? WHERE id = ?`, b2i(req.Enabled), h.ID); err != nil {
		return h, err
	}
	if !req.Enabled {
		s.forget(h)
	}
	h, err = getHook(s.db, req.WorkspaceID, req.ID)
	if err == nil {
		s.catchUp(h)
	}
	return h, err
}

// DeleteRequest names a hook.
type DeleteRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ID          int64  `json:"id"`
}

// Delete removes a hook (its log lines stay).
func (s *Service) Delete(req DeleteRequest) error {
	h, err := getHook(s.db, req.WorkspaceID, req.ID)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM hooks WHERE id = ?`, h.ID); err != nil {
		return err
	}
	s.forget(h)
	return nil
}

// PresetRequest adds the suggested cache-cleaning hooks.
type PresetRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ProjectID   int64  `json:"projectId"` // 0: every project
	// IdleHours is how long a completed agent rests before its caches go
	// (0: 24).
	IdleHours int64 `json:"idleHours,omitempty"`
}

// AddCachePreset adds the two hooks that keep build caches from piling up:
// clean when an agent is terminated, and when an agent has been idle for a
// while. It does not clean when an agent merely completes, because the owner
// often sends a completed agent a follow-up. Hooks of the preset that already
// exist are left as they are.
func (s *Service) AddCachePreset(req PresetRequest) ([]Hook, error) {
	hours := req.IdleHours
	if hours == 0 {
		hours = 24
	}
	existing, err := listHooks(s.db, `workspace_id = ? AND action = ? AND project_id = ?`, req.WorkspaceID, ActionCleanCaches, req.ProjectID)
	if err != nil {
		return nil, err
	}
	var added []Hook
	for _, want := range []SaveRequest{
		{Event: AgentTerminated, Name: "Clean build caches when an agent is terminated"},
		{Event: AgentIdle, AfterSecs: hours * 3600, Name: fmt.Sprintf("Clean build caches after an agent has been idle for %s", FormatAfter(hours*3600))},
	} {
		dup := false
		for _, h := range existing {
			dup = dup || h.Event == want.Event
		}
		if dup {
			continue
		}
		want.WorkspaceID, want.ProjectID, want.Action, want.Enabled = req.WorkspaceID, req.ProjectID, ActionCleanCaches, true
		h, err := s.Save(want)
		if err != nil {
			return added, err
		}
		added = append(added, h)
	}
	return added, nil
}

// RunsRequest asks for the log.
type RunsRequest struct {
	WorkspaceID string `json:"workspaceId"`
	Limit       int    `json:"limit,omitempty"` // 0: 100
}

// RunLog is the log and what it adds up to.
type RunLog struct {
	Runs []Run `json:"runs"`
	// BytesFreed is the total the logged runs freed.
	BytesFreed int64 `json:"bytesFreed"`
}

// Runs returns the latest runs, newest first.
func (s *Service) Runs(req RunsRequest) (RunLog, error) {
	limit := req.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out := RunLog{Runs: []Run{}}
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(bytes_freed), 0) FROM hook_runs WHERE workspace_id = ?`, req.WorkspaceID).Scan(&out.BytesFreed); err != nil {
		return out, err
	}
	rows, err := s.db.Query(`SELECT id, workspace_id, hook_id, hook_name, event, agent_id, project_id, action, status, message, bytes_freed, at, millis
		FROM hook_runs WHERE workspace_id = ? ORDER BY id DESC LIMIT ?`, req.WorkspaceID, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Run
		var at string
		if err := rows.Scan(&r.ID, &r.WorkspaceID, &r.HookID, &r.HookName, &r.Event, &r.AgentID, &r.ProjectID, &r.Action, &r.Status, &r.Message, &r.BytesFreed, &at, &r.Millis); err != nil {
			return out, err
		}
		r.At = sqlitedb.ParseStamp(at)
		out.Runs = append(out.Runs, r)
	}
	return out, rows.Err()
}

// CachesRequest sets the cache folders the cleaner may remove.
type CachesRequest struct {
	WorkspaceID string      `json:"workspaceId"`
	Caches      []CachePath `json:"caches"`
}

// SetCaches replaces the list of cache folders (empty: back to the defaults).
func (s *Service) SetCaches(req CachesRequest) (Settings, error) {
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return Settings{}, err
	}
	clean := []CachePath{}
	for _, c := range req.Caches {
		p, err := cleanCachePath(c.Path)
		if err != nil {
			return Settings{}, err
		}
		r := strings.TrimSpace(c.Requires)
		if r != "" {
			if r, err = cleanCachePath(r); err != nil {
				return Settings{}, err
			}
		}
		clean = append(clean, CachePath{Path: p, Requires: r})
	}
	raw := ""
	if len(clean) > 0 {
		b, _ := json.Marshal(clean)
		raw = string(b)
	}
	if _, err := s.db.Exec(`INSERT INTO hook_settings (workspace_id, caches) VALUES (?, ?)
		ON CONFLICT (workspace_id) DO UPDATE SET caches = excluded.caches`, req.WorkspaceID, raw); err != nil {
		return Settings{}, err
	}
	return settingsOf(s.db, req.WorkspaceID)
}

// cleanCachePath checks a folder name from the owner: relative, inside the
// worktree, and not the repository's own data.
func cleanCachePath(p string) (string, error) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w: %q is absolute; give a folder name inside a worktree", apperr.Invalid, p)
	}
	p = strings.TrimSuffix(p, "/")
	if p == "" || strings.HasPrefix(p, "~") || strings.Contains(p, "..") || strings.ContainsAny(p, "*?[]{}$`\n") {
		return "", fmt.Errorf("%w: %q is not a folder name inside a worktree", apperr.Invalid, p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".git" || part == "src" {
			return "", fmt.Errorf("%w: %q cannot be cleaned", apperr.Invalid, p)
		}
	}
	return p, nil
}
