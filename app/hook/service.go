package hook

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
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
	// Variables and Refused are for the "Set environment variables" form:
	// what a value may use and the names that cannot be set.
	Variables []VarInfo `json:"variables"`
	Refused   []string  `json:"refusedEnv"`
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
	for i := range hooks {
		hooks[i] = s.decorate(hooks[i])
	}
	return Overview{Hooks: hooks, Kinds: Kinds, Settings: set, Defaults: DefaultCaches, Variables: Variables, Refused: RefusedEnv}, nil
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
	// Env: the variables of a "Set environment variables" hook.
	Env []EnvVar `json:"env,omitempty"`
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
	if req.Action == ActionSetEnv {
		// Its only event, and the form need not send it. Not agent.created
		// or agent.started: those reach the engine through a queue, so a
		// command could start before the variables were known.
		if req.Event != "" && req.Event != CommandStarting {
			return req, fmt.Errorf("%w: \"Set environment variables\" works when a command starts, not on %s", apperr.Invalid, req.Event)
		}
		req.Event = CommandStarting
	}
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
	if req.Event == CommandStarting && req.Action != ActionSetEnv {
		return req, fmt.Errorf("%w: only \"Set environment variables\" can run when a command starts: the command is already starting", apperr.Invalid)
	}
	switch req.Action {
	case ActionCleanCaches:
		req.Command, req.Env = "", nil
	case ActionSetEnv:
		req.Command = ""
		env, err := CleanEnv(req.Env)
		if err != nil {
			return req, err
		}
		if len(env) == 0 {
			return req, fmt.Errorf("%w: give at least one variable", apperr.Invalid)
		}
		req.Env = env
	case ActionCommand:
		req.Env = nil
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
	switch req.Action {
	case ActionCommand:
		what = "Run a command"
	case ActionSetEnv:
		what = "Set environment variables"
		if len(req.Env) > 0 {
			names := make([]string, len(req.Env))
			for i, v := range req.Env {
				names[i] = v.Name
			}
			return what + ": " + strings.Join(names, ", ")
		}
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
		res, err := s.db.Exec(`INSERT INTO hooks (workspace_id, project_id, name, event, after_secs, action, command, env, enabled, approved_hash, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, req.WorkspaceID, req.ProjectID, req.Name, req.Event, req.AfterSecs, req.Action, req.Command, envText(req.Env), b2i(req.Enabled), "", sqlitedb.Stamp(time.Now()))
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
		if _, err := s.db.Exec(`UPDATE hooks SET project_id = ?, name = ?, event = ?, after_secs = ?, action = ?, command = ?, env = ?, enabled = ?, approved_hash = ?,
			approved_files = CASE WHEN ? = '' THEN '' ELSE approved_files END WHERE id = ?`,
			req.ProjectID, req.Name, req.Event, req.AfterSecs, req.Action, req.Command, envText(req.Env), b2i(req.Enabled), hash, hash, id); err != nil {
			return Hook{}, err
		}
		s.forget(old)
	}
	h, err := getHook(s.db, req.WorkspaceID, id)
	if err != nil {
		return h, err
	}
	s.catchUp(h)
	return s.decorate(h), nil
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

// envText is the stored form of a hook's variables.
func envText(env []EnvVar) string {
	if len(env) == 0 {
		return ""
	}
	b, _ := json.Marshal(env)
	return string(b)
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
	if req.Enabled && h.Action == ActionCommand && !req.Approve {
		if !h.Approved {
			return h, fmt.Errorf("%w: approve the command to turn this hook on", apperr.Invalid)
		}
		if d := s.decorate(h).Changed; len(d) > 0 {
			return h, fmt.Errorf("%w: a script changed since you approved it (%s): approve the hook again", apperr.Invalid, strings.Join(d, ", "))
		}
	}
	if req.Enabled && h.Action == ActionCommand && req.Approve {
		// The approval is of the command text and of the content of the
		// scripts it names, in each project folder it can run in.
		files := Fingerprints{}
		for _, root := range s.rootsOf(h) {
			files[root] = scriptSet(root, h.Command)
		}
		raw, _ := json.Marshal(files)
		if _, err := s.db.Exec(`UPDATE hooks SET approved_hash = ?, approved_files = ? WHERE id = ?`, hashCommand(h.Command), string(raw), h.ID); err != nil {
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
		h = s.decorate(h)
	}
	return h, err
}

// rootsOf lists the project folders a command hook can run in.
func (s *Service) rootsOf(h Hook) []string {
	if h.ProjectID != 0 {
		if p, err := project.Get(s.db, h.WorkspaceID, h.ProjectID); err == nil {
			return []string{p.Path}
		}
		return nil
	}
	list, _ := project.NewService(s.db).Projects(h.WorkspaceID)
	roots := make([]string, 0, len(list))
	for _, p := range list {
		roots = append(roots, p.Path)
	}
	return roots
}

// decorate fills in the scripts a command hook names now and, once it is
// approved, the ones that differ from the approval.
func (s *Service) decorate(h Hook) Hook {
	if h.Action != ActionCommand {
		return h
	}
	seen, changed := map[string]bool{}, map[string]bool{}
	var approved Fingerprints
	if h.Approved {
		approved = approvedFiles(s.db, h.ID)
	}
	for _, root := range s.rootsOf(h) {
		now := scriptSet(root, h.Command)
		for f := range now {
			seen[f] = true
		}
		if h.Approved {
			for _, d := range scriptDiff(approved[root], now) {
				changed[d] = true
			}
		}
	}
	h.Scripts, h.Changed = keysOf(seen), keysOf(changed)
	return h
}

func keysOf(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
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

// RunsRequest asks for a page of the run log, newest first.
type RunsRequest struct {
	WorkspaceID string `json:"workspaceId"`
	// Status and HookID, when set, show only those runs.
	Status string `json:"status,omitempty"`
	HookID int64  `json:"hookId,omitempty"`
	// BeforeID, when set, returns only runs older than that id (the page after
	// the one whose last id it is); AfterID only newer ones.
	BeforeID int64 `json:"beforeId,omitempty"`
	AfterID  int64 `json:"afterId,omitempty"`
	Limit    int   `json:"limit,omitempty"` // 0: DefaultRunsPage
}

// DefaultRunsPage is how many runs a page holds; MaxRunsPage the most one may.
const (
	DefaultRunsPage = 10
	MaxRunsPage     = 100
)

// RunHook is a hook that has runs in the log (its name as logged).
type RunHook struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// RunLog is a page of the log and what the log adds up to.
type RunLog struct {
	Runs []Run `json:"runs"`
	// BytesFreed is the total every logged run freed.
	BytesFreed int64 `json:"bytesFreed"`
	Total      int   `json:"total"`    // every logged run of the workspace
	Matches    int   `json:"matching"` // those that pass Status and HookID
	// More: older runs pass the filter beyond this page.
	More bool `json:"more"`
	// Statuses and Hooks are what the filter can choose from.
	Statuses []string  `json:"statuses"`
	Hooks    []RunHook `json:"hooks"`
}

// Runs returns a page of the run log, newest first.
func (s *Service) Runs(req RunsRequest) (RunLog, error) {
	out := RunLog{Runs: []Run{}, Statuses: []string{}, Hooks: []RunHook{}}
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return out, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(bytes_freed), 0) FROM hook_runs WHERE workspace_id = ?`, req.WorkspaceID).Scan(&out.Total, &out.BytesFreed); err != nil {
		return out, err
	}
	const match = `workspace_id = ? AND (? = '' OR status = ?) AND (? = 0 OR hook_id = ?)`
	args := []any{req.WorkspaceID, req.Status, req.Status, req.HookID, req.HookID}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM hook_runs WHERE `+match, args...).Scan(&out.Matches); err != nil {
		return out, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultRunsPage
	}
	limit = min(limit, MaxRunsPage)
	rows, err := s.db.Query(`SELECT id, workspace_id, hook_id, hook_name, event, agent_id, project_id, action, status, message, bytes_freed, at, millis
		FROM hook_runs WHERE `+match+` AND (? = 0 OR id < ?) AND (? = 0 OR id > ?) ORDER BY id DESC LIMIT ?`,
		append(args, req.BeforeID, req.BeforeID, req.AfterID, req.AfterID, limit+1)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Runs) == limit {
			out.More = true
			break
		}
		var r Run
		var at string
		if err := rows.Scan(&r.ID, &r.WorkspaceID, &r.HookID, &r.HookName, &r.Event, &r.AgentID, &r.ProjectID, &r.Action, &r.Status, &r.Message, &r.BytesFreed, &at, &r.Millis); err != nil {
			return out, err
		}
		r.At = sqlitedb.ParseStamp(at)
		out.Runs = append(out.Runs, r)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	// What the filter offers: the statuses in the log, and each hook that ran
	// (by its latest name).
	st, err := s.db.Query(`SELECT DISTINCT status FROM hook_runs WHERE workspace_id = ? ORDER BY status`, req.WorkspaceID)
	if err != nil {
		return out, err
	}
	defer st.Close()
	for st.Next() {
		var v string
		if err := st.Scan(&v); err != nil {
			return out, err
		}
		out.Statuses = append(out.Statuses, v)
	}
	hk, err := s.db.Query(`SELECT hook_id, hook_name FROM hook_runs WHERE id IN (SELECT MAX(id) FROM hook_runs WHERE workspace_id = ? GROUP BY hook_id) ORDER BY hook_name LIMIT 100`, req.WorkspaceID)
	if err != nil {
		return out, err
	}
	defer hk.Close()
	for hk.Next() {
		var h RunHook
		if err := hk.Scan(&h.ID, &h.Name); err != nil {
			return out, err
		}
		out.Hooks = append(out.Hooks, h)
	}
	return out, hk.Err()
}

// BuildCachesRequest sets the cap on a project's cache folders.
type BuildCachesRequest struct {
	WorkspaceID string `json:"workspaceId"`
	// CapGB: see Settings.BuildCapGB. Below 0 is refused; 0 means no cap.
	CapGB int `json:"capGB"`
}

// MaxBuildCapGB bounds the cap the owner may type (a petabyte is a typo).
const MaxBuildCapGB = 100000

// SetBuildCaches sets how large a project's $XHAOS_PROJECT_CACHE folders may grow.
func (s *Service) SetBuildCaches(req BuildCachesRequest) (Settings, error) {
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return Settings{}, err
	}
	if req.CapGB < 0 || req.CapGB > MaxBuildCapGB {
		return Settings{}, fmt.Errorf("%w: the cap is between 0 (none) and %d GB", apperr.Invalid, MaxBuildCapGB)
	}
	if _, err := s.db.Exec(`INSERT INTO hook_settings (workspace_id, caches, target_cap_gb) VALUES (?, '', ?)
		ON CONFLICT (workspace_id) DO UPDATE SET target_cap_gb = excluded.target_cap_gb`, req.WorkspaceID, req.CapGB); err != nil {
		return Settings{}, err
	}
	return settingsOf(s.db, req.WorkspaceID)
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
		if _, ok := inProjectCache(c.Path); ok {
			p, err := cleanProjectCachePath(c.Path)
			if err != nil {
				return Settings{}, err
			}
			clean = append(clean, CachePath{Path: p, Whole: c.Whole})
			continue
		}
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
