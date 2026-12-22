// Package cmdenv is Settings → Command environment: NAME=value lines that
// every shell command of an agent gets, for every project of a workspace and,
// optionally, for one project on its own. It is a standing setting, not a
// hook: nothing triggers it, there is no event or action to pair it with.
//
// A typical use is to make the worktrees of a project share one build cache:
//
//	CARGO_TARGET_DIR=$XHAOS_PROJECT_CACHE/cargo-target
//
// # When it applies
//
// Runner.run asks For while it builds a bash command's environment, one call
// before the sandbox starts the process, and For reads the saved lines from
// the database each time. So the very first command of an agent has them,
// nothing is stored per agent, and a change applies to the next command.
// Commands that hold secrets run in a sealed environment of their own and do
// not get them. A command's own assignment (CARGO_TARGET_DIR=x cargo build)
// wins over everything, because the shell applies it last.
//
// # Precedence
//
// The project's lines replace the every-project lines for the same name.
// Inside one list a name may appear once.
//
// # Text
//
// A list is stored as the text the owner typed: one NAME=value per line, blank
// lines and lines starting with # kept as they are (the upgrade writes the old
// "Set environment variables" hooks as lines, a disabled one commented out).
package cmdenv

import (
	"database/sql"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

// EnvVar is one NAME=value pair.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

const schema = `
CREATE TABLE IF NOT EXISTS command_env (
	workspace_id TEXT NOT NULL REFERENCES workspaces(id),
	project_id   INTEGER NOT NULL DEFAULT 0, -- 0: every project
	lines        TEXT NOT NULL,
	PRIMARY KEY (workspace_id, project_id)
);`

// Migrate creates the table. Workspaces must exist.
func Migrate(db *sql.DB) error {
	_, err := db.Exec(schema)
	return err
}

// Variables a value may use: the names a command hook receives as real
// environment variables, written $NAME or ${NAME}. Xhaos replaces them itself,
// with no shell involved; any other $name stays as typed.
var variables = []string{"XHAOS_PROJECT_CACHE", "XHAOS_PROJECT_ROOT", "XHAOS_PROJECT", "XHAOS_AGENT", "XHAOS_WORKSPACE"}

var (
	envName      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	refusedExact = map[string]bool{"PATH": true, "HOME": true, "TMPDIR": true, "SHELL": true, "PWD": true, "OLDPWD": true, "USER": true, "LOGNAME": true, "IFS": true,
		"ENV": true, "BASH_ENV": true, "CDPATH": true, "PROMPT_COMMAND": true, "SHELLOPTS": true, "BASHOPTS": true}
	refusedPrefix = []string{"LD_", "DYLD_", "XDG_", "XHAOS_", "GIT_", "SKILL_", "SSH_", "BASH_FUNC_"}
)

const (
	maxVars      = 64
	maxValue     = 4000
	maxTextBytes = 32_000
)

// refusedName says why a variable name may not be set, or "".
func refusedName(name string) string {
	up := strings.ToUpper(name)
	if refusedExact[up] {
		return name + " decides what a command runs or where it works"
	}
	for _, p := range refusedPrefix {
		if strings.HasPrefix(up, p) {
			return name + " is one of the " + p + "* variables the sandbox and secrets rely on"
		}
	}
	if strings.HasSuffix(up, "_PROXY") {
		return name + " is a proxy setting: commands that hold secrets reach the network through Xhaos's proxy"
	}
	return ""
}

// Parse reads a list: one NAME=value per line (the value may hold =), blank
// lines and # comments skipped. It refuses a line that is not NAME=value, a
// name the sandbox or the secrets rely on, a name twice, and a value that is
// not one line of text; the error names the line or the variable.
func Parse(text string) ([]EnvVar, error) {
	if len(text) > maxTextBytes {
		return nil, fmt.Errorf("%w: the list is too long", apperr.Invalid)
	}
	var out []EnvVar
	seen := map[string]bool{}
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			return nil, fmt.Errorf("%w: line %d, %q, should read NAME=value", apperr.Invalid, i+1, line)
		}
		name, val := strings.TrimSpace(line[:eq]), strings.TrimSpace(line[eq+1:])
		if !envName.MatchString(name) {
			return nil, fmt.Errorf("%w: line %d: %q is not a variable name (letters, digits and _, not starting with a digit)", apperr.Invalid, i+1, name)
		}
		if why := refusedName(name); why != "" {
			return nil, fmt.Errorf("%w: %s", apperr.Invalid, why)
		}
		if seen[name] {
			return nil, fmt.Errorf("%w: %s is set twice in this list", apperr.Invalid, name)
		}
		seen[name] = true
		if len(val) > maxValue || strings.ContainsAny(val, "\x00\r") {
			return nil, fmt.Errorf("%w: the value of %s must be one line of text", apperr.Invalid, name)
		}
		out = append(out, EnvVar{Name: name, Value: val})
	}
	if len(out) > maxVars {
		return nil, fmt.Errorf("%w: at most %d variables", apperr.Invalid, maxVars)
	}
	return out, nil
}

