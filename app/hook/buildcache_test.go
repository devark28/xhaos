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
	for d := filepath.Dir(p); !strings.HasSuffix(d, "shared") && d != "/"; d = filepath.Dir(d) {
		os.Chtimes(d, at, at)
	}
}

var cargoPartial = []BuildCache{{Name: "CARGO_TARGET_DIR", Dir: "cargo-target", Partial: true}}

func TestTrimSharedRemovesTheOldestFoldersFirst(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	now := time.Now()
	sparse(t, filepath.Join(dir, "cargo-target/debug/a"), 400, now.Add(-72*time.Hour))
	sparse(t, filepath.Join(dir, "cargo-target/release/b"), 400, now.Add(-48*time.Hour))
	sparse(t, filepath.Join(dir, "cargo-target/x86_64-unknown-linux-gnu/debug/c"), 400, now.Add(-time.Hour))
	write(t, filepath.Join(dir, "cargo-target/CACHEDIR.TAG"), "Signature: 8a477f597d28d172789f06886806bc55\n")

	if freed, lines := TrimShared(dir, 2000, cargoPartial); freed != 0 || len(lines) != 0 {
		t.Fatalf("under the cap: %d %v", freed, lines)
	}
	if freed, _ := TrimShared(dir, 0, cargoPartial); freed != 0 {
		t.Fatal("no cap means no trimming")
	}
	freed, lines := TrimShared(dir, 900, cargoPartial)
	if freed != 400 || len(lines) != 1 || exists(filepath.Join(dir, "cargo-target/debug")) {
		t.Fatalf("freed %d, %v", freed, lines)
	}
	for _, keep := range []string{"cargo-target/release/b", "cargo-target/x86_64-unknown-linux-gnu/debug/c", "cargo-target/CACHEDIR.TAG"} {
		if !exists(filepath.Join(dir, keep)) {
			t.Errorf("%s was removed", keep)
		}
	}
	// A cap that nothing can meet leaves the tool's own files and says so.
	freed, lines = TrimShared(dir, 10, cargoPartial)
	if freed != 800 || exists(filepath.Join(dir, "cargo-target/release")) || !exists(filepath.Join(dir, "cargo-target/CACHEDIR.TAG")) || len(lines) < 3 {
		t.Fatalf("freed %d, %v", freed, lines)
	}
}

// The cap is one number for the whole shared folder: the oldest folder goes
// whichever tool owns it, a tool not listed as Partial goes whole, and a
// folder of a tool nobody lists any more is still counted.
func TestTrimSharedCapsAllToolsTogether(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	now := time.Now()
	sparse(t, filepath.Join(dir, "uv/wheels-v5/a"), 300, now.Add(-96*time.Hour))
	sparse(t, filepath.Join(dir, "uv/archive-v0/b"), 300, now.Add(-90*time.Hour))
	sparse(t, filepath.Join(dir, "cargo-target/debug/c"), 500, now.Add(-48*time.Hour))
	sparse(t, filepath.Join(dir, "ccache/0/d"), 200, now.Add(-24*time.Hour))
	sparse(t, filepath.Join(dir, "gone-tool/x/e"), 300, now.Add(-30*time.Hour))
	list := []BuildCache{{Name: "UV_CACHE_DIR", Dir: "uv"}, {Name: "CARGO_TARGET_DIR", Dir: "cargo-target", Partial: true}, {Name: "CCACHE_DIR", Dir: "ccache", Partial: true}}
	// 1600 bytes in all; a cap of 1000: uv's folders are the oldest, and as
	// uv is not Partial it goes whole (600) before anything else is touched.
	freed, lines := TrimShared(dir, 1000, list)
	if freed != 600 || exists(filepath.Join(dir, "uv")) {
		t.Fatalf("freed %d, %v", freed, lines)
	}
	for _, keep := range []string{"cargo-target/debug/c", "ccache/0/d", "gone-tool/x/e"} {
		if !exists(filepath.Join(dir, keep)) {
			t.Errorf("%s was removed", keep)
		}
	}
	if !strings.Contains(strings.Join(lines, "\n"), "uv") {
		t.Fatalf("the log should name what went: %v", lines)
	}
	// A smaller cap goes on to the next oldest, across tools.
	freed, _ = TrimShared(dir, 400, list)
	if freed != 800 {
		t.Fatalf("freed %d", freed)
	}
	if exists(filepath.Join(dir, "cargo-target/debug")) || exists(filepath.Join(dir, "gone-tool")) || !exists(filepath.Join(dir, "ccache/0/d")) {
		t.Fatalf("wrong folders left")
	}
}

func TestTrimSharedLeavesABuildInProgressAndFreshFolders(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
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
	freed, lines := TrimShared(dir, 1100, cargoPartial)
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

func TestTrimSharedWithoutAFolderIsANoOp(t *testing.T) {
	if freed, lines := TrimShared(filepath.Join(t.TempDir(), "none"), 1, nil); freed != 0 || len(lines) != 0 {
		t.Fatalf("%d %v", freed, lines)
	}
}

func TestCleanBuildCaches(t *testing.T) {
	got, err := CleanBuildCaches([]BuildCache{{Name: " UV_CACHE_DIR ", Dir: "/uv/"}, {Name: "X_DIR", Dir: "tools/x", Partial: true}})
	if err != nil || len(got) != 2 || got[0] != (BuildCache{Name: "UV_CACHE_DIR", Dir: "uv"}) || got[1].Dir != "tools/x" || !got[1].Partial {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := CleanBuildCaches(nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty list: %#v %v", got, err)
	}
	for name, bad := range map[string]BuildCache{
		"empty name":     {Name: "", Dir: "a"},
		"bad name":       {Name: "A-B", Dir: "a"},
		"equals sign":    {Name: "A=B", Dir: "a"},
		"PATH":           {Name: "PATH", Dir: "a"},
		"preload":        {Name: "LD_PRELOAD", Dir: "a"},
		"our variable":   {Name: "XHAOS_SANDBOX", Dir: "a"},
		"no folder":      {Name: "A", Dir: ""},
		"dot dot":        {Name: "A", Dir: "../x"},
		"dot dot inside": {Name: "A", Dir: "a/../.."},
		"too deep":       {Name: "A", Dir: "a/b/c"},
		"strange chars":  {Name: "A", Dir: "a b"},
		"dot":            {Name: "A", Dir: "."},
	} {
		if _, err := CleanBuildCaches([]BuildCache{bad}); !errors.Is(err, apperr.Invalid) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
	if _, err := CleanBuildCaches([]BuildCache{{Name: "A", Dir: "a"}, {Name: "A", Dir: "b"}}); err == nil {
		t.Error("a name listed twice was accepted")
	}
}
