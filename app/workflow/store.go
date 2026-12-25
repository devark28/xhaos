package workflow

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// The text of a workflow is the source of truth. A column exists only where
// the engine has to query by it; everything else is JSON, so a new field in
// the language is a change to the checker, not a migration.
const schema = `
CREATE TABLE IF NOT EXISTS workflows (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id  TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	slug          TEXT NOT NULL,
	text          TEXT NOT NULL,
	hash          TEXT NOT NULL,
	enabled       INTEGER NOT NULL DEFAULT 0,
	approved_json TEXT NOT NULL DEFAULT '{}',
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL,
	UNIQUE (workspace_id, slug)
);
CREATE TABLE IF NOT EXISTS workflow_texts (
	hash TEXT PRIMARY KEY,
	text TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS workflow_runs (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
	workflow_id  INTEGER NOT NULL,
	slug         TEXT NOT NULL,
	text_hash    TEXT NOT NULL,
	status       TEXT NOT NULL,
	started_at   TEXT NOT NULL,
	ended_at     TEXT NOT NULL DEFAULT '',
	info_json    TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS workflow_runs_by_workspace ON workflow_runs (workspace_id, id);
CREATE INDEX IF NOT EXISTS workflow_runs_by_workflow ON workflow_runs (workflow_id, id);
CREATE TABLE IF NOT EXISTS workflow_steps (
	run_id     INTEGER NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
	action     TEXT NOT NULL,
	visit      INTEGER NOT NULL,
	attempt    INTEGER NOT NULL,
	status     TEXT NOT NULL,
	started_at TEXT NOT NULL,
	ended_at   TEXT NOT NULL DEFAULT '',
	data_json  TEXT NOT NULL DEFAULT '{}',
	PRIMARY KEY (run_id, action, visit, attempt)
);
-- One row per wait: the held workflow.wake event (due_at) and the listener
-- (event_type, filter_json, since_at) of the wait action's visit, with how it ended.
CREATE TABLE IF NOT EXISTS workflow_waits (
	run_id       INTEGER NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
	action       TEXT NOT NULL,
	visit        INTEGER NOT NULL,
	kind         TEXT NOT NULL,
	event_type   TEXT NOT NULL DEFAULT '',
	filter_json  TEXT NOT NULL DEFAULT '{}',
	since_at     TEXT NOT NULL,
	due_at       TEXT NOT NULL,
	status       TEXT NOT NULL,
	matched      INTEGER NOT NULL DEFAULT 0,
	needed       INTEGER NOT NULL DEFAULT 1,
	result_json  TEXT NOT NULL DEFAULT '{}',
	PRIMARY KEY (run_id, action, visit)
);`

// Migrate creates the tables. Workspaces must exist.
func Migrate(db *sql.DB) error {
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if _, err := db.Exec(webhookSchema); err != nil {
		return err
	}
	// The steps table was first written with `card` for what is now `action`.
	rows, err := db.Query(`SELECT name FROM pragma_table_info('workflow_steps')`)
	if err != nil {
		return err
	}
	old := false
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil && name == "card" {
			old = true
		}
	}
	rows.Close()
	if old {
		_, err = db.Exec(`ALTER TABLE workflow_steps RENAME COLUMN card TO action`)
	}
	return err
}

// Statuses of a run.
const (
	RunQueued    = "queued"    // waits for its concurrency key
	RunRunning   = "running"   // a goroutine walks its actions
	RunWaiting   = "waiting"   // at a wait or an approval (steps 3 and 6)
	RunSucceeded = "succeeded" // every action that could run did
	RunFailed    = "failed"    // a step failed, or the run ran out of a limit it handles as a failure
	RunStopped   = "stopped"   // the owner pressed Stop, or the run hit a limit
	RunRefused   = "refused"   // never started: a limit, the guard or a concurrency key said no
)

// Statuses of a step.
const (
	StepRunning = "running"
	StepWaiting = "waiting" // a wait action, held until its event or its time
	StepDone    = "done"
	StepSkipped = "skipped"
	StepFailed  = "failed"
)

// Approval is what the owner approved when switching a workflow on: the exact
// text of each run_command action, and the scripts it names, by content, in each
// project folder it can run in.
type Approval struct {
	// Commands: action id → hash of its `run` text.
	Commands map[string]string `json:"commands,omitempty"`
	// Scripts: action id → project folder → script → fingerprint.
	Scripts map[string]map[string]map[string]string `json:"scripts,omitempty"`
}