// tidy writes a list as stored: each line trimmed, no blank lines at either end.
func tidy(text string) string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

// expand replaces $NAME and ${NAME} for the names in vars (the longest run of
// letters, digits and _ after the $ is the name, so $XHAOS_PROJECT_CACHE is
// never read as $XHAOS_PROJECT followed by text) and leaves anything else
// as typed. ok is false when it needs a value vars does not have.
func expand(val string, vars map[string]string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(val); {
		if val[i] != '$' {
			b.WriteByte(val[i])
			i++
			continue
		}
		start, end, braced := i+1, i+1, false
		if start < len(val) && val[start] == '{' {
			braced, start, end = true, start+1, start+1
		}
		for end < len(val) && (val[end] == '_' || val[end] >= '0' && val[end] <= '9' || val[end] >= 'a' && val[end] <= 'z' || val[end] >= 'A' && val[end] <= 'Z') {
			end++
		}
		name, next := val[start:end], end
		if braced {
			if end >= len(val) || val[end] != '}' {
				name = ""
			}
			next = end + 1
		}
		if !isVariable(name) {
			b.WriteByte('$')
			i++
			continue
		}
		v, have := vars[name]
		if !have {
			return "", false
		}
		b.WriteString(v)
		i = next
	}
	return b.String(), true
}

func isVariable(name string) bool {
	for _, v := range variables {
		if v == name {
			return true
		}
	}
	return false
}

// Service is the settings page's backend and the source of the environment.
type Service struct {
	db *sql.DB
	// ProjectCache is the sandbox's folder for a project's own cache
	// (sandbox.Config.ProjectCache): what $XHAOS_PROJECT_CACHE is.
	ProjectCache func(root string) string
}

// NewService returns the service over db.
func NewService(db *sql.DB) *Service { return &Service{db: db} }

// ProjectLines is one project's own list.
type ProjectLines struct {
	ProjectID int64  `json:"projectId"`
	Lines     string `json:"lines"`
}

// Overview is a workspace's lists.
type Overview struct {
	// Every is the list for every project; Projects the lists of single projects.
	Every    string         `json:"every"`
	Projects []ProjectLines `json:"projects"`
}

func overviewOf(q sqlitedb.Querier, ws string) (Overview, error) {
	out := Overview{Projects: []ProjectLines{}}
	rows, err := q.Query(`SELECT project_id, lines FROM command_env WHERE workspace_id = ? ORDER BY project_id`, ws)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var p ProjectLines
		if err := rows.Scan(&p.ProjectID, &p.Lines); err != nil {
			return out, err
		}
		if p.ProjectID == 0 {
			out.Every = p.Lines
		} else {
			out.Projects = append(out.Projects, p)
		}
	}
	return out, rows.Err()
}

// CommandEnvironment returns the lists of a workspace.
func (s *Service) CommandEnvironment(workspaceID string) (Overview, error) {
	if _, err := workspace.Get(s.db, workspaceID); err != nil {
		return Overview{}, err
	}
	return overviewOf(s.db, workspaceID)
}

// SetRequest replaces one list.
type SetRequest struct {
	WorkspaceID string `json:"workspaceId"`
	// ProjectID: the project the list is for; 0: every project.
	ProjectID int64 `json:"projectId"`
	// Lines is the list as text, see Parse. Empty removes it.
	Lines string `json:"lines"`
}

