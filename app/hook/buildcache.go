package hook

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// Build caches: environment variables that point a build tool's cache at a
// folder in the project's own cache, so every worktree of the project (and
// every agent in it) builds into one place instead of one per worktree.
//
// The list is data (Settings.BuildCaches, DefaultBuildCaches). Each entry is
// NAME=<project cache>/shared/<dir>; every command in the project gets them,
// unless the workspace turned sharing off. A command that needs a clean build
// sets the variable itself (CARGO_TARGET_DIR=target cargo build): the shell's
// own assignment wins over the one Xhaos passes in.

// BuildCache is one environment variable and the folder it points at, below
// the project's shared build cache folder.
type BuildCache struct {
	// Name is the variable (CARGO_TARGET_DIR).
	Name string `json:"name"`
	// Dir is the folder, relative to the shared folder (cargo-target).
	Dir string `json:"dir"`
	// Partial: when the size cap is hit, the oldest folders inside Dir may go
	// one at a time. Off: Dir is only ever removed whole, for a cache its
	// tool does not want edited by hand.
	Partial bool `json:"partial,omitempty"`
}

// DefaultBuildCaches is the list a workspace has until the owner edits it:
// caches their tools designed to be shared between processes. Not in it, on
// purpose: anything that is a per-worktree install or build tree
// (node_modules, virtualenvs, CMake build folders, .next), and tools whose
// shared cache is not safe (sccache's server is one process for the machine)
// or not documented as safe (pip, pub). Go's and npm's caches are not here
// because every project already has its own (GOCACHE, GOMODCACHE,
// npm_config_cache). See docs/hooks.md.
var DefaultBuildCaches = []BuildCache{
	{Name: "CARGO_TARGET_DIR", Dir: "cargo-target", Partial: true}, // cargo locks a build folder while it builds
	{Name: "UV_CACHE_DIR", Dir: "uv"},                              // uv: "multiple concurrent readers and writers"; never edited by hand
	{Name: "CCACHE_DIR", Dir: "ccache", Partial: true},             // ccache: made for a cache shared by many processes
}

// MaxBuildCaches bounds the list.
const MaxBuildCaches = 32

// blockedEnv are variables that decide what a command runs or where: a build
// cache never needs them.
var blockedEnv = map[string]bool{"PATH": true, "HOME": true, "TMPDIR": true, "SHELL": true, "IFS": true, "ENV": true, "BASH_ENV": true, "PWD": true}

// CleanBuildCaches checks a list: names are environment variable names, folders
// are plain relative paths inside the shared folder. It returns the list
// tidied (never nil).
func CleanBuildCaches(in []BuildCache) ([]BuildCache, error) {
	if len(in) > MaxBuildCaches {
		return nil, fmt.Errorf("%w: at most %d build caches", apperr.Invalid, MaxBuildCaches)
	}
	out := make([]BuildCache, 0, len(in))
	seen := map[string]bool{}
	for _, c := range in {
		name := strings.TrimSpace(c.Name)
		if !envName.MatchString(name) {
			return nil, fmt.Errorf("%w: %q is not an environment variable name (letters, digits and _)", apperr.Invalid, name)
		}
		upper := strings.ToUpper(name)
		if blockedEnv[upper] || strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") || strings.HasPrefix(upper, "XHAOS_") {
			return nil, fmt.Errorf("%w: %s cannot be a build cache", apperr.Invalid, name)
		}
		if seen[name] {
			return nil, fmt.Errorf("%w: %s is listed twice", apperr.Invalid, name)
		}
		seen[name] = true
		dir, err := cleanSharedDir(c.Dir)
		if err != nil {
			return nil, err
		}
		out = append(out, BuildCache{Name: name, Dir: dir, Partial: c.Partial})
	}
	return out, nil
}

