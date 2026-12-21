package hook

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// The action "Set environment variables" (ActionSetEnv) adds NAME=value pairs
// to the commands of the agents the hook is for. It never runs anything, so
// it needs no approval the way a command hook does. It is how the owner makes
// the worktrees of a project share a build cache: point the tool's cache
// variable at a folder in the project's cache, for example
//
//	on command.starting: CARGO_TARGET_DIR=$XHAOS_PROJECT_CACHE/cargo-target
//
// # When it applies
//
// A hook with this action has one event, CommandStarting, which is not
// emitted to the queue like the others. Xhaos evaluates it itself, in the
// call that builds a command's environment (Engine.CommandEnv), so the
// variables are there for the very first command of an agent: nothing is
// asynchronous, nothing is stored per agent, and a hook the owner just
// switched on applies to the next command. The same action on agent.created
// or agent.started would be queued behind the event log and could lose the
// race against the agent's first command, so it is refused there.
//
// Every enabled hook of the workspace for the agent's project (or for every
// project) contributes its pairs, in hook order (oldest first). When two pairs
// name the same variable, the later hook's value wins. The agent's own
// assignment in a command (CARGO_TARGET_DIR=x cargo build) wins over all.

// EnvVar is one NAME=value pair of a "Set environment variables" hook.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// PlaceholderInfo names a placeholder for the page.
type PlaceholderInfo struct {
	Name    string `json:"name"`
	Meaning string `json:"meaning"`
}

// VarInfo describes a variable a value may use, for the page.
type VarInfo struct {
	Name    string `json:"name"`
	Meaning string `json:"meaning"`
}

// Variables a value may use: the names a command hook already receives as
// real environment variables (see Env), written $NAME or ${NAME}. Xhaos
// replaces them itself, with no shell involved; any other $name stays as
// typed.
var Variables = []VarInfo{
	{"XHAOS_PROJECT_CACHE", "the project's folder in Xhaos's sandbox cache, outside every worktree (<data>/sandbox/projects/<project>)"},
	{"XHAOS_PROJECT_ROOT", "the project's folder"},
	{"XHAOS_PROJECT", "the project's number"},
	{"XHAOS_AGENT", "the agent's number"},
	{"XHAOS_WORKSPACE", "the workspace's id"},
}

// RefusedEnv lists, for the page, the names a hook may not set: the ones the
// sandbox and the secrets rely on (patterns end in * for a prefix).
var RefusedEnv = []string{
	"PATH", "HOME", "TMPDIR", "SHELL", "PWD", "USER", "LOGNAME", "IFS", "ENV", "BASH_ENV", "BASH_FUNC_*", "CDPATH", "PROMPT_COMMAND", "SHELLOPTS", "BASHOPTS",
	"LD_*", "DYLD_*", "XDG_*", "XHAOS_*", "GIT_*", "SKILL_*", "SSH_*", "*_PROXY (HTTP_PROXY, NO_PROXY…)",
}

var (
	envName      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholder  = regexp.MustCompile(`\{[A-Za-z_]+\}`)
	refusedExact = map[string]bool{"PATH": true, "HOME": true, "TMPDIR": true, "SHELL": true, "PWD": true, "OLDPWD": true, "USER": true, "LOGNAME": true, "IFS": true,
		"ENV": true, "BASH_ENV": true, "CDPATH": true, "PROMPT_COMMAND": true, "SHELLOPTS": true, "BASHOPTS": true}
	refusedPrefix = []string{"LD_", "DYLD_", "XDG_", "XHAOS_", "GIT_", "SKILL_", "SSH_", "BASH_FUNC_"}
)

const (
	maxEnvVars  = 32
	maxEnvValue = 4000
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

// CleanEnv checks the pairs of a hook: real variable names the sandbox does
// not rely on, values that are one line of text, and each name once. It returns them tidied (never nil).
func CleanEnv(in []EnvVar) ([]EnvVar, error) {
	if len(in) > maxEnvVars {
		return nil, fmt.Errorf("%w: at most %d variables", apperr.Invalid, maxEnvVars)
	}
	out := make([]EnvVar, 0, len(in))
	seen := map[string]bool{}
	for _, v := range in {
		name := strings.TrimSpace(v.Name)
		if !envName.MatchString(name) {
			return nil, fmt.Errorf("%w: %q is not an environment variable name (letters, digits and _, not starting with a digit)", apperr.Invalid, name)
		}
		if why := refusedName(name); why != "" {
			return nil, fmt.Errorf("%w: %s", apperr.Invalid, why)
		}
		if seen[name] {
			return nil, fmt.Errorf("%w: %s is set twice in this hook", apperr.Invalid, name)
		}
		seen[name] = true
		val := strings.TrimSpace(v.Value)
		if len(val) > maxEnvValue || strings.ContainsAny(val, "\x00\n\r") {
			return nil, fmt.Errorf("%w: the value of %s must be one line of text", apperr.Invalid, name)
		}
		out = append(out, EnvVar{Name: name, Value: val})
	}
	return out, nil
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
	for _, v := range Variables {
		if v.Name == name {
			return true
		}
	}
	return false
}

// CommandEnv is the environment the "Set environment variables" hooks add to
// a command of the agent (in the project at root; "" when it has none): one
// NAME=value per variable, hook by hook, a later hook's value replacing an
// earlier one's. It is called while the command's environment is built, so
// nothing can start before it. Hooks are read from the database each time: a
// change applies to the next command.
func (e *Engine) CommandEnv(ws string, agentID, projectID int64, root string) []string {
	return CommandEnv(e.db, e.Sandbox.ProjectCache, ws, agentID, projectID, root)
}

// CommandEnv: see Engine.CommandEnv. projectCache is the sandbox's
// Config.ProjectCache.
func CommandEnv(q sqlitedb.Querier, projectCache func(root string) string, ws string, agentID, projectID int64, root string) []string {
	hooks, err := listHooks(q, `workspace_id = ? AND event = ? AND action = ? AND enabled = 1 AND (project_id = 0 OR project_id = ?)`, ws, CommandStarting, ActionSetEnv, projectID)
	if err != nil || len(hooks) == 0 {
		return nil
	}
	vars := map[string]string{"XHAOS_WORKSPACE": ws, "XHAOS_AGENT": strconv.FormatInt(agentID, 10), "XHAOS_PROJECT": strconv.FormatInt(projectID, 10)}
	if root != "" { // an agent with no folder has no project cache
		vars["XHAOS_PROJECT_ROOT"], vars["XHAOS_PROJECT_CACHE"] = root, projectCache(root)
	}
	idx := map[string]int{}
	var out []string
	made := false
	for _, h := range hooks { // oldest first: the order is the hooks' ids
		for _, v := range h.Env {
			val, ok := expand(v.Value, vars)
			if !ok {
				continue // it names the project's folder, and the agent has none
			}
			if !made && root != "" && val != v.Value && strings.Contains(v.Value, "XHAOS_PROJECT_CACHE") {
				_ = os.MkdirAll(vars["XHAOS_PROJECT_CACHE"], 0o700) // tools make what they need below it, but not above
				made = true
			}
			if i, dup := idx[v.Name]; dup {
				out[i] = v.Name + "=" + val
				continue
			}
			idx[v.Name] = len(out)
			out = append(out, v.Name+"="+val)
		}
	}
	return out
}