// SetCommandEnvironment saves a list, or removes it when it is empty. It
// refuses what Parse refuses, saving nothing.
func (s *Service) SetCommandEnvironment(req SetRequest) (Overview, error) {
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return Overview{}, err
	}
	if req.ProjectID != 0 {
		if _, err := project.Get(s.db, req.WorkspaceID, req.ProjectID); err != nil {
			return Overview{}, err
		}
	}
	if _, err := Parse(req.Lines); err != nil {
		return Overview{}, err
	}
	text := tidy(req.Lines)
	var err error
	if text == "" {
		_, err = s.db.Exec(`DELETE FROM command_env WHERE workspace_id = ? AND project_id = ?`, req.WorkspaceID, req.ProjectID)
	} else {
		_, err = s.db.Exec(`INSERT INTO command_env (workspace_id, project_id, lines) VALUES (?, ?, ?)
			ON CONFLICT (workspace_id, project_id) DO UPDATE SET lines = excluded.lines`, req.WorkspaceID, req.ProjectID, text)
	}
	if err != nil {
		return Overview{}, err
	}
	return overviewOf(s.db, req.WorkspaceID)
}

// Append adds text to the end of a list (the upgrade from the hooks that used
// to hold these), keeping what is there. It does not check the text.
func Append(q sqlitedb.Querier, ws string, projectID int64, text string) error {
	if text = tidy(text); text == "" {
		return nil
	}
	var have string
	switch err := q.QueryRow(`SELECT lines FROM command_env WHERE workspace_id = ? AND project_id = ?`, ws, projectID).Scan(&have); err {
	case nil:
		text = have + "\n" + text
	case sql.ErrNoRows:
	default:
		return err
	}
	_, err := q.Exec(`INSERT INTO command_env (workspace_id, project_id, lines) VALUES (?, ?, ?)
		ON CONFLICT (workspace_id, project_id) DO UPDATE SET lines = excluded.lines`, ws, projectID, text)
	return err
}

// For is the environment to add to a bash command of an agent (in the project
// at root; "" when it has none): one NAME=value per variable. The lists are read
// from the database each time, the project's over the every-project one for a
// name both set, and a list that no longer parses is ignored (it cannot have been saved).
func (s *Service) For(ws string, agentID, projectID int64, root string) []string {
	rows, err := s.db.Query(`SELECT project_id, lines FROM command_env WHERE workspace_id = ? AND project_id IN (0, ?) ORDER BY project_id`, ws, projectID)
	if err != nil {
		return nil
	}
	var lists [][]EnvVar
	for rows.Next() {
		var id int64
		var text string
		if rows.Scan(&id, &text) != nil {
			continue
		}
		if list, err := Parse(text); err == nil && len(list) > 0 {
			lists = append(lists, list)
		}
	}
	rows.Close()
	if len(lists) == 0 {
		return nil
	}
	vars := map[string]string{"XHAOS_WORKSPACE": ws, "XHAOS_AGENT": strconv.FormatInt(agentID, 10), "XHAOS_PROJECT": strconv.FormatInt(projectID, 10)}
	if root != "" && s.ProjectCache != nil { // an agent with no folder has no project cache
		vars["XHAOS_PROJECT_ROOT"], vars["XHAOS_PROJECT_CACHE"] = root, s.ProjectCache(root)
	}
	merged := map[string]string{}
	for _, list := range lists { // every project first, then the project's own
		for _, v := range list {
			val, ok := expand(v.Value, vars)
			if !ok {
				delete(merged, v.Name) // it names the project's folder, and the agent has none
				continue
			}
			merged[v.Name] = val
		}
	}
	if cache := vars["XHAOS_PROJECT_CACHE"]; cache != "" {
		for _, v := range merged {
			if strings.Contains(v, cache) {
				_ = os.MkdirAll(cache, 0o700) // tools make what they need below it, but not above
				break
			}
		}
	}
	names := make([]string, 0, len(merged))
	for n := range merged {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = n + "=" + merged[n]
	}
	return out
}