// Row is a stored workflow.
type Row struct {
	ID          int64
	WorkspaceID string
	Slug        string
	Text        string
	Hash        string
	Enabled     bool
	Approved    Approval
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const rowColumns = `id, workspace_id, slug, text, hash, enabled, approved_json, created_at, updated_at`

func scanRow(r interface{ Scan(...any) error }) (Row, error) {
	var w Row
	var approved, created, updated string
	var enabled int
	if err := r.Scan(&w.ID, &w.WorkspaceID, &w.Slug, &w.Text, &w.Hash, &enabled, &approved, &created, &updated); err != nil {
		return w, err
	}
	w.Enabled = enabled != 0
	_ = json.Unmarshal([]byte(approved), &w.Approved)
	w.CreatedAt, w.UpdatedAt = sqlitedb.ParseStamp(created), sqlitedb.ParseStamp(updated)
	return w, nil
}

func getRow(q sqlitedb.Querier, ws string, id int64) (Row, error) {
	w, err := scanRow(q.QueryRow(`SELECT `+rowColumns+` FROM workflows WHERE workspace_id = ? AND id = ?`, ws, id))
	if errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("%w: workflow %d", apperr.NotFound, id)
	}
	return w, err
}

func getRowBySlug(q sqlitedb.Querier, ws, slug string) (Row, error) {
	w, err := scanRow(q.QueryRow(`SELECT `+rowColumns+` FROM workflows WHERE workspace_id = ? AND slug = ?`, ws, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("%w: workflow %q", apperr.NotFound, slug)
	}
	return w, err
}

func listRows(q sqlitedb.Querier, where string, args ...any) ([]Row, error) {
	rows, err := q.Query(`SELECT `+rowColumns+` FROM workflows WHERE `+where+` ORDER BY slug`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		w, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func putRow(q sqlitedb.Querier, w Row) (int64, error) {
	approved, _ := json.Marshal(w.Approved)
	if w.ID == 0 {
		res, err := q.Exec(`INSERT INTO workflows (workspace_id, slug, text, hash, enabled, approved_json, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?)`,
			w.WorkspaceID, w.Slug, w.Text, w.Hash, b2i(w.Enabled), string(approved), sqlitedb.Stamp(w.CreatedAt), sqlitedb.Stamp(w.UpdatedAt))
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	_, err := q.Exec(`UPDATE workflows SET slug = ?, text = ?, hash = ?, enabled = ?, approved_json = ?, updated_at = ? WHERE id = ?`,
		w.Slug, w.Text, w.Hash, b2i(w.Enabled), string(approved), sqlitedb.Stamp(w.UpdatedAt), w.ID)
	return w.ID, err
}

func keepText(q sqlitedb.Querier, hash, text string) error {
	_, err := q.Exec(`INSERT OR IGNORE INTO workflow_texts (hash, text) VALUES (?, ?)`, hash, text)
	return err
}

func textOf(q sqlitedb.Querier, hash string) (string, error) {
	var text string
	err := q.QueryRow(`SELECT text FROM workflow_texts WHERE hash = ?`, hash).Scan(&text)
	return text, err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// RunInfo is the JSON of a run: what is not worth a column.
type RunInfo struct {
	// Cause is the event that started the run (its id, kind, time and the view
	// of it that expressions read as `event`).
	Cause *Cause `json:"cause,omitempty"`
	// Depth and Chain say how many workflow starts led to this run, and which.
	Depth int      `json:"depth"`
	Chain []string `json:"chain,omitempty"`
	// Key is the concurrency key the run holds ("" when none).
	Key   string `json:"key,omitempty"`
	Steps int    `json:"steps"` // action visits so far
	// StartedBy is the event entry that started the run: events.<id>.
	StartedBy string `json:"started_by,omitempty"`
	// StoppedBecause is a sentence for the owner, and for `on_fail` to quote.
	StoppedBecause string `json:"stopped_because,omitempty"`
	AtAction       string `json:"at_action,omitempty"`
	// Deadline is when the runtime limit ends the run.
	Deadline time.Time `json:"deadline,omitzero"`
	// Ending is how the run ends ("failed" or "stopped") once on_fail is
	// running: after a restart the run is finished with it, not walked again.
	Ending string `json:"ending,omitempty"`
}

// Cause is the event behind a run.
type Cause struct {
	ID   string         `json:"id"`
	Kind string         `json:"kind"`
	At   time.Time      `json:"at"`
	View map[string]any `json:"view"`
	// Entry is the id of the event entry that matched.
	Entry string `json:"entry"`
	// Event is the whole event, for the runners that need more than the view
	// (the project folder, the paths an agent made).
	Event *hook.Event `json:"event,omitempty"`
}

// Run is a stored run.
type Run struct {
	ID          int64     `json:"id"`
	WorkspaceID string    `json:"workspaceId"`
	WorkflowID  int64     `json:"workflowId"`
	Slug        string    `json:"slug"`
	TextHash    string    `json:"textHash"`
	Status      string    `json:"status"`
	StartedAt   time.Time `json:"startedAt"`
	EndedAt     time.Time `json:"endedAt,omitzero"`
	Info        RunInfo   `json:"info"`
}

const runColumns = `id, workspace_id, workflow_id, slug, text_hash, status, started_at, ended_at, info_json`

func scanRun(r interface{ Scan(...any) error }) (Run, error) {
	var x Run
	var started, ended, info string
	if err := r.Scan(&x.ID, &x.WorkspaceID, &x.WorkflowID, &x.Slug, &x.TextHash, &x.Status, &started, &ended, &info); err != nil {
		return x, err
	}
	x.StartedAt, x.EndedAt = sqlitedb.ParseStamp(started), sqlitedb.ParseStamp(ended)
	_ = json.Unmarshal([]byte(info), &x.Info)
	return x, nil
}

func getRun(q sqlitedb.Querier, ws string, id int64) (Run, error) {
	x, err := scanRun(q.QueryRow(`SELECT `+runColumns+` FROM workflow_runs WHERE workspace_id = ? AND id = ?`, ws, id))
	if errors.Is(err, sql.ErrNoRows) {
		return x, fmt.Errorf("%w: run %d", apperr.NotFound, id)
	}
	return x, err
}

func listRuns(q sqlitedb.Querier, where string, args ...any) ([]Run, error) {
	rows, err := q.Query(`SELECT `+runColumns+` FROM workflow_runs WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		x, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func insertRun(q sqlitedb.Querier, x Run) (int64, error) {
	info, _ := json.Marshal(x.Info)
	res, err := q.Exec(`INSERT INTO workflow_runs (workspace_id, workflow_id, slug, text_hash, status, started_at, ended_at, info_json) VALUES (?,?,?,?,?,?,?,?)`,
		x.WorkspaceID, x.WorkflowID, x.Slug, x.TextHash, x.Status, sqlitedb.Stamp(x.StartedAt), stampOrEmpty(x.EndedAt), string(info))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func updateRun(q sqlitedb.Querier, x Run) error {
	info, _ := json.Marshal(x.Info)
	_, err := q.Exec(`UPDATE workflow_runs SET status = ?, ended_at = ?, info_json = ? WHERE id = ?`, x.Status, stampOrEmpty(x.EndedAt), string(info), x.ID)
	return err
}

func stampOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return sqlitedb.Stamp(t)
}

// StepData is the JSON of a step.
type StepData struct {
	Input  any    `json:"input,omitempty"`
	Output any    `json:"output,omitempty"`
	Note   string `json:"note,omitempty"`
	Error  string `json:"error,omitempty"`
	// Consumed is, for each thing before the action, the visit of it this visit
	// followed: how a loop knows what is new since it last ran.
	Consumed map[string]int `json:"consumed,omitempty"`
	// Interrupted: a restart ended this attempt; the action's on_error decides.
	Interrupted bool `json:"interrupted,omitempty"`
}

// Step is one attempt of one visit of an action (or the entry that started the run).
type Step struct {
	RunID     int64     `json:"runId"`
	Action    string    `json:"action"`
	Visit     int       `json:"visit"`
	Attempt   int       `json:"attempt"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt,omitzero"`
	Data      StepData  `json:"data"`
}

func putStep(q sqlitedb.Querier, s Step) error {
	data, _ := json.Marshal(s.Data)
	_, err := q.Exec(`INSERT INTO workflow_steps (run_id, action, visit, attempt, status, started_at, ended_at, data_json) VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT (run_id, action, visit, attempt) DO UPDATE SET status = excluded.status, ended_at = excluded.ended_at, data_json = excluded.data_json`,
		s.RunID, s.Action, s.Visit, s.Attempt, s.Status, sqlitedb.Stamp(s.StartedAt), stampOrEmpty(s.EndedAt), string(data))
	return err
}

func stepsOf(q sqlitedb.Querier, runID int64) ([]Step, error) {
	rows, err := q.Query(`SELECT run_id, action, visit, attempt, status, started_at, ended_at, data_json FROM workflow_steps WHERE run_id = ? ORDER BY started_at, visit, attempt`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Step
	for rows.Next() {
		var s Step
		var started, ended, data string
		if err := rows.Scan(&s.RunID, &s.Action, &s.Visit, &s.Attempt, &s.Status, &started, &ended, &data); err != nil {
			return nil, err
		}
		s.StartedAt, s.EndedAt = sqlitedb.ParseStamp(started), sqlitedb.ParseStamp(ended)
		_ = json.Unmarshal([]byte(data), &s.Data)
		out = append(out, s)
	}
	return out, rows.Err()
}

// prune keeps the newest MaxRunsKept runs of a workspace (never one that is
// queued, running or waiting), and the texts that something still reads.
func prune(db *sql.DB, ws string) error {
	if _, err := db.Exec(`DELETE FROM workflow_steps WHERE run_id IN (
			SELECT id FROM workflow_runs WHERE workspace_id = ? AND status NOT IN ('queued','running','waiting')
			ORDER BY id DESC LIMIT -1 OFFSET ?)`, ws, MaxRunsKept); err != nil {
		return err
	}
	if _, err := db.Exec(`DELETE FROM workflow_runs WHERE id IN (
			SELECT id FROM workflow_runs WHERE workspace_id = ? AND status NOT IN ('queued','running','waiting')
			ORDER BY id DESC LIMIT -1 OFFSET ?)`, ws, MaxRunsKept); err != nil {
		return err
	}
	_, err := db.Exec(`DELETE FROM workflow_texts WHERE hash NOT IN (SELECT text_hash FROM workflow_runs) AND hash NOT IN (SELECT hash FROM workflows)`)
	return err
}

// Statuses of a wait.
const (
	WaitArmed     = "armed" // listening since the action before it began; the wait has not begun
	WaitWaiting   = "waiting"
	WaitMatched   = "matched"
	WaitTimedOut  = "timed_out"
	WaitCancelled = "cancelled"
)

// Wait is one visit of a wait action: the held workflow.wake event (DueAt)
// and, for a wait on an event, the listener (EventType, Filter, SinceAt).
// Times are absolute, so a restart loses neither (docs section 4.8).
type Wait struct {
	RunID     int64
	Action    string
	Visit     int
	Kind      string // delay or event
	EventType string
	Filter    map[string]any // where, and the kind's settings
	SinceAt   time.Time
	DueAt     time.Time
	Status    string
	Matched   int
	Needed    int
	Result    map[string]any
}

func putWait(q sqlitedb.Querier, w Wait) error {
	filter, _ := json.Marshal(w.Filter)
	result, _ := json.Marshal(w.Result)
	_, err := q.Exec(`INSERT INTO workflow_waits (run_id, action, visit, kind, event_type, filter_json, since_at, due_at, status, matched, needed, result_json) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (run_id, action, visit) DO UPDATE SET kind = excluded.kind, event_type = excluded.event_type, filter_json = excluded.filter_json, since_at = excluded.since_at, due_at = excluded.due_at, status = excluded.status, matched = excluded.matched, needed = excluded.needed, result_json = excluded.result_json`,
		w.RunID, w.Action, w.Visit, w.Kind, w.EventType, string(filter), sqlitedb.Stamp(w.SinceAt), sqlitedb.Stamp(w.DueAt), w.Status, w.Matched, w.Needed, string(result))
	return err
}

func getWait(q sqlitedb.Querier, runID int64, action string, visit int) (Wait, bool) {
	var w Wait
	var filter, result, since, due string
	err := q.QueryRow(`SELECT run_id, action, visit, kind, event_type, filter_json, since_at, due_at, status, matched, needed, result_json FROM workflow_waits WHERE run_id = ? AND action = ? AND visit = ?`, runID, action, visit).
		Scan(&w.RunID, &w.Action, &w.Visit, &w.Kind, &w.EventType, &filter, &since, &due, &w.Status, &w.Matched, &w.Needed, &result)
	if err != nil {
		return w, false
	}
	w.SinceAt, w.DueAt = sqlitedb.ParseStamp(since), sqlitedb.ParseStamp(due)
	_ = json.Unmarshal([]byte(filter), &w.Filter)
	_ = json.Unmarshal([]byte(result), &w.Result)
	return w, true
}

// cancelWaits marks every open wait of a run cancelled (the run ended).
func cancelWaits(q sqlitedb.Querier, runID int64) {
	_, _ = q.Exec(`UPDATE workflow_waits SET status = ? WHERE run_id = ? AND status IN (?, ?)`, WaitCancelled, runID, WaitWaiting, WaitArmed)
}
