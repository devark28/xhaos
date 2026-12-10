package schedule

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/idempotency"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

func setup(t *testing.T) (*Service, *agent.Store, int64) {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "schedule.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, fn := range []func() error{func() error { return workspace.Migrate(db) }, func() error { return project.Migrate(db) }, func() error { return eventlog.Migrate(db) }, func() error { return idempotency.Migrate(db) }} {
		if err := fn(); err != nil {
			t.Fatal(err)
		}
	}
	agents, err := agent.NewService(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := agents.Create(agent.CreateRequest{WorkspaceID: "default", Role: agent.RoleSupervisor, Title: "Chat", IdempotencyKey: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	s := NewService(db, nil)
	s.now = func() time.Time { return stamp("2026-01-01T00:00:00Z") }
	return s, agent.NewStore(db, nil), a.ID
}
func TestDeliveryCatchupLockedAndExpiry(t *testing.T) {
	s, store, id := setup(t)
	locked := true
	s.Unlocked = func(string) bool { return !locked }
	wakes := 0
	s.Wake = func(ws string, got int64) {
		if ws != "default" || got != id {
			t.Error("wrong recipient")
		}
		wakes++
	}
	job, err := s.Create("default", id, "* * * * *", "check #160", true)
	if err != nil {
		t.Fatal(err)
	}
	late := job.NextFire.Add(8 * time.Hour)
	if err := s.Tick(late); err != nil {
		t.Fatal(err)
	}
	msgs, _ := store.Messages("default", id)
	if len(msgs) != 0 || wakes != 0 {
		t.Fatal("fired locked")
	}
	locked = false
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Tick(late); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	msgs, _ = store.Messages("default", id)
	if len(msgs) != 1 || msgs[0].From != agent.FromSchedule || wakes != 1 {
		t.Fatalf("duplicate/missing delivery: %+v wakes %d", msgs, wakes)
	}
	rows, _ := s.List("default", id)
	if len(rows) != 1 || !rows[0].NextFire.After(late) || !rows[0].LastFired.Equal(late) {
		t.Fatalf("catchup: %+v", rows)
	}
	// Reconstruct the service as on restart: persisted next time prevents replay.
	restarted := NewService(s.db, nil)
	if err := restarted.Tick(late); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(job.ExpiresAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	msgs, _ = store.Messages("default", id)
	rows, _ = s.List("default", id)
	if len(msgs) != 2 || !strings.Contains(msgs[1].Body, "Last run") || len(rows) != 0 {
		t.Fatalf("expiry: %+v %+v", msgs, rows)
	}
}
func TestOnceLimitAndScope(t *testing.T) {
	s, store, id := setup(t)
	for i := 0; i < 20; i++ {
		if _, err := s.Create("default", id, "* * * * *", fmt.Sprint(i), false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create("default", id, "* * * * *", "too many", true); err == nil {
		t.Fatal("limit not enforced")
	}
	rows, _ := s.List("default", id)
	if len(rows) != 20 {
		t.Fatal(len(rows))
	}
	if err := s.Delete("wrong", id, rows[0].ID); err == nil {
		t.Fatal("cross workspace delete")
	}
	if err := s.Delete("default", id+1, rows[0].ID); err == nil {
		t.Fatal("cross supervisor delete")
	}
	if err := s.Delete("default", id, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(s.now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(s.now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.List("default", id)
	msgs, _ := store.Messages("default", id)
	if len(rows) != 0 || len(msgs) != 19 {
		t.Fatalf("once: %d %d", len(rows), len(msgs))
	}
}
func TestSparseRecurringExpiresAtThirtyDays(t *testing.T) {
	s, store, id := setup(t)
	job, err := s.Create("default", id, "0 0 1 12 *", "annual", true)
	if err != nil {
		t.Fatal(err)
	}
	if !job.NextFire.Equal(job.ExpiresAt) {
		t.Fatal("expiry not scheduled")
	}
	if err := s.Tick(job.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	msgs, _ := store.Messages("default", id)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "Last run") {
		t.Fatal(msgs)
	}
}

func TestFinalRunKeepsMinuteMinimum(t *testing.T) {
	s, _, id := setup(t)
	s.now = func() time.Time { return stamp("2026-01-01T00:00:12Z") }
	job, err := s.Create("default", id, "* * * * *", "check", true)
	if err != nil {
		t.Fatal(err)
	}
	before := job.ExpiresAt.Add(-time.Minute)
	if err := s.Tick(before); err != nil {
		t.Fatal(err)
	}
	rows, err := s.List("default", id)
	if err != nil || len(rows) != 1 || rows[0].NextFire.Sub(before) < time.Minute {
		t.Fatalf("short final interval: %+v %v", rows, err)
	}
}

func TestSchedulesSurviveDatabaseReopen(t *testing.T) {
	s, _, id := setup(t)
	job, err := s.Create("default", id, "*/8 * * * *", "persist", true)
	if err != nil {
		t.Fatal(err)
	}
	var seq int
	var name, path string
	if err := s.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	restarted := NewService(db, nil)
	rows, err := restarted.List("default", id)
	if err != nil || len(rows) != 1 || rows[0].ID != job.ID || !rows[0].NextFire.Equal(job.NextFire) {
		t.Fatalf("restart: %+v %v", rows, err)
	}
	if err := restarted.Tick(job.NextFire.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Tick(job.NextFire.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	msgs, err := agent.NewStore(db, nil).Messages("default", id)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("restart delivery: %+v %v", msgs, err)
	}
}
