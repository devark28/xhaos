// Package timer keeps timers that survive a restart: "at this time, call the
// handler for this kind with this key".
//
// A timer is a row in SQLite with its due time (unix milliseconds) in an
// indexed column. One goroutine (Run) asks the database for the earliest due
// time, sleeps until then, and is woken early when a timer is added or
// moved. When it wakes it reads only the rows that are due
// (WHERE due_ms <= now): the cost of a pass does not grow with the number of
// timers waiting, and nothing is kept in memory but the next wake-up.
//
// A timer is identified by its kind and key; scheduling the same pair again
// moves it (so "idle for 24 h" can be pushed back by each new activity). The
// handler of a kind is registered with Handle before Run starts. A handler
// runs on the timer goroutine and so must not block: it hands the work on
// (the hook engine queues an event). It is called at least once: the row is
// deleted after the handler returns, so a crash in between fires it again
// after the restart, and handlers must be idempotent. A timer that came due
// while the server was down fires on the next start. A kind with no handler
// is left alone (a feature that is not loaded yet).
//
// The package knows nothing about agents or hooks; the cron scheduler
// (package schedule) can later keep its next fire times here.
package timer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

const schema = `
CREATE TABLE IF NOT EXISTS timers (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id TEXT NOT NULL DEFAULT '',
	kind         TEXT NOT NULL,
	key          TEXT NOT NULL,
	due_ms       INTEGER NOT NULL,
	payload      TEXT NOT NULL DEFAULT '',
	UNIQUE (kind, key)
);
CREATE INDEX IF NOT EXISTS timers_due ON timers (due_ms);`

// Migrate creates the table and its index on the due time.
func Migrate(db *sql.DB) error {
	_, err := db.Exec(schema)
	return err
}

// Timer is one pending timer.
type Timer struct {
	WorkspaceID string          `json:"workspaceId,omitempty"`
	Kind        string          `json:"kind"`
	Key         string          `json:"key"` // unique within the kind
	Due         time.Time       `json:"due"`
	Payload     json.RawMessage `json:"payload,omitempty"` // for the handler; small
}

// Handler is called when a timer of its kind is due. It must not block and
// must be safe to run twice for one timer (see the package comment).
type Handler func(Timer)

// Service stores timers and fires them.
type Service struct {
	db   *sql.DB
	now  func() time.Time
	wake chan struct{}

	mu       sync.Mutex
	handlers map[string]Handler
}

// NewService returns a service over db (see Migrate).
func NewService(db *sql.DB) *Service {
	return &Service{db: db, now: time.Now, wake: make(chan struct{}, 1), handlers: map[string]Handler{}}
}

// SetClock replaces the clock (tests).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// Handle registers the handler for a kind. Call it before Run.
func (s *Service) Handle(kind string, h Handler) {
	s.mu.Lock()
	s.handlers[kind] = h
	s.mu.Unlock()
}

func (s *Service) kinds() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.handlers))
	for k := range s.handlers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Schedule adds the timer, or moves the one with the same kind and key.
func (s *Service) Schedule(t Timer) error {
	if t.Kind == "" || t.Key == "" {
		return errors.New("timer: kind and key are required")
	}
	if _, err := s.db.Exec(`INSERT INTO timers (workspace_id, kind, key, due_ms, payload) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (kind, key) DO UPDATE SET workspace_id = excluded.workspace_id, due_ms = excluded.due_ms, payload = excluded.payload`,
		t.WorkspaceID, t.Kind, t.Key, t.Due.UnixMilli(), string(t.Payload)); err != nil {
		return err
	}
	s.poke()
	return nil
}

