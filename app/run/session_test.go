package run

import (
	"os"
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

func runnerSession(t *testing.T, r *Runner, k key) (*llm.Session, string) {
	t.Helper()
	r.mu.Lock()
	s := r.sessionLocked(k)
	r.mu.Unlock()
	var dir string
	if err := s.WithDir(func(d string) error { dir = d; return nil }); err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func TestSessionLifecycle(t *testing.T) {
	r := New(nil, nil, nil)
	defer r.Close()
	k := key{"workspace", 1}
	first, dir := runnerSession(t, r, k)
	again, _ := runnerSession(t, r, k)
	if first != again {
		t.Fatal("idle conversation lost its session")
	}
	other, otherDir := runnerSession(t, r, key{"workspace", 2})
	if other == first || otherDir == dir {
		t.Fatal("agents share a session")
	}
	// Terminate calls Stop even when the agent is idle.
	if r.Stop(k.workspace, k.agent) {
		t.Fatal("idle agent reported running")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("termination retained session files")
	}
	next, _ := runnerSession(t, r, k)
	if next == first {
		t.Fatal("a revived conversation used a closed session")
	}
	r.Close()
	if _, err := os.Stat(otherDir); !os.IsNotExist(err) {
		t.Fatal("shutdown retained session files")
	}
	if err := next.WithDir(func(string) error { return nil }); err == nil {
		t.Fatal("shutdown left session usable")
	}
}
