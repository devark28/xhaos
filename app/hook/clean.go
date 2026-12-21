package hook

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/tool"
)

// CleanResult is what Clean did.
type CleanResult struct {
	Freed   int64    // bytes removed
	Cleaned []string // cache folders removed (relative to their worktree: "<worktree>: <folder>")
	Skipped []string // worktrees or folders left alone, each with the reason
}

// Summary is the result in a line or two, for the run log.
func (r CleanResult) Summary() string {
	var b strings.Builder
	if len(r.Cleaned) == 0 {
		b.WriteString("Nothing to clean.")
	} else {
		fmt.Fprintf(&b, "Removed %d cache folder(s), freed %s:\n%s", len(r.Cleaned), FormatBytes(r.Freed), strings.Join(r.Cleaned, "\n"))
	}
	if len(r.Skipped) > 0 {
		b.WriteString("\nLeft alone:\n" + strings.Join(r.Skipped, "\n"))
	}
	return b.String()
}

// FormatBytes writes n as 1.5 GB.
func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// maxDepth is how deep below a worktree's root Clean looks for cache folders
// (a monorepo keeps its crates and packages a few folders down).
const maxDepth = 4

// Clean removes build caches from the given worktrees, and only from them.
//
// It never touches anything else. Each worktree must be inside the project
// at projectRoot, must still be a linked git worktree (IsLinkedWorktree), and
// must not be one skip names (another live agent works there; skip returns
// why). Inside it only the folders named by caches are removed, and only when
// each of them:
//
//   - is a real folder, not a symlink, reached without crossing a symlink;
//   - sits beside the file it Requires (target beside Cargo.toml), if any;
//   - is ignored by git, and holds no file git tracks: source, and anything
//     the owner has not told git to ignore, is not a cache.
//
// Other worktrees and repositories nested in the worktree are not entered.
func Clean(ctx context.Context, projectRoot string, worktrees []string, caches []CachePath, skip func(worktree string) string) CleanResult {
	var res CleanResult
	root, err := filepath.EvalSymlinks(projectRoot)
	if err != nil {
		res.Skipped = append(res.Skipped, "the project folder is not readable: "+err.Error())
		return res
	}
	for _, wt := range worktrees {
		if reason := cleanWorktree(ctx, root, wt, caches, skip, &res); reason != "" {
			res.Skipped = append(res.Skipped, wt+": "+reason)
		}
	}
	return res
}

func cleanWorktree(ctx context.Context, root, wt string, caches []CachePath, skip func(string) string, res *CleanResult) string {
	if !filepath.IsAbs(wt) || filepath.Clean(wt) != wt {
		return "not an absolute, clean path"
	}
	info, err := os.Lstat(wt)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "already gone"
	case err != nil:
		return err.Error()
	case !info.IsDir():
		return "not a folder"
	}
	real, err := filepath.EvalSymlinks(wt)
	if err != nil {
		return err.Error()
	}
	if !within(root, real) {
		return "not inside the project"
	}
	if !IsLinkedWorktree(real) {
		return "not a linked git worktree"
	}
	if skip != nil {
		if why := skip(wt); why != "" {
			return why
		}
	}
	var found []candidate
	_ = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		for _, f := range found {
			if f.abs == p {
				return fs.SkipDir // a cache's own contents are not searched
			}
		}
		rel, _ := filepath.Rel(real, p)
		depth := 0
		if rel != "." {
			depth = strings.Count(rel, string(filepath.Separator)) + 1
		}
		if p != real {
			// Another repository or worktree, the repository's data, and
			// dependency folders are not entered.
			switch d.Name() {
			case ".git", "node_modules":
				return fs.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
				return fs.SkipDir
			}
		}
		for _, c := range caches {
			cp := filepath.Join(p, filepath.FromSlash(c.Path))
			if st, err := os.Lstat(cp); err == nil {
				found = append(found, candidate{dir: p, abs: cp, cache: c, mode: st.Mode()})
			}
		}
		if depth >= maxDepth {
			return fs.SkipDir
		}
		return nil
	})
	for _, c := range found {
		rel, _ := filepath.Rel(real, c.abs)
		label := wt + ": " + filepath.ToSlash(rel)
		if why := c.refuse(ctx, root, real); why != "" {
			res.Skipped = append(res.Skipped, label+": "+why)
			continue
		}
		n := treeSize(c.abs)
		if err := os.RemoveAll(c.abs); err != nil {
			res.Skipped = append(res.Skipped, label+": "+err.Error())
			continue
		}
		res.Freed += n
		res.Cleaned = append(res.Cleaned, label+" ("+FormatBytes(n)+")")
	}
	return ""
}

type candidate struct {
	dir   string // the folder it sits in
	abs   string
	cache CachePath
	mode  fs.FileMode
}

// refuse says why the folder must stay ("" when it may go).
func (c candidate) refuse(ctx context.Context, project, worktree string) string {
	if c.mode&fs.ModeSymlink != 0 || !c.mode.IsDir() {
		return "not a plain folder"
	}
	// The walk went through real folders only, but check the whole path again.
	if real, err := filepath.EvalSymlinks(c.abs); err != nil || real != c.abs {
		return "reached through a symlink"
	}
	if !within(worktree, c.abs) {
		return "outside the worktree"
	}
	if c.cache.Requires != "" {
		st, err := os.Lstat(filepath.Join(c.dir, c.cache.Requires))
		if err != nil || st.IsDir() {
			return "no " + c.cache.Requires + " beside it, so it is not a build cache"
		}
	}
	rel, _ := filepath.Rel(worktree, c.abs)
	rel = filepath.ToSlash(rel)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if code, _, err := runGit(ctx, project, worktree, "check-ignore", "-q", "--", rel); err != nil {
		return "git could not be asked: " + err.Error()
	} else if code != 0 {
		return "git does not ignore it, so it may be the owner's"
	}
	code, out, err := runGit(ctx, project, worktree, "ls-files", "--", rel)
	switch {
	case err != nil:
		return "git could not be asked: " + err.Error()
	case code != 0:
		return "git could not list its files"
	case strings.TrimSpace(out) != "":
		return "git tracks files in it"
	}
	return ""
}

// runGit runs git read-only in dir, with the settings that keep a repository
// the agent made from running a program (tool.GitSafeCommand).
func runGit(ctx context.Context, project, dir string, args ...string) (code int, out string, err error) {
	cmd := tool.GitSafeCommand(ctx, project, dir, args...)
	b, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(b), nil
	}
	return 0, string(b), err
}

// treeSize adds up the sizes of the files under dir, without following links.
func treeSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}
