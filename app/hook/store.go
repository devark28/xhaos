package hook

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// Actions a hook can run.
const (
	ActionCommand     = "command"
	ActionCleanCaches = "clean_caches"
)

// Run statuses.
const (
	RunOK      = "ok"
	RunFailed  = "failed"
	RunSkipped = "skipped" // nothing to do, or not allowed to run (see Message)
	RunBlocked = "blocked" // a command hook's script changed since the owner approved it
)

// Hook says: when Event happens (in Project, or anywhere in the workspace),
// run Action.
type Hook struct {
	ID          int64  `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	// ProjectID limits the hook to one project's agents; 0: every project.
	ProjectID int64  `json:"projectId"`
	Name      string `json:"name"`
	Event     string `json:"event"`
	// AfterSecs is the delay of a timer event (agent.idle): the hook runs
	// when the agent has rested that long.
	AfterSecs int64  `json:"afterSecs,omitempty"`
	Action    string `json:"action"`
	Command   string `json:"command,omitempty"`
	Enabled   bool   `json:"enabled"`
	// Approved: the owner approved this very command (a command hook never
	// runs otherwise, and its Enabled is false until then). Changing the
	// command clears it and turns the hook off.
	Approved bool `json:"approved"`
	// Scripts are the files in the project that the command names as scripts
	// (see scripts.go): approving the command approves their content too.
	// Changed lists those that differ from what was approved; the hook does
	// not run (and switches itself off) until it is approved again.
	Scripts   []string  `json:"scripts,omitempty"`
	Changed   []string  `json:"changed,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Run is one line of the log: a hook ran for an event.
type Run struct {
	ID          int64     `json:"id"`
	WorkspaceID string    `json:"workspaceId"`
	HookID      int64     `json:"hookId"`
	HookName    string    `json:"hookName"`
	Event       string    `json:"event"`
	AgentID     int64     `json:"agentId,omitempty"`
	ProjectID   int64     `json:"projectId,omitempty"`
	Action      string    `json:"action"`
	Status      string    `json:"status"`
	Message     string    `json:"message"`
	BytesFreed  int64     `json:"bytesFreed"`
	At          time.Time `json:"at"`
	Millis      int64     `json:"millis"`
}

// CachePath is a build cache folder, relative to a worktree (or a folder in
// it). Requires, when set, names a file that must sit beside it: "target"
// is Cargo's only where there is a Cargo.toml.
type CachePath struct {
	Path     string `json:"path"`
	Requires string `json:"requires,omitempty"`
}

// DefaultCaches are the cache folders cleaned unless the owner changes the list.
var DefaultCaches = []CachePath{
	{Path: "target", Requires: "Cargo.toml"},
	{Path: "node_modules/.cache"},
	{Path: ".next/cache"},
	{Path: ".turbo"},
	{Path: ".parcel-cache"},
}

// Settings are a workspace's hook settings.
type Settings struct {
	WorkspaceID string      `json:"workspaceId"`
	Caches      []CachePath `json:"caches"`
	// KeepEventLog: every emitted event is stored (Settings → Developer, see
	// eventlog.go). Off: only the run log is kept.
	KeepEventLog bool `json:"keepEventLog"`
	// ShareBuildCaches: every command in every project of the workspace gets
	// the BuildCaches variables, so a project's worktrees share one cache
	// per tool. On, always, unless the owner turns it off (Build caches →
	// Advanced), which is for debugging.
	ShareBuildCaches bool `json:"shareBuildCaches"`
	// BuildCaches are the variables (see DefaultBuildCaches).
	BuildCaches []BuildCache `json:"buildCaches"`
	// BuildCapGB is the most a project's shared build caches may hold in all,
	// in GB: a cleanup that finds more removes the oldest folders. 0: no cap.
	BuildCapGB int `json:"buildCapGB"`
}

// DefaultBuildCapGB is the cap of a project's shared build caches until the owner changes it.
const DefaultBuildCapGB = 20

const schema = `
CREATE TABLE IF NOT EXISTS hooks (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id  TEXT NOT NULL REFERENCES workspaces(id),
	project_id    INTEGER NOT NULL DEFAULT 0,
	name          TEXT NOT NULL,
	event         TEXT NOT NULL,
	after_secs    INTEGER NOT NULL DEFAULT 0,
	action        TEXT NOT NULL,
	command       TEXT NOT NULL DEFAULT '',
	enabled       INTEGER NOT NULL DEFAULT 1,
	approved_hash TEXT NOT NULL DEFAULT '',
	approved_files TEXT NOT NULL DEFAULT '',
	created_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS hooks_by_event ON hooks (workspace_id, event);
CREATE TABLE IF NOT EXISTS hook_runs (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id TEXT NOT NULL,
	hook_id      INTEGER NOT NULL,
	hook_name    TEXT NOT NULL,
	event        TEXT NOT NULL,
	agent_id     INTEGER NOT NULL DEFAULT 0,
	project_id   INTEGER NOT NULL DEFAULT 0,
	action       TEXT NOT NULL,
	status       TEXT NOT NULL,
	message      TEXT NOT NULL DEFAULT '',
	bytes_freed  INTEGER NOT NULL DEFAULT 0,
	at           TEXT NOT NULL,
	millis       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS hook_runs_by_workspace ON hook_runs (workspace_id, id);
CREATE TABLE IF NOT EXISTS agent_paths (
	workspace_id TEXT NOT NULL,
	agent_id     INTEGER NOT NULL,
	kind         TEXT NOT NULL,
	path         TEXT NOT NULL,
	at           TEXT NOT NULL,
	PRIMARY KEY (workspace_id, agent_id, kind, path)
);
CREATE INDEX IF NOT EXISTS agent_paths_by_path ON agent_paths (workspace_id, kind, path);
CREATE TABLE IF NOT EXISTS hook_settings (
	workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id),
	caches       TEXT NOT NULL DEFAULT '',
	event_log    INTEGER NOT NULL DEFAULT 0,
	share_target INTEGER NOT NULL DEFAULT 1,
	target_cap_gb INTEGER NOT NULL DEFAULT 20,
	build_caches TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS hook_events (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id TEXT NOT NULL,
	event_id     TEXT NOT NULL,
	kind         TEXT NOT NULL,
	at           TEXT NOT NULL,
	agent_id     INTEGER NOT NULL DEFAULT 0,
	project_id   INTEGER NOT NULL DEFAULT 0,
	data         TEXT NOT NULL DEFAULT '',
	paths        TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS hook_events_by_workspace ON hook_events (workspace_id, id);`

// Migrate creates the tables. Workspaces must exist.
func Migrate(db *sql.DB) error {
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	// hook_settings from an earlier build of this branch has no event_log.
	if _, err := db.Exec(`ALTER TABLE hook_settings ADD COLUMN event_log INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	// share_target and target_cap_gb began as Rust-only settings: they are now
	// the sharing switch and the cap of every build cache (the columns keep
	// their names), so a workspace that had sharing on has it on with the
	// default list (build_caches '' = the defaults), and one that turned it
	// off keeps it off.
	for _, col := range []string{`share_target INTEGER NOT NULL DEFAULT 1`, `target_cap_gb INTEGER NOT NULL DEFAULT 20`, `build_caches TEXT NOT NULL DEFAULT ''`} {
		if _, err := db.Exec(`ALTER TABLE hook_settings ADD COLUMN ` + col); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	// hooks from an earlier build of this branch have no approved_files.
	if _, err := db.Exec(`ALTER TABLE hooks ADD COLUMN approved_files TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return nil
}

// Path kinds in agent_paths.
const (
	kindWorktree = "worktree"
	kindTouched  = "touched"
)

// maxTouched bounds the files remembered per agent, so a long task does not
// grow the table without end.
const maxTouched = 500

func hashCommand(c string) string {
	sum := sha256.Sum256([]byte(c))
	return hex.EncodeToString(sum[:])
}

// approvedFiles reads the script fingerprints saved with a hook's approval.
func approvedFiles(q sqlitedb.Querier, id int64) Fingerprints {
	var raw string
	fp := Fingerprints{}
	if q.QueryRow(`SELECT approved_files FROM hooks WHERE id = ?`, id).Scan(&raw) == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &fp)
	}
	return fp
}

