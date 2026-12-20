package hook

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// repo makes a project folder that is a git repo with a Rust crate, its
// target folder ignored, and returns it (symlinks resolved).
func repo(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git(t, root, "init", "-q", "-b", "main")
	write(t, filepath.Join(root, "Cargo.toml"), "[package]\nname = \"x\"\n")
	write(t, filepath.Join(root, "src/main.rs"), "fn main() {}\n")
	write(t, filepath.Join(root, ".gitignore"), "target/\n.worktrees/\n")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "init")
	return root
}

func worktree(t *testing.T, root, name string) string {
	t.Helper()
	wt := filepath.Join(root, ".worktrees", name)
	git(t, root, "worktree", "add", "-q", "-b", name, wt)
	return wt
}

func TestCleanRemovesOnlyIgnoredCachesOfTheGivenWorktrees(t *testing.T) {
	root := repo(t)
	mine, other := worktree(t, root, "mine"), worktree(t, root, "other")
	for _, wt := range []string{mine, other, root} {
		write(t, filepath.Join(wt, "target/debug/big.bin"), strings.Repeat("x", 4096))
	}
	// Not caches: an uncommitted edit, a new untracked file, committed source.
	write(t, filepath.Join(mine, "src/main.rs"), "fn main() { /* edited, uncommitted */ }\n")
	write(t, filepath.Join(mine, "notes.txt"), "mine\n")
	// A node cache folder git does not ignore: it may be the owner's.
	write(t, filepath.Join(mine, "node_modules/.cache/x"), "y")

	res := Clean(context.Background(), root, []string{mine}, DefaultCaches, nil)

	if exists(filepath.Join(mine, "target")) {
		t.Errorf("the worktree's target was not removed: %+v", res)
	}
	if res.Freed != 4096 {
		t.Errorf("freed = %d, want 4096", res.Freed)
	}
	for _, keep := range []string{
		filepath.Join(other, "target/debug/big.bin"), // another worktree
		filepath.Join(root, "target/debug/big.bin"),  // the main checkout
		filepath.Join(mine, "src/main.rs"),
		filepath.Join(mine, "notes.txt"),
		filepath.Join(mine, "Cargo.toml"),
		filepath.Join(mine, "node_modules/.cache/x"), // not ignored by git
		filepath.Join(mine, ".git"),
	} {
		if !exists(keep) {
			t.Errorf("%s was removed", keep)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(mine, "src/main.rs")); !strings.Contains(string(b), "uncommitted") {
		t.Error("an uncommitted edit was lost")
	}
	if !strings.Contains(strings.Join(res.Skipped, "\n"), "does not ignore") {
		t.Errorf("the unignored node cache was not reported: %v", res.Skipped)
	}
}

func TestCleanRefusesWhatIsNotAnAgentsWorktree(t *testing.T) {
	root := repo(t)
	write(t, filepath.Join(root, "target/a"), "x")
	outside := repo(t)
	outsideWT := worktree(t, outside, "w")
	write(t, filepath.Join(outsideWT, "target/a"), "x")
	linked := worktree(t, root, "linked")
	write(t, filepath.Join(linked, "target/a"), "x")
	if err := os.Symlink(outsideWT, filepath.Join(root, ".worktrees", "sneaky")); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(root, "plain")
	write(t, filepath.Join(plain, "Cargo.toml"), "")
	write(t, filepath.Join(plain, "target/a"), "x")

	res := Clean(context.Background(), root, []string{
		root,                                     // the main checkout
		outsideWT,                                // another project's worktree
		filepath.Join(root, ".worktrees/sneaky"), // a symlink to it
		plain,                                    // a folder that is no worktree
		root + "/.worktrees/../.worktrees/linked", // not a clean path
		"relative/path",
		filepath.Join(root, "gone"),
	}, DefaultCaches, nil)

	if res.Freed != 0 || len(res.Cleaned) != 0 {
		t.Fatalf("cleaned something it should not: %+v", res)
	}
	for _, p := range []string{filepath.Join(root, "target/a"), filepath.Join(outsideWT, "target/a"), filepath.Join(linked, "target/a"), filepath.Join(plain, "target/a")} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
	if len(res.Skipped) != 7 {
		t.Errorf("skipped = %d, want 7:\n%s", len(res.Skipped), strings.Join(res.Skipped, "\n"))
	}
}

func TestCleanLeavesTrackedAndSymlinkedCaches(t *testing.T) {
	root := repo(t)
	wt := worktree(t, root, "w")
	// A target folder with a file git tracks (force-added).
	write(t, filepath.Join(wt, "target/tracked.txt"), "keep me")
	git(t, wt, "add", "-f", "target/tracked.txt")
	// The same name as a symlink to elsewhere, in a nested crate.
	elsewhere := t.TempDir()
	write(t, filepath.Join(elsewhere, "precious"), "x")
	write(t, filepath.Join(wt, "crates/b/Cargo.toml"), "")
	if err := os.Symlink(elsewhere, filepath.Join(wt, "crates/b/target")); err != nil {
		t.Fatal(err)
	}
	// And a target with no Cargo.toml beside it (a Maven build, say).
	write(t, filepath.Join(wt, "java/target/app.jar"), "x")

	res := Clean(context.Background(), root, []string{wt}, DefaultCaches, nil)

	if len(res.Cleaned) != 0 {
		t.Errorf("cleaned %v", res.Cleaned)
	}
	for _, p := range []string{filepath.Join(wt, "target/tracked.txt"), filepath.Join(elsewhere, "precious"), filepath.Join(wt, "java/target/app.jar")} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestCleanFindsNestedCratesAndHonoursSkip(t *testing.T) {
	root := repo(t)
	a, b := worktree(t, root, "a"), worktree(t, root, "b")
	write(t, filepath.Join(a, "crates/x/Cargo.toml"), "")
	write(t, filepath.Join(a, "crates/x/target/o"), "12345")
	write(t, filepath.Join(a, "target/o"), "1")
	write(t, filepath.Join(b, "target/o"), "1")
	// target/ is ignored from the root only; crates/x/target needs its own rule.
	write(t, filepath.Join(a, ".gitignore"), "target/\n")
	git(t, a, "add", ".gitignore")

	res := Clean(context.Background(), root, []string{a, b}, DefaultCaches, func(wt string) string {
		if wt == b {
			return "agent #9, still alive, made it too"
		}
		return ""
	})
	if exists(filepath.Join(a, "target")) || exists(filepath.Join(a, "crates/x/target")) {
		t.Errorf("nested caches stayed: %+v", res)
	}
	if !exists(filepath.Join(b, "target/o")) {
		t.Error("a worktree another agent uses was cleaned")
	}
	if res.Freed != 6 {
		t.Errorf("freed = %d, want 6", res.Freed)
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1536: "1.5 KB", 56 << 30: "56.0 GB"} {
		if got := FormatBytes(n); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestCleanLooksAtMostFourFoldersDeepAndOnlyForIgnoredNames(t *testing.T) {
	root := repo(t)
	wt := worktree(t, root, "deep")
	write(t, filepath.Join(wt, ".gitignore"), ".cache/\n")
	git(t, wt, "add", ".gitignore")
	git(t, wt, "commit", "-q", "-m", "ignore")
	deep4 := filepath.Join(wt, "a/b/c/d/.cache")
	deep5 := filepath.Join(wt, "a/b/c/d/e/.cache")
	listed := filepath.Join(wt, "pkg/.cache")
	unlisted := filepath.Join(wt, "pkg/.other")
	for _, p := range []string{deep4, deep5, listed, unlisted} {
		write(t, filepath.Join(p, "f.bin"), "x")
	}
	res := Clean(context.Background(), root, []string{wt}, []CachePath{{Path: ".cache"}}, nil)
	if exists(deep4) || exists(listed) {
		t.Errorf("caches within four folders stayed: %+v", res)
	}
	if !exists(deep5) {
		t.Error("a folder five levels down was searched")
	}
	if !exists(unlisted) {
		t.Error("a folder that is not on the list was removed")
	}
}