var (
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	dirChars = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// cleanSharedDir: a folder inside the shared folder, one or two names deep.
func cleanSharedDir(p string) (string, error) {
	p = strings.Trim(strings.TrimSpace(strings.ReplaceAll(p, "\\", "/")), "/")
	parts := strings.Split(p, "/")
	if p == "" || len(parts) > 2 {
		return "", fmt.Errorf("%w: %q is not a folder name (one or two names, like uv or tools/uv)", apperr.Invalid, p)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || !dirChars.MatchString(part) {
			return "", fmt.Errorf("%w: %q is not a folder name inside the shared folder", apperr.Invalid, p)
		}
	}
	return strings.Join(parts, "/"), nil
}

// BuildCacheEnv is the environment a command in the project at root gets: one
// NAME=path per listed build cache, the folders made. Nothing when the folder
// is no project's, or its workspace turned sharing off. shared is the
// project's shared folder.
func BuildCacheEnv(q sqlitedb.Querier, root, shared string) []string {
	set, ok := settingsOfProject(q, root)
	if !ok || !set.ShareBuildCaches {
		return nil
	}
	var env []string
	for _, c := range set.BuildCaches {
		dir := filepath.Join(shared, filepath.FromSlash(c.Dir))
		adoptOld(shared, c.Dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			continue
		}
		env = append(env, c.Name+"="+dir)
	}
	return env
}

// adoptOld moves a Cargo target an earlier build made beside the shared
// folder (<project cache>/cargo-target) into it, once, so its builds are kept.
func adoptOld(shared, dir string) {
	if dir != "cargo-target" {
		return
	}
	old, now := filepath.Join(filepath.Dir(shared), "cargo-target"), filepath.Join(shared, dir)
	if _, err := os.Lstat(now); err == nil {
		return
	}
	if st, err := os.Lstat(old); err != nil || !st.IsDir() {
		return
	}
	if os.MkdirAll(shared, 0o700) == nil {
		_ = os.Rename(old, now)
	}
}

// quiet: a folder written to more recently than this is in use, and the
// cap leaves it alone.
const quiet = 10 * time.Minute

// TrimShared holds the project's whole shared folder (every tool's cache in
// it) to capBytes, and says what it did. The oldest folders go first: for a
// cache listed as Partial the folders inside it (debug, release, a target
// triple…), for any other the whole cache. A folder a build holds a lock on,
// or that was written in the last ten minutes, is left alone. capBytes <= 0
// means no cap.
func TrimShared(dir string, capBytes int64, list []BuildCache) (freed int64, lines []string) {
	return trimShared(dir, capBytes, list, time.Now())
}

func trimShared(dir string, capBytes int64, list []BuildCache, now time.Time) (freed int64, lines []string) {
	if capBytes <= 0 {
		return 0, nil
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return 0, nil // nothing shared yet
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, []string{dir + ": " + err.Error()}
	}
	partial := map[string]bool{}
	for _, c := range list {
		if c.Partial {
			partial[c.Dir] = true
		}
	}
	type part struct {
		path, name string
		size       int64
		at         time.Time
	}
	var parts []part
	var total int64
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		n := treeSize(p)
		total += n
		if !e.IsDir() {
			continue
		}
		if !partial[e.Name()] {
			parts = append(parts, part{path: p, name: e.Name(), size: n, at: newest(p)})
			continue
		}
		subs, err := os.ReadDir(p)
		if err != nil {
			continue
		}
		for _, s := range subs {
			if s.IsDir() {
				sp := filepath.Join(p, s.Name())
				parts = append(parts, part{path: sp, name: e.Name() + "/" + s.Name(), size: treeSize(sp), at: newest(sp)})
			}
		}
	}
	if total <= capBytes {
		return 0, nil
	}
	over := total
	sort.Slice(parts, func(i, j int) bool { return parts[i].at.Before(parts[j].at) })
	for _, p := range parts {
		if over <= capBytes {
			break
		}
		switch {
		case buildLocked(p.path):
			lines = append(lines, "shared build caches: "+p.name+" left alone, a build is running in it")
			continue
		case now.Sub(p.at) < quiet:
			lines = append(lines, "shared build caches: "+p.name+" left alone, it was written to a moment ago")
			continue
		}
		if err := os.RemoveAll(p.path); err != nil {
			lines = append(lines, "shared build caches: "+p.name+": "+err.Error())
			continue
		}
		freed += p.size
		over -= p.size
		lines = append(lines, fmt.Sprintf("shared build caches: %s (%s)", p.name, FormatBytes(p.size)))
	}
	if over > capBytes {
		lines = append(lines, fmt.Sprintf("shared build caches are still %s, over the %s cap", FormatBytes(over), FormatBytes(capBytes)))
	}
	return freed, lines
}

// newest is the latest modification time of the folder and of the entries in it.
func newest(dir string) time.Time {
	var t time.Time
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(t) {
			t = info.ModTime()
		}
		return nil
	})
	return t
}

// buildLocked reports whether a tool is working in dir (or a folder below
// it): any lock file there (cargo's .cargo-lock, uv's .lock) that another
// process holds.
func buildLocked(dir string) bool {
	locked := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || locked {
			return nil
		}
		if d.IsDir() && strings.Count(strings.TrimPrefix(p, dir), string(filepath.Separator)) > 2 {
			return fs.SkipDir // the locks sit at <dir>/<profile>/.cargo-lock or <dir>/.lock
		}
		if (d.Name() != ".cargo-lock" && d.Name() != ".lock") || d.IsDir() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			locked = true
			return nil
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return nil
	})
	return locked
}

// Notice says that something in a workspace's hook logs changed: a few bytes,
// never the rows. The page reloads the first page of that log, and only while
// it shows it.
type Notice struct {
	WorkspaceID string `json:"workspaceId"`
	Kind        string `json:"kind"` // NoticeRuns or NoticeEvents
	ID          int64  `json:"id"`   // the newest row's id
}

// What a Notice is about.
const (
	NoticeRuns   = "runs"   // a hook run was logged
	NoticeEvents = "events" // an event was stored (the developer event log)
)

// Notifier hears Notices (nothing is stored: see HookEventName in cmd/xhaos).
type Notifier func(Notice)