const selectHook = `SELECT id, workspace_id, project_id, name, event, after_secs, action, command, enabled, approved_hash, created_at FROM hooks`

func scanHook(r interface{ Scan(...any) error }) (Hook, error) {
	var h Hook
	var enabled int
	var hash, at string
	err := r.Scan(&h.ID, &h.WorkspaceID, &h.ProjectID, &h.Name, &h.Event, &h.AfterSecs, &h.Action, &h.Command, &enabled, &hash, &at)
	h.Enabled = enabled != 0
	h.Approved = h.Action == ActionCommand && hash != "" && hash == hashCommand(h.Command)
	if h.Action == ActionCommand && !h.Approved {
		h.Enabled = false // a command nobody approved is never on
	}
	h.CreatedAt = sqlitedb.ParseStamp(at)
	return h, err
}

func getHook(q sqlitedb.Querier, ws string, id int64) (Hook, error) {
	h, err := scanHook(q.QueryRow(selectHook+` WHERE workspace_id = ? AND id = ?`, ws, id))
	if errors.Is(err, sql.ErrNoRows) {
		return h, fmt.Errorf("%w: hook %d", apperr.NotFound, id)
	}
	return h, err
}

func listHooks(q sqlitedb.Querier, where string, args ...any) ([]Hook, error) {
	rows, err := q.Query(selectHook+` WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Hook{}
	for rows.Next() {
		h, err := scanHook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// hooksFor lists the enabled hooks of the workspace that match an event of
// this kind in this project.
func hooksFor(q sqlitedb.Querier, ws, kind string, projectID int64) ([]Hook, error) {
	all, err := listHooks(q, `workspace_id = ? AND event = ? AND enabled = 1 AND (project_id = 0 OR project_id = ?)`, ws, kind, projectID)
	out := all[:0]
	for _, h := range all {
		if h.Enabled { // an unapproved command reads as off
			out = append(out, h)
		}
	}
	return out, err
}

func settingsOf(q sqlitedb.Querier, ws string) (Settings, error) {
	var raw, caches string
	var keep, share int
	set := Settings{WorkspaceID: ws}
	err := q.QueryRow(`SELECT caches, event_log, share_target, target_cap_gb, build_caches FROM hook_settings WHERE workspace_id = ?`, ws).Scan(&raw, &keep, &share, &set.BuildCapGB, &caches)
	if errors.Is(err, sql.ErrNoRows) {
		return withSettings(set, "", 0, 1, DefaultBuildCapGB, ""), nil
	}
	if err != nil {
		return set, err
	}
	return withSettings(set, raw, keep, share, set.BuildCapGB, caches), nil
}

// withSettings fills Settings from stored values; a value never saved is the default.
func withSettings(s Settings, raw string, keep, share, capGB int, buildCaches string) Settings {
	s.Caches = append([]CachePath(nil), DefaultCaches...)
	var caches []CachePath
	if raw != "" && json.Unmarshal([]byte(raw), &caches) == nil {
		s.Caches = caches
	}
	s.KeepEventLog, s.ShareBuildCaches, s.BuildCapGB = keep != 0, share != 0, capGB
	// '' is a list nobody saved: the defaults (so a release that adds one
	// reaches it); '[]' is a list the owner emptied.
	s.BuildCaches = append([]BuildCache(nil), DefaultBuildCaches...)
	var list []BuildCache
	if buildCaches != "" && json.Unmarshal([]byte(buildCaches), &list) == nil {
		s.BuildCaches = list
	}
	return s
}

// settingsOfProject is the settings of the workspace the project at path
// belongs to (the defaults when it has none saved). ok is false for a folder
// that is no project's.
func settingsOfProject(q sqlitedb.Querier, path string) (Settings, bool) {
	rows, err := q.Query(`SELECT p.workspace_id FROM projects p WHERE p.path = ? ORDER BY p.id`, path)
	if err != nil {
		return Settings{}, false
	}
	var wss []string
	for rows.Next() {
		var ws string
		if rows.Scan(&ws) == nil {
			wss = append(wss, ws)
		}
	}
	rows.Close()
	var first *Settings
	for _, ws := range wss {
		set, err := settingsOf(q, ws)
		if err != nil {
			continue
		}
		if set.ShareBuildCaches {
			return set, true
		}
		if first == nil {
			first = &set
		}
	}
	if first != nil {
		return *first, true
	}
	return Settings{}, false
}

// remember records a path an agent made or touched.
func remember(db *sql.DB, ws string, agentID int64, kind, path string, now time.Time) error {
	if kind == kindTouched {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM agent_paths WHERE workspace_id = ? AND agent_id = ? AND kind = ?`, ws, agentID, kind).Scan(&n); err != nil {
			return err
		}
		if n >= maxTouched {
			return nil
		}
	}
	_, err := db.Exec(`INSERT OR IGNORE INTO agent_paths (workspace_id, agent_id, kind, path, at) VALUES (?, ?, ?, ?, ?)`,
		ws, agentID, kind, path, sqlitedb.Stamp(now))
	return err
}

