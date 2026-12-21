package hook

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/apperr"
)

func sparse(t *testing.T, p string, n int64, at time.Time) {
	t.Helper()
	write(t, p, "")
	if err := os.Truncate(p, n); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(p, at, at)
	for d := filepath.Dir(p); !strings.HasSuffix(d, "cache") && d != "/"; d = filepath.Dir(d) {
		os.Chtimes(d, at, at)
	}
}

var cargo = []CachePath{{Path: "$XHAOS_PROJECT_CACHE/cargo-target"}}

// cacheDir is a fake project cache folder (the real one ends in <project>-<hash>).
func cacheDir(t *testing.T) string { return filepath.Join(t.TempDir(), "cache") }

func TestTrimProjectCachesRemovesTheOldestFoldersFirst(t *testing.T) {
	dir := cacheDir(t)
	now := time.Now()
	sparse(t, filepath.Join(dir, "cargo-target/debug/a"), 400, now.Add(-72*time.Hour))
	sparse(t, filepath.Join(dir, "cargo-target/release/b"), 400, now.Add(-48*time.Hour))
	sparse(t, filepath.Join(dir, "cargo-target/x86_64-unknown-linux-gnu/debug/c"), 400, now.Add(-time.Hour))
	write(t, filepath.Join(dir, "cargo-target/CACHEDIR.TAG"), "Signature: 8a477f597d28d172789f06886806bc55\n")

	if freed, lines := TrimProjectCaches(dir, cargo, 2000); freed != 0 || len(lines) != 0 {
		t.Fatalf("under the cap: %d %v", freed, lines)
	}
	if freed, _ := TrimProjectCaches(dir, cargo, 0); freed != 0 {
		t.Fatal("no cap means no trimming")
	}
	freed, lines := TrimProjectCaches(dir, cargo, 900)
	if freed != 400 || len(lines) != 1 || exists(filepath.Join(dir, "cargo-target/debug")) {
		t.Fatalf("freed %d, %v", freed, lines)
	}
	for _, keep := range []string{"cargo-target/release/b", "cargo-target/x86_64-unknown-linux-gnu/debug/c", "cargo-target/CACHEDIR.TAG"} {
		if !exists(filepath.Join(dir, keep)) {
			t.Errorf("%s was removed", keep)
		}
	}
	// A cap that nothing can meet leaves the tool's own files and says so.
	freed, lines = TrimProjectCaches(dir, cargo, 10)
	if freed != 800 || exists(filepath.Join(dir, "cargo-target/release")) || !exists(filepath.Join(dir, "cargo-target/CACHEDIR.TAG")) || len(lines) < 3 {
		t.Fatalf("freed %d, %v", freed, lines)
	}
}

// The cap is one number for every listed folder: the oldest folder goes
// whichever list entry holds it, an entry marked Whole goes in one piece,
// and a folder nobody lists is not counted and never touched.
func TestTrimProjectCachesCapsTheListedFoldersTogether(t *testing.T) {
	dir := cacheDir(t)
	now := time.Now()
	sparse(t, filepath.Join(dir, "uv/wheels-v5/a"), 300, now.Add(-96*time.Hour))
	sparse(t, filepath.Join(dir, "uv/archive-v0/b"), 300, now.Add(-90*time.Hour))
	sparse(t, filepath.Join(dir, "cargo-target/debug/c"), 500, now.Add(-48*time.Hour))
	sparse(t, filepath.Join(dir, "ccache/0/d"), 200, now.Add(-24*time.Hour))
	sparse(t, filepath.Join(dir, "not-listed/x/e"), 9000, now.Add(-300*time.Hour))
	list := []CachePath{{Path: "$XHAOS_PROJECT_CACHE/uv", Whole: true}, {Path: "$XHAOS_PROJECT_CACHE/cargo-target"}, {Path: "$XHAOS_PROJECT_CACHE/ccache"}, {Path: "node_modules/.cache"}}
	// 1300 bytes listed; a cap of 800: uv's folders are the oldest, and as uv
	// is Whole it goes in one piece (600) before anything else is touched.
	freed, lines := TrimProjectCaches(dir, list, 800)
	if freed != 600 || exists(filepath.Join(dir, "uv")) {
		t.Fatalf("freed %d, %v", freed, lines)
	}
	for _, keep := range []string{"cargo-target/debug/c", "ccache/0/d", "not-listed/x/e"} {
		if !exists(filepath.Join(dir, keep)) {
			t.Errorf("%s was removed", keep)
		}
	}
	if !strings.Contains(strings.Join(lines, "\n"), "uv") {
		t.Fatalf("the log should name what went: %v", lines)
	}
	// A smaller cap goes on to the next oldest, across entries.
	freed, _ = TrimProjectCaches(dir, list, 300)
	if freed != 500 || exists(filepath.Join(dir, "cargo-target/debug")) || !exists(filepath.Join(dir, "ccache/0/d")) || !exists(filepath.Join(dir, "not-listed/x/e")) {
		t.Fatalf("freed %d", freed)
	}
}

