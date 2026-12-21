package timer

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/sqlitedb"
)

func open(t *testing.T, path string) *Service {
	t.Helper()
	db, err := sqlitedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	return NewService(db)
}

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type seen struct {
	mu   sync.Mutex
	keys []string
}

func (s *seen) add(t Timer) { s.mu.Lock(); s.keys = append(s.keys, t.Key); s.mu.Unlock() }
func (s *seen) get() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.keys...)
}

func TestFireOnlyDueTimersOnce(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	var got seen
	s.Handle("k", got.add)
	for key, after := range map[string]time.Duration{"a": time.Minute, "b": time.Hour, "c": 2 * time.Hour} {
		if err := s.Schedule(Timer{Kind: "k", Key: key, Due: t0.Add(after)}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.Fire(t0); err != nil || n != 0 {
		t.Fatalf("nothing is due yet: fired %d, %v", n, err)
	}
	if n, _ := s.Fire(t0.Add(90 * time.Minute)); n != 2 {
		t.Fatalf("fired %d, want 2", n)
	}
	if n, _ := s.Fire(t0.Add(90 * time.Minute)); n != 0 {
		t.Fatalf("fired again: %d", n)
	}
	if keys := got.get(); len(keys) != 2 || keys[0] != "a" || keys[1] != "b" {
		t.Fatalf("handler saw %v, want [a b] in due order", keys)
	}
	left, _ := s.Pending("k")
	if len(left) != 1 || left[0].Key != "c" {
		t.Fatalf("pending = %+v", left)
	}
}

func TestScheduleMovesAndCancelRemoves(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	var got seen
	s.Handle("k", got.add)
	_ = s.Schedule(Timer{Kind: "k", Key: "x", Due: t0.Add(time.Minute)})
	_ = s.Schedule(Timer{Kind: "k", Key: "x", Due: t0.Add(time.Hour)}) // moved later
	if n, _ := s.Fire(t0.Add(2 * time.Minute)); n != 0 {
		t.Fatal("a moved timer fired at its old time")
	}
	_ = s.Schedule(Timer{Kind: "k", Key: "agent:1:a", Due: t0})
	_ = s.Schedule(Timer{Kind: "k", Key: "agent:1:b", Due: t0})
	_ = s.Schedule(Timer{Kind: "k", Key: "agent:2:a", Due: t0})
	if n, _ := s.CancelPrefix("k", "agent:1:"); n != 2 {
		t.Fatalf("cancelled %d, want 2", n)
	}
	if ok, _ := s.Cancel("k", "x"); !ok {
		t.Fatal("x was pending")
	}
	if n, _ := s.Fire(t0.Add(24 * time.Hour)); n != 1 {
		t.Fatalf("fired %d, want only agent:2:a", n)
	}
}

func TestTimersSurviveARestartAndOverdueFireOnStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	first := open(t, path)
	first.Handle("k", func(Timer) { t.Error("the first server never reaches the due time") })
	if err := first.Schedule(Timer{WorkspaceID: "w", Kind: "k", Key: "x", Due: t0.Add(time.Hour), Payload: []byte(`{"n":1}`)}); err != nil {
		t.Fatal(err)
	}
	// A second service over the same file stands for the restarted server.
	second := open(t, path)
	var got []Timer
	second.Handle("k", func(x Timer) { got = append(got, x) })
	second.SetClock(func() time.Time { return t0.Add(5 * time.Hour) }) // down for hours: it is overdue
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { second.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(pendingOf(second)) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if len(got) != 1 || got[0].Key != "x" || got[0].WorkspaceID != "w" || string(got[0].Payload) != `{"n":1}` {
		t.Fatalf("after restart: %+v", got)
	}
}

func pendingOf(s *Service) []Timer { p, _ := s.Pending("k"); return p }

func TestRunWakesEarlyForANewEarlierTimer(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	fired := make(chan string, 4)
	s.Handle("k", func(x Timer) { fired <- x.Key })
	_ = s.Schedule(Timer{Kind: "k", Key: "far", Due: time.Now().Add(time.Hour)})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	time.Sleep(100 * time.Millisecond) // Run is now asleep until the far timer
	_ = s.Schedule(Timer{Kind: "k", Key: "soon", Due: time.Now().Add(150 * time.Millisecond)})
	select {
	case k := <-fired:
		if k != "soon" {
			t.Fatalf("fired %q", k)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not wake for the new timer")
	}
}

func TestKindWithoutHandlerIsLeftAlone(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	_ = s.Schedule(Timer{Kind: "later", Key: "x", Due: t0})
	s.Handle("other", func(Timer) {})
	if n, _ := s.Fire(t0.Add(time.Hour)); n != 0 {
		t.Fatal("fired a timer nobody handles")
	}
	if p, _ := s.Pending("later"); len(p) != 1 {
		t.Fatal("the timer was dropped")
	}
}
