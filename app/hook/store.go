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
	"github.com/devark28/xhaos/app/cmdenv"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// Actions a hook can run.
const (
	ActionCommand     = "command"
	ActionCleanCaches = "clean_caches"
	ActionNotify      = "notify"       // tell the owner (see actions.go)
	ActionStartAgent  = "start_agent"  // start a new agent with a task
	ActionSwitchModel = "switch_model" // move agents to another provider and model
)

// Run statuses.
const (
	RunOK      = "ok"
	RunFailed  = "failed"
	RunSkipped = "skipped" // nothing to do, or not allowed to run (see Message)
	RunBlocked = "blocked" // not run on purpose: a command hook's script changed since the owner approved it, or the loop guard refused an agent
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
	// Options are the fields of the notify, start_agent and switch_model actions.
	Options Options `json:"options"`
	Enabled bool    `json:"enabled"`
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

// CachePath is a build cache folder: relative to a worktree (or a folder in
// it), or, when it starts with $XHAOS_PROJECT_CACHE/, a folder in the project's
// cache outside every worktree (see buildcache.go). Requires, when set, names
// a file that must sit beside a worktree folder: "target" is Cargo's only
// where there is a Cargo.toml.
type CachePath struct {
	Path     string `json:"path"`
	Requires string `json:"requires,omitempty"`
	// Whole: for a $XHAOS_PROJECT_CACHE folder, the cap may only remove all of it
	// at once, never the folders inside it (for a cache its tool does not
	// want edited by hand).
	Whole bool `json:"whole,omitempty"`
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
	// BuildCapGB is the most the $XHAOS_PROJECT_CACHE folders of the cache list
	// may hold together, per project, in GB: a cleanup that finds more
	// removes the oldest ones first. 0: no cap.
	BuildCapGB int `json:"buildCapGB"`
}

// DefaultBuildCapGB is the cap of a project's cache folders until the owner changes it.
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
	options       TEXT NOT NULL DEFAULT '',
	env           TEXT NOT NULL DEFAULT '', -- no longer read: see migrateEnvHooks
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
	share_target INTEGER NOT NULL DEFAULT 1, -- no longer read: see migrateSharedTarget
	target_cap_gb INTEGER NOT NULL DEFAULT 20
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
CREATE INDEX IF NOT EXISTS hook_events_by_workspace ON hook_events (workspace_id, id);
CREATE TABLE IF NOT EXISTS hook_agents (
	workspace_id TEXT NOT NULL,
	agent_id     INTEGER NOT NULL,
	hook_id      INTEGER NOT NULL,
	chain        TEXT NOT NULL, -- the hook ids that led to this agent, oldest first, comma separated
	at           TEXT NOT NULL,
	PRIMARY KEY (workspace_id, agent_id)
);
CREATE INDEX IF NOT EXISTS hook_agents_by_hook ON hook_agents (hook_id, at);
CREATE TABLE IF NOT EXISTS hook_moves (
	workspace_id  TEXT NOT NULL,
	agent_id      INTEGER NOT NULL,
	from_provider TEXT NOT NULL,
	from_model    TEXT NOT NULL,
	to_provider   TEXT NOT NULL,
	to_model      TEXT NOT NULL,
	hook_id       INTEGER NOT NULL,
	at            TEXT NOT NULL,
	PRIMARY KEY (workspace_id, agent_id)
);
CREATE TABLE IF NOT EXISTS hook_migrations (name TEXT PRIMARY KEY);`

// Migrate creates the tables. Workspaces must exist.
func Migrate(db *sql.DB) error {
	// A database that has no hook_settings yet is new: nothing to carry over.
	var had int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'hook_settings'`).Scan(&had); err != nil {
		return err
	}
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	// hook_settings from an earlier build of this branch has no event_log.
	if _, err := db.Exec(`ALTER TABLE hook_settings ADD COLUMN event_log INTEGER NOT NULL DEFAULT 0`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	for _, col := range []string{`share_target INTEGER NOT NULL DEFAULT 1`, `target_cap_gb INTEGER NOT NULL DEFAULT 20`} {
		if _, err := db.Exec(`ALTER TABLE hook_settings ADD COLUMN ` + col); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	// hooks from an earlier build of this branch have no approved_files.
	if _, err := db.Exec(`ALTER TABLE hooks ADD COLUMN approved_files TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE hooks ADD COLUMN options TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE hooks ADD COLUMN env TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	if err := migrateSharedTarget(db, had > 0); err != nil {
		return err
	}
	return migrateEnvHooks(db)
}

// migrateSharedTarget runs once per database. Before Settings → Command
// environment existed, Xhaos pointed CARGO_TARGET_DIR at a folder in the
// project's cache for every command of a workspace whose share_target switch
// was on (it was on unless the owner turned it off). So that nothing changes
// for them, each such workspace of an upgraded database gets that line in its
// every-project list and the folder in its cache list (the cap,
// target_cap_gb, already carries over). A new database gets nothing. The lines
// are ordinary text: deleting them later is the owner's choice, and they do
// not come back.
//
// 0.2.1 made a hook of it instead; a database that was already migrated then
// has that hook, and migrateEnvHooks turns it into the same line.
func migrateSharedTarget(db *sql.DB, upgrade bool) error {
	const name = "set-env-from-shared-target"
	var done int
	if err := db.QueryRow(`SELECT COUNT(*) FROM hook_migrations WHERE name = ?`, name).Scan(&done); err != nil || done > 0 {
		return err
	}
	if !upgrade { // a new install has no preset: it is marked as done, with nothing created
		_, err := db.Exec(`INSERT INTO hook_migrations (name) VALUES (?)`, name)
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT w.id, COALESCE(s.share_target, 1), COALESCE(s.caches, '') FROM workspaces w LEFT JOIN hook_settings s ON s.workspace_id = w.id`)
	if err != nil {
		return err
	}
	type old struct {
		ws, caches string
		share      int
	}
	var all []old
	for rows.Next() {
		var o old
		if err := rows.Scan(&o.ws, &o.share, &o.caches); err != nil {
			rows.Close()
			return err
		}
		all = append(all, o)
	}
	rows.Close()
	const folder = ProjectCachePrefix + "/cargo-target"
	for _, o := range all {
		if o.share == 0 {
			continue
		}
		if err := cmdenv.Append(tx, o.ws, 0, "# Share one build folder per project\nCARGO_TARGET_DIR="+folder); err != nil {
			return err
		}
		list := append([]CachePath(nil), DefaultCaches...)
		if o.caches != "" {
			list = nil
			_ = json.Unmarshal([]byte(o.caches), &list)
		}
		raw, _ := json.Marshal(append(list, CachePath{Path: folder}))
		if _, err := tx.Exec(`INSERT INTO hook_settings (workspace_id, caches) VALUES (?, ?) ON CONFLICT (workspace_id) DO UPDATE SET caches = excluded.caches`, o.ws, string(raw)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO hook_migrations (name) VALUES (?)`, name); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateEnvHooks runs once per database. In 0.2.1 the variables every command
// gets were hooks with the action set_env, on the event command.starting.
// They are a setting now (package cmdenv), so each such hook becomes lines
// in the list of its scope (every project, or the project it was limited to)
// and is deleted: its name as a # comment above its lines; a hook that was
// off as commented-out lines; a variable a later hook of the same scope set
// again, commented out as replaced (the later one won before as well). Hooks
// go in the order they were made. The old column hooks.env is only read here.
func migrateEnvHooks(db *sql.DB) error {
	const name = "set-env-hooks-to-command-environment"
	var done int
	if err := db.QueryRow(`SELECT COUNT(*) FROM hook_migrations WHERE name = ?`, name).Scan(&done); err != nil || done > 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, workspace_id, project_id, name, enabled, env FROM hooks WHERE action = 'set_env' ORDER BY id`)
	if err != nil {
		return err
	}
	type legacy struct {
		id, project int64
		ws, name    string
		on          bool
		vars        []cmdenv.EnvVar
	}
	var hooks []legacy
	for rows.Next() {
		var h legacy
		var on int
		var raw string
		if err := rows.Scan(&h.id, &h.ws, &h.project, &h.name, &on, &raw); err != nil {
			rows.Close()
			return err
		}
		h.on = on != 0
		_ = json.Unmarshal([]byte(raw), &h.vars)
		hooks = append(hooks, h)
	}
	rows.Close()
	type scope struct {
		ws      string
		project int64
	}
	lastOn := map[scope]map[string]int64{} // the hook whose line wins, per name
	for _, h := range hooks {
		if !h.on {
			continue
		}
		k := scope{h.ws, h.project}
		if lastOn[k] == nil {
			lastOn[k] = map[string]int64{}
		}
		for _, v := range h.vars {
			lastOn[k][v.Name] = h.id
		}
	}
	for _, h := range hooks {
		title := strings.NewReplacer("\n", " ", "\r", " ").Replace(h.name)
		var b strings.Builder
		if h.on {
			b.WriteString("# " + title)
		} else {
			b.WriteString("# " + title + " (it was off)")
		}
		for _, v := range h.vars {
			line := v.Name + "=" + v.Value
			switch {
			case !h.on:
				line = "# " + line
			case lastOn[scope{h.ws, h.project}][v.Name] != h.id:
				line = "# " + line + "   (replaced by a later hook)"
			}
			b.WriteString("\n" + line)
		}
		if err := cmdenv.Append(tx, h.ws, h.project, b.String()); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM hooks WHERE id = ?`, h.id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO hook_migrations (name) VALUES (?)`, name); err != nil {
		return err
	}
	return tx.Commit()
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

const selectHook = `SELECT id, workspace_id, project_id, name, event, after_secs, action, command, options, enabled, approved_hash, created_at FROM hooks`

func scanHook(r interface{ Scan(...any) error }) (Hook, error) {
	var h Hook
	var enabled int
	var hash, at, options string
	err := r.Scan(&h.ID, &h.WorkspaceID, &h.ProjectID, &h.Name, &h.Event, &h.AfterSecs, &h.Action, &h.Command, &options, &enabled, &hash, &at)
	if options != "" {
		_ = json.Unmarshal([]byte(options), &h.Options)
	}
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
// this kind in this project. An event that belongs to no project (a
// provider's limit) matches every hook of its kind: a hook limited to a
// project then acts on that project's agents only.
func hooksFor(q sqlitedb.Querier, ws, kind string, projectID int64) ([]Hook, error) {
	all, err := listHooks(q, `workspace_id = ? AND event = ? AND enabled = 1 AND (project_id = 0 OR project_id = ? OR ? = 0)`, ws, kind, projectID, projectID)
	out := all[:0]
	for _, h := range all {
		if h.Enabled { // an unapproved command reads as off
			out = append(out, h)
		}
	}
	return out, err
}

func settingsOf(q sqlitedb.Querier, ws string) (Settings, error) {
	s := Settings{WorkspaceID: ws, Caches: append([]CachePath(nil), DefaultCaches...), BuildCapGB: DefaultBuildCapGB}
	var raw string
	var keep int
	err := q.QueryRow(`SELECT caches, event_log, target_cap_gb FROM hook_settings WHERE workspace_id = ?`, ws).Scan(&raw, &keep, &s.BuildCapGB)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.KeepEventLog = keep != 0
	var caches []CachePath
	if raw != "" && json.Unmarshal([]byte(raw), &caches) == nil {
		s.Caches = caches
	}
	return s, nil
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

// Worktrees lists the git worktrees the agent created (`git worktree add`, as
// it ran them), oldest first.
func Worktrees(q sqlitedb.Querier, ws string, agentID int64) ([]string, error) {
	p, err := pathsOf(q, ws, agentID)
	return p.Worktrees, err
}

// rememberNew is remember that also says whether the path was new.
func rememberNew(db *sql.DB, ws string, agentID int64, kind, path string, now time.Time) (bool, error) {
	res, err := db.Exec(`INSERT OR IGNORE INTO agent_paths (workspace_id, agent_id, kind, path, at) VALUES (?, ?, ?, ?, ?)`,
		ws, agentID, kind, path, sqlitedb.Stamp(now))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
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