// Cancel removes the timer; it reports whether there was one.
func (s *Service) Cancel(kind, key string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM timers WHERE kind = ? AND key = ?`, kind, key)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// CancelPrefix removes every timer of the kind whose key starts with prefix.
func (s *Service) CancelPrefix(kind, prefix string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM timers WHERE kind = ? AND substr(key, 1, ?) = ?`, kind, len([]rune(prefix)), prefix)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CancelSuffix removes every timer of the kind whose key starts with prefix
// and ends with suffix.
func (s *Service) CancelSuffix(kind, suffix, prefix string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM timers WHERE kind = ? AND substr(key, 1, ?) = ? AND substr(key, -?) = ?`,
		kind, len([]rune(prefix)), prefix, len([]rune(suffix)), suffix)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Pending lists the timers of a kind, earliest first.
func (s *Service) Pending(kind string) ([]Timer, error) {
	return s.query(`SELECT workspace_id, kind, key, due_ms, payload FROM timers WHERE kind = ? ORDER BY due_ms, id`, kind)
}

func (s *Service) query(q string, args ...any) ([]Timer, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Timer
	for rows.Next() {
		var t Timer
		var ms int64
		var payload string
		if err := rows.Scan(&t.WorkspaceID, &t.Kind, &t.Key, &ms, &payload); err != nil {
			return nil, err
		}
		t.Due, t.Payload = time.UnixMilli(ms), json.RawMessage(payload)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default: // a wake-up is already waiting
	}
}

// batch bounds the rows one pass reads, so a long outage does not load every
// overdue timer at once.
const batch = 100

// maxSleep bounds one sleep: a clock that jumps (suspend, a time sync) is
// noticed within it.
const maxSleep = time.Minute

// Fire calls the handlers of the timers due at now and returns how many it
// fired. Run calls it; tests call it with a chosen time.
func (s *Service) Fire(now time.Time) (int, error) {
	kinds := s.kinds()
	if len(kinds) == 0 {
		return 0, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := []any{now.UnixMilli()}
	for _, k := range kinds {
		args = append(args, k)
	}
	fired := 0
	for {
		due, err := s.query(`SELECT workspace_id, kind, key, due_ms, payload FROM timers WHERE due_ms <= ? AND kind IN (`+marks+`) ORDER BY due_ms, id LIMIT `+fmt.Sprint(batch), args...)
		if err != nil {
			return fired, err
		}
		for _, t := range due {
			s.mu.Lock()
			h := s.handlers[t.Kind]
			s.mu.Unlock()
			s.call(h, t)
			// Gone unless the handler moved it to a later time.
			if _, err := s.db.Exec(`DELETE FROM timers WHERE kind = ? AND key = ? AND due_ms = ?`, t.Kind, t.Key, t.Due.UnixMilli()); err != nil {
				return fired, err
			}
			fired++
		}
		if len(due) < batch {
			return fired, nil
		}
	}
}

func (s *Service) call(h Handler, t Timer) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("timer: handler panicked", "kind", t.Kind, "key", t.Key, "panic", r)
		}
	}()
	h(t)
}

// next is the earliest due time among the timers that have a handler.
func (s *Service) next() (time.Time, bool, error) {
	kinds := s.kinds()
	if len(kinds) == 0 {
		return time.Time{}, false, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := make([]any, len(kinds))
	for i, k := range kinds {
		args[i] = k
	}
	var ms sql.NullInt64
	if err := s.db.QueryRow(`SELECT MIN(due_ms) FROM timers WHERE kind IN (`+marks+`)`, args...).Scan(&ms); err != nil {
		return time.Time{}, false, err
	}
	if !ms.Valid {
		return time.Time{}, false, nil
	}
	return time.UnixMilli(ms.Int64), true, nil
}

// Run fires timers as they come due until ctx ends: it fires what is due,
// sleeps until the earliest due time (at most maxSleep), and starts over
// early when a timer is scheduled.
func (s *Service) Run(ctx context.Context) {
	sleep := time.NewTimer(0)
	defer sleep.Stop()
	for {
		if _, err := s.Fire(s.now()); err != nil {
			slog.Error("timer: fire", "err", err)
		}
		wait := maxSleep
		if at, ok, err := s.next(); err != nil {
			slog.Error("timer: next", "err", err)
		} else if ok {
			wait = min(wait, max(at.Sub(s.now()), 0))
		}
		if !sleep.Stop() {
			select {
			case <-sleep.C:
			default:
			}
		}
		sleep.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-sleep.C:
		case <-s.wake:
		}
	}
}