func pathsOf(q sqlitedb.Querier, ws string, agentID int64) (Paths, error) {
	p := Paths{Worktrees: []string{}, Touched: []string{}}
	rows, err := q.Query(`SELECT kind, path FROM agent_paths WHERE workspace_id = ? AND agent_id = ? ORDER BY at, path`, ws, agentID)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, path string
		if err := rows.Scan(&kind, &path); err != nil {
			return p, err
		}
		if kind == kindWorktree {
			p.Worktrees = append(p.Worktrees, path)
		} else {
			p.Touched = append(p.Touched, path)
		}
	}
	return p, rows.Err()
}

// othersUsing lists the agents other than agentID that recorded the worktree
// and are not terminated.
func othersUsing(q sqlitedb.Querier, ws string, agentID int64, worktree string) ([]int64, error) {
	rows, err := q.Query(`SELECT p.agent_id FROM agent_paths p JOIN agents a ON a.workspace_id = p.workspace_id AND a.id = p.agent_id
		WHERE p.workspace_id = ? AND p.kind = ? AND p.path = ? AND p.agent_id != ? AND a.status != 'terminated' ORDER BY p.agent_id`, ws, kindWorktree, worktree, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func logRun(db *sql.DB, r Run) (int64, error) {
	res, err := db.Exec(`INSERT INTO hook_runs (workspace_id, hook_id, hook_name, event, agent_id, project_id, action, status, message, bytes_freed, at, millis)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.WorkspaceID, r.HookID, r.HookName, r.Event, r.AgentID, r.ProjectID, r.Action, r.Status, clipMessage(r.Message), r.BytesFreed, sqlitedb.Stamp(r.At), r.Millis)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	_, err = db.Exec(`DELETE FROM hook_runs WHERE workspace_id = ? AND id <= (SELECT MAX(id) FROM hook_runs WHERE workspace_id = ?) - ?`, r.WorkspaceID, r.WorkspaceID, logKeep)
	return id, err
}

// logKeep is how many runs the log keeps per workspace.
const logKeep = 1000

func clipMessage(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 4000 {
		s = s[:4000] + "\n… cut"
	}
	return s
}
