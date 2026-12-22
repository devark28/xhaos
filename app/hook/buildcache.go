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
)

// A project's cache folders (in the project's cache in the sandbox folder,
// <data>/sandbox/projects/<project>-<hash>) that the owner points tools at
// with Settings → Command environment (package cmdenv) grow with every branch
// built into them, and nothing else removes anything from them. When a
// cleanup runs, the folders the owner lists under $XHAOS_PROJECT_CACHE in Settings
// → Build caches are held to the workspace's cap (Settings.BuildCapGB): the
// oldest folders go first, until they fit again.

// ProjectCachePrefix starts a cache folder entry that is in the project's
// cache, not in a worktree: the same $XHAOS_PROJECT_CACHE a Command environment
// value uses. ${XHAOS_PROJECT_CACHE} is read too and saved in this form.
const ProjectCachePrefix = "$XHAOS_PROJECT_CACHE"

// inProjectCache says whether an entry names a folder in the project's cache,
// and returns it as the saved form with the prefix, a slash and the rest.
func inProjectCache(entry string) (string, bool) {
	entry = strings.TrimSpace(entry)
	if rest, ok := strings.CutPrefix(entry, "${XHAOS_PROJECT_CACHE}"); ok {
		return ProjectCachePrefix + rest, true
	}
	if rest, ok := strings.CutPrefix(entry, ProjectCachePrefix); ok && !strings.HasPrefix(rest, "_") && (rest == "" || !isNameChar(rest[0])) {
		return ProjectCachePrefix + rest, true
	}
	return "", false
}

func isNameChar(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// ProjectCacheDir is the folder a cache list entry names inside the project's
// cache folder, and whether the entry is one.
func ProjectCacheDir(cacheRoot, entry string) (string, bool) {
	rest, ok := strings.CutPrefix(entry, ProjectCachePrefix+"/")
	if !ok {
		return "", false
	}
	return filepath.Join(cacheRoot, filepath.FromSlash(rest)), true
}

// cleanProjectCachePath checks an entry under $XHAOS_PROJECT_CACHE: one or two
// plain folder names, and not the folder that holds the project's HOME.
func cleanProjectCachePath(p string) (string, error) {
	if canon, ok := inProjectCache(p); ok {
		p = canon
	}
	p = strings.TrimSuffix(strings.TrimSpace(p), "/")
	rest, ok := strings.CutPrefix(p, ProjectCachePrefix+"/")
	parts := strings.Split(rest, "/")
	if !ok || len(parts) > 2 {
		return "", fmt.Errorf("%w: %q is not a folder in the project's cache (one or two names, like $XHAOS_PROJECT_CACHE/cargo-target)", apperr.Invalid, p)
	}
	for _, part := range parts {
		if part == "." || part == ".." || !dirChars.MatchString(part) {
			return "", fmt.Errorf("%w: %q is not a folder name inside the project's cache", apperr.Invalid, p)
		}
	}
	if parts[0] == "home" {
		return "", fmt.Errorf("%w: %q holds the project's HOME and cannot be a cache folder", apperr.Invalid, p)
	}
	return p, nil
}

var dirChars = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// quiet: a folder written to more recently than this is in use, and the
// cap leaves it alone.
const quiet = 10 * time.Minute

// TrimProjectCaches holds the project cache folders in entries (those under
// $XHAOS_PROJECT_CACHE; any other entry is skipped) to capBytes together, and says
// what it did. The oldest folders go first: for an entry the owner marked
// Whole, the whole folder; for any other, the folders inside it (debug,
// release, a target triple…). A folder a build holds a lock on, or that was
// written to in the last ten minutes, is left alone. capBytes <= 0 means no cap.
func TrimProjectCaches(cacheRoot string, entries []CachePath, capBytes int64) (freed int64, lines []string) {
	return trimProjectCaches(cacheRoot, entries, capBytes, time.Now())
}

func trimProjectCaches(cacheRoot string, entries []CachePath, capBytes int64, now time.Time) (freed int64, lines []string) {
	if capBytes <= 0 {
		return 0, nil
	}
	type part struct {
		path, name string
		size       int64
		at         time.Time
	}
	var parts []part
	var total int64
	seen := map[string]bool{}
	for _, e := range entries {
		dir, ok := ProjectCacheDir(cacheRoot, e.Path)
		if !ok || seen[dir] {
			continue
		}
		seen[dir] = true
		if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
			continue // nothing there yet, or not a real folder
		}
		name := strings.TrimPrefix(e.Path, ProjectCachePrefix+"/")
		total += treeSize(dir)
		if e.Whole {
			parts = append(parts, part{path: dir, name: name, size: treeSize(dir), at: newest(dir)})
			continue
		}
		subs, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, s := range subs {
			if s.IsDir() {
				sp := filepath.Join(dir, s.Name())
				parts = append(parts, part{path: sp, name: name + "/" + s.Name(), size: treeSize(sp), at: newest(sp)})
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
			lines = append(lines, "project cache: "+p.name+" left alone, a build is running in it")
			continue
		case now.Sub(p.at) < quiet:
			lines = append(lines, "project cache: "+p.name+" left alone, it was written to a moment ago")
			continue
		}
		if err := os.RemoveAll(p.path); err != nil {
			lines = append(lines, "project cache: "+p.name+": "+err.Error())
			continue
		}
		freed += p.size
		over -= p.size
		lines = append(lines, fmt.Sprintf("project cache: %s (%s)", p.name, FormatBytes(p.size)))
	}
	if over > capBytes {
		lines = append(lines, fmt.Sprintf("the listed project cache folders are still %s, over the %s cap", FormatBytes(over), FormatBytes(capBytes)))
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
	// Text and AgentID (NoticeNotify): the line to show, and the agent it is about.
	Text    string `json:"text,omitempty"`
	AgentID int64  `json:"agentId,omitempty"`
}

// What a Notice is about.
const (
	NoticeRuns   = "runs"   // a hook run was logged
	NoticeEvents = "events" // an event was stored (the developer event log)
	NoticeNotify = "notify" // a notify hook ran: the page shows Text
)

// Notifier hears Notices (nothing is stored: see HookEventName in cmd/xhaos).
type Notifier func(Notice)