func TestTrimProjectCachesLeavesABuildInProgressAndFreshFolders(t *testing.T) {
	dir := cacheDir(t)
	old := time.Now().Add(-72 * time.Hour)
	sparse(t, filepath.Join(dir, "cargo-target/debug/a"), 500, old)
	sparse(t, filepath.Join(dir, "cargo-target/release/b"), 500, time.Now().Add(-2*time.Hour))
	sparse(t, filepath.Join(dir, "cargo-target/fresh/c"), 500, time.Now())
	write(t, filepath.Join(dir, "cargo-target/debug/.cargo-lock"), "")
	f, err := os.Open(filepath.Join(dir, "cargo-target/debug/.cargo-lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { // cargo's build lock
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(dir, "cargo-target/debug"), old, old)
	freed, lines := TrimProjectCaches(dir, cargo, 1100)
	if !exists(filepath.Join(dir, "cargo-target/debug/a")) {
		t.Fatalf("a folder under a running build was removed: %d %v", freed, lines)
	}
	if !exists(filepath.Join(dir, "cargo-target/fresh/c")) {
		t.Fatalf("a folder written a moment ago was removed: %d %v", freed, lines)
	}
	if exists(filepath.Join(dir, "cargo-target/release")) {
		t.Fatalf("the other folder should go to meet the cap: %d %v", freed, lines)
	}
}

func TestTrimProjectCachesWithoutAFolderIsANoOp(t *testing.T) {
	if freed, lines := TrimProjectCaches(filepath.Join(t.TempDir(), "none"), cargo, 1); freed != 0 || len(lines) != 0 {
		t.Fatalf("%d %v", freed, lines)
	}
}

// A symlink in place of a listed folder is not followed out of the cache.
func TestTrimProjectCachesDoesNotFollowASymlink(t *testing.T) {
	dir, outside := cacheDir(t), t.TempDir()
	sparse(t, filepath.Join(outside, "x/a"), 5000, time.Now().Add(-72*time.Hour))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "cargo-target")); err != nil {
		t.Fatal(err)
	}
	TrimProjectCaches(dir, cargo, 1)
	if !exists(filepath.Join(outside, "x/a")) {
		t.Fatal("followed a symlink out of the cache")
	}
}

func TestCleanProjectCachePath(t *testing.T) {
	for in, want := range map[string]string{"$XHAOS_PROJECT_CACHE/cargo-target": "$XHAOS_PROJECT_CACHE/cargo-target", " $XHAOS_PROJECT_CACHE/tools/uv/ ": "$XHAOS_PROJECT_CACHE/tools/uv", "${XHAOS_PROJECT_CACHE}/uv": "$XHAOS_PROJECT_CACHE/uv"} {
		if got, err := cleanProjectCachePath(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"$XHAOS_PROJECT_CACHE", "$XHAOS_PROJECT_CACHE/", "$XHAOS_PROJECT_CACHE/..", "$XHAOS_PROJECT_CACHE/a/../b", "$XHAOS_PROJECT_CACHE/a/b/c", "$XHAOS_PROJECT_CACHE/a b", "$XHAOS_PROJECT_CACHE/home", "$XHAOS_PROJECT_CACHE/home/x", "$XHAOS_PROJECT_CACHE//x", "$XHAOS_PROJECT_CACHEX/a", "$HOME/x", "cargo-target", "/etc"} {
		if _, err := cleanProjectCachePath(bad); !errors.Is(err, apperr.Invalid) {
			t.Errorf("%q accepted (%v)", bad, err)
		}
	}
}
