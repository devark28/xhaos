package schedule

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/sqlitedb"
)

func Migrate(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS supervisor_schedules (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
 supervisor_id INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
 cron TEXT NOT NULL, prompt TEXT NOT NULL, recurring INTEGER NOT NULL,
 next_fire TEXT NOT NULL, last_fired TEXT NOT NULL DEFAULT '', expires_at TEXT NOT NULL
 );`)
	return err
}

type Schedule struct {
	ID           int64     `json:"id"`
	WorkspaceID  string    `json:"-"`
	SupervisorID int64     `json:"-"`
	Cron         string    `json:"cron"`
	Prompt       string    `json:"prompt"`
	Recurring    bool      `json:"recurring"`
	NextFire     time.Time `json:"next_fire"`
	LastFired    time.Time `json:"last_fired"`
	ExpiresAt    time.Time `json:"-"`
}

type Service struct {
	db      *sql.DB
	publish eventlog.Publisher
	// Unlocked must be cheap and must not use the database (called in a transaction).
	Unlocked func(string) bool
	Wake     func(string, int64)
	now      func() time.Time
	mu       sync.Mutex
}

func NewService(db *sql.DB, publish eventlog.Publisher) *Service {
	if publish == nil {
		publish = func(eventlog.Event) {}
	}
	return &Service{db: db, publish: publish, now: time.Now}
}
func owner(q sqlitedb.Querier, ws string, id int64) error {
	var role, status string
	err := q.QueryRow(`SELECT role,status FROM agents WHERE workspace_id=? AND id=?`, ws, id).Scan(&role, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: supervisor not found", apperr.NotFound)
	}
	if err != nil {
		return err
	}
	if role != agent.RoleSupervisor || status == agent.StatusTerminated {
		return fmt.Errorf("%w: an active supervisor is required", apperr.Invalid)
	}
	return nil
}
func (s *Service) Create(ws string, supervisor int64, expr, prompt string, recurring bool) (Schedule, error) {
	var out Schedule
	c, err := Parse(expr)
	if err != nil {
		return out, fmt.Errorf("%w: %v", apperr.Invalid, err)
	}
	now := s.now()
	next, err := c.Next(now.In(time.Local))
	if err != nil {
		return out, fmt.Errorf("%w: %v", apperr.Invalid, err)
	}
	if strings.TrimSpace(prompt) == "" {
		return out, fmt.Errorf("%w: prompt is empty", apperr.Invalid)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err = owner(tx, ws, supervisor); err != nil {
		return out, err
	}
	var count int
	if err = tx.QueryRow(`SELECT count(*) FROM supervisor_schedules WHERE workspace_id=?`, ws).Scan(&count); err != nil {
		return out, err
	}
	if count >= 20 {
		return out, fmt.Errorf("%w: at most 20 schedules per workspace", apperr.Invalid)
	}
	expires := now.Add(30 * 24 * time.Hour)
	// Keep the final run on a minute boundary, never less than a minute
	// after the preceding cron fire.
	if expires.Second() != 0 || expires.Nanosecond() != 0 {
		expires = expires.Truncate(time.Minute).Add(time.Minute)
	}
	if recurring && next.After(expires) {
		next = expires
	}
	res, err := tx.Exec(`INSERT INTO supervisor_schedules(workspace_id,supervisor_id,cron,prompt,recurring,next_fire,expires_at) VALUES(?,?,?,?,?,?,?)`, ws, supervisor, expr, prompt, recurring, sqlitedb.Stamp(next), sqlitedb.Stamp(expires))
	if err != nil {
		return out, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return out, err
	}
	out = Schedule{ID: id, WorkspaceID: ws, SupervisorID: supervisor, Cron: expr, Prompt: prompt, Recurring: recurring, NextFire: next, ExpiresAt: expires}
	return out, tx.Commit()
}

const selection = `SELECT id,workspace_id,supervisor_id,cron,prompt,recurring,next_fire,last_fired,expires_at FROM supervisor_schedules`

func list(q sqlitedb.Querier, where string, args ...any) ([]Schedule, error) {
	rows, err := q.Query(selection+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		var x Schedule
		var next, last, expires string
		if err := rows.Scan(&x.ID, &x.WorkspaceID, &x.SupervisorID, &x.Cron, &x.Prompt, &x.Recurring, &next, &last, &expires); err != nil {
			return nil, err
		}
		x.NextFire = sqlitedb.ParseStamp(next)
		x.LastFired = sqlitedb.ParseStamp(last)
		x.ExpiresAt = sqlitedb.ParseStamp(expires)
		out = append(out, x)
	}
	return out, rows.Err()
}
func (s *Service) List(ws string, supervisor int64) ([]Schedule, error) {
	out, err := list(s.db, ` WHERE workspace_id=? AND supervisor_id=? ORDER BY id`, ws, supervisor)
	for i := range out {
		r := []rune(strings.Join(strings.Fields(out[i].Prompt), " "))
		if len(r) > 120 {
			out[i].Prompt = string(r[:120]) + "…"
		}
	}
	return out, err
}
func (s *Service) Delete(ws string, supervisor, id int64) error {
	res, err := s.db.Exec(`DELETE FROM supervisor_schedules WHERE workspace_id=? AND supervisor_id=? AND id=?`, ws, supervisor, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return fmt.Errorf("%w: schedule not found", apperr.NotFound)
	}
	return err
}

// Tick atomically records each due message and advances/deletes its schedule.
// Late fires collapse to one; the next time is computed from now, not the old due time.
func (s *Service) Tick(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Terminating a supervisor cancels its timers and releases workspace capacity.
	if _, err := tx.Exec(`DELETE FROM supervisor_schedules WHERE supervisor_id IN (SELECT id FROM agents WHERE status=?)`, agent.StatusTerminated); err != nil {
		return err
	}
	jobs, err := list(tx, ` ORDER BY id`)
	if err != nil {
		return err
	}
	var events []eventlog.Event
	for _, x := range jobs {
		if x.NextFire.After(now) || s.Unlocked != nil && !s.Unlocked(x.WorkspaceID) {
			continue
		}
		if err := owner(tx, x.WorkspaceID, x.SupervisorID); err != nil {
			continue
		}
		final := x.Recurring && !now.Before(x.ExpiresAt)
		body := fmt.Sprintf("[Schedule #%d · %s]\n%s", x.ID, x.Cron, x.Prompt)
		if final {
			body += "\n[Last run: this recurring schedule expired after 30 days.]"
		}
		ev, err := eventlog.Append(tx, x.WorkspaceID, x.SupervisorID, agent.EventMessage, agent.MessageData{From: agent.FromSchedule, Body: body}, now)
		if err != nil {
			return err
		}
		events = append(events, ev)
		if !x.Recurring || final {
			_, err = tx.Exec(`DELETE FROM supervisor_schedules WHERE id=?`, x.ID)
		} else {
			c, e := Parse(x.Cron)
			if e != nil {
				return e
			}
			next, e := c.Next(now.In(time.Local))
			if e != nil {
				return e
			}
			if next.After(x.ExpiresAt) {
				next = x.ExpiresAt
			}
			_, err = tx.Exec(`UPDATE supervisor_schedules SET next_fire=?,last_fired=? WHERE id=?`, sqlitedb.Stamp(next), sqlitedb.Stamp(now), x.ID)
		}
		if err != nil {
			return err
		}
		// A crash between commit and Kick must still resume this persisted message.
		_, err = tx.Exec(`UPDATE agents SET status=? WHERE workspace_id=? AND id=? AND status != ?`, agent.StatusRunning, x.WorkspaceID, x.SupervisorID, agent.StatusTerminated)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, ev := range events {
		s.publish(ev)
		if s.Wake != nil {
			s.Wake(ev.WorkspaceID, ev.AgentID)
		}
	}
	return nil
}
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := s.Tick(now); err != nil {
				slog.Error("schedule: tick", "err", err)
			}
		}
	}
}
