package hook

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func sparse(t *testing.T, p string, n int64, at time.Time) {
	t.Helper()
	write(t, p, "")
	if err := os.Truncate(p, n); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(p, at, at)
	os.Chtimes(filepath.Dir(p), at, at)
}

func TestTrimTargetRemovesTheOldestFoldersFirst(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cargo-target")
	now := time.Now()
	sparse(t, filepath.Join(dir, "debug/a"), 400, now.Add(-72*time.Hour))
	sparse(t, filepath.Join(dir, "release/b"), 400, now.Add(-48*time.Hour))
	sparse(t, filepath.Join(dir, "x86_64-unknown-linux-gnu/debug/c"), 400, now.Add(-time.Hour))
	write(t, filepath.Join(dir, "CACHEDIR.TAG"), "Signature: 8a477f597d28d172789f06886806bc55\n")

	if freed, lines := TrimTarget(dir, 2000); freed != 0 || len(lines) != 0 {
		t.Fatalf("under the cap: %d %v", freed, lines)
	}
	if freed, _ := TrimTarget(dir, 0); freed != 0 {
		t.Fatal("no cap means no trimming")
	}
	freed, lines := TrimTarget(dir, 900)
	if freed != 400 || len(lines) != 1 || exists(filepath.Join(dir, "debug")) {
		t.Fatalf("freed %d, %v", freed, lines)
	}
	for _, keep := range []string{"release/b", "x86_64-unknown-linux-gnu/debug/c", "CACHEDIR.TAG"} {
		if !exists(filepath.Join(dir, keep)) {
			t.Errorf("%s was removed", keep)
		}
	}
	// A cap that nothing can meet leaves cargo's own files and says so.
	freed, lines = TrimTarget(dir, 10)
	if freed != 800 || exists(filepath.Join(dir, "release")) || !exists(filepath.Join(dir, "CACHEDIR.TAG")) || len(lines) < 3 {
		t.Fatalf("freed %d, %v", freed, lines)
	}
}

func TestTrimTargetLeavesABuildInProgress(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cargo-target")
	old := time.Now().Add(-72 * time.Hour)
	sparse(t, filepath.Join(dir, "debug/a"), 500, old)
	sparse(t, filepath.Join(dir, "release/b"), 500, time.Now())
	write(t, filepath.Join(dir, "debug/.cargo-lock"), "")
	f, err := os.Open(filepath.Join(dir, "debug/.cargo-lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { // cargo's build lock
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(dir, "debug"), old, old)
	freed, lines := TrimTarget(dir, 600)
	if !exists(filepath.Join(dir, "debug/a")) {
		t.Fatalf("a folder under a running build was removed: %d %v", freed, lines)
	}
	if exists(filepath.Join(dir, "release")) {
		t.Fatalf("the other folder should go to meet the cap: %d %v", freed, lines)
	}
}

func TestTrimTargetWithoutATargetIsANoOp(t *testing.T) {
	if freed, lines := TrimTarget(filepath.Join(t.TempDir(), "none"), 1); freed != 0 || len(lines) != 0 {
		t.Fatalf("%d %v", freed, lines)
	}
}
