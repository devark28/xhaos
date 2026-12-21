package hook

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// A project's shared Rust target (CARGO_TARGET_DIR, in the project's cache)
// grows with every branch built into it and nothing else removes anything
// from it. When a cleanup runs it holds the target to the workspace's cap
// (Settings.TargetCapGB): the oldest build folders (debug, release, a
// target-triple folder…) go first, until it fits again. A folder cargo is
// building into is left alone: cargo holds a lock on its .cargo-lock file
// for the length of a build.

// TrimTarget removes the oldest top-level folders of the target at dir until
// it holds at most capBytes, and says what it did. capBytes <= 0 means no cap.
func TrimTarget(dir string, capBytes int64) (freed int64, lines []string) {
	if capBytes <= 0 {
		return 0, nil
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return 0, nil // no shared target yet
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, []string{dir + ": " + err.Error()}
	}
	type part struct {
		path string
		size int64
		at   time.Time
	}
	var parts []part
	var total int64
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		n := treeSize(p)
		if e.Type().IsRegular() {
			if info, err := e.Info(); err == nil {
				n = info.Size()
			}
		}
		total += n
		if !e.IsDir() {
			continue // cargo's own small files stay
		}
		parts = append(parts, part{path: p, size: n, at: newest(p)})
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
		name := filepath.Base(p.path)
		if buildLocked(p.path) {
			lines = append(lines, "shared target: "+name+" left alone, a build is running in it")
			continue
		}
		if err := os.RemoveAll(p.path); err != nil {
			lines = append(lines, "shared target: "+name+": "+err.Error())
			continue
		}
		freed += p.size
		over -= p.size
		lines = append(lines, fmt.Sprintf("shared target: %s (%s)", name, FormatBytes(p.size)))
	}
	if over > capBytes {
		lines = append(lines, fmt.Sprintf("shared target is still %s, over the %s cap", FormatBytes(over), FormatBytes(capBytes)))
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

// buildLocked reports whether cargo is building in dir (or a folder below
// it): any .cargo-lock file there that another process holds.
func buildLocked(dir string) bool {
	locked := false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || locked {
			return nil
		}
		if d.IsDir() && strings.Count(strings.TrimPrefix(p, dir), string(filepath.Separator)) > 2 {
			return fs.SkipDir // the locks sit at <dir>/<profile>/.cargo-lock
		}
		if d.Name() != ".cargo-lock" || d.IsDir() {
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
