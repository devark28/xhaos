package workflow

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/workspace"
)

// MaxTextBytes bounds a workflow's text.
const MaxTextBytes = 64 << 10

// Service is what the page calls: the list, the editor's save, the switch,
// and the runs. It is bound to the page, not given to agents, which is what
// makes "the owner switched this on" mean something. Models reach Drafts.
type Service struct {
	db  *sql.DB
	eng *Engine
	now func() time.Time
}

// NewService returns the API. The engine is told when a run must stop or a
// switch changes; it may be nil (tests of storage alone).
func NewService(db *sql.DB, eng *Engine) *Service {
	s := &Service{db: db, eng: eng, now: time.Now}
	if eng != nil {
		s.now = eng.Now
	}
	return s
}

// Item is one workflow, as the list shows it.
type Item struct {
	ID          int64  `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Text        string `json:"text"`
	Hash        string `json:"hash"`
	// Enabled: it is switched on and its text allows it (`enabled: false` in
	// the text is a switch too).
	Enabled   bool      `json:"enabled"`
	UpdatedAt time.Time `json:"updatedAt"`
	Problems  []Problem `json:"problems"`
	// CanEnable is false while something stops it: Blocked says what.
	Blocked string `json:"blocked,omitempty"`
	// NeedsApproval lists the run_command actions whose text, or whose scripts, are
	// not approved now.
	NeedsApproval []string `json:"needsApproval,omitempty"`
	// Commands are the run_command actions' texts, for the approval dialog.
	Commands []CommandText `json:"commands,omitempty"`
}

// CommandText is a run_command action as the owner approves it.
type CommandText struct {
	Action  string   `json:"action"`
	Run     string   `json:"run"`
	Scripts []string `json:"scripts,omitempty"`
}

func hashText(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// Workflows lists the workspace's workflows.
func (s *Service) Workflows(ws string) ([]Item, error) {
	if _, err := workspace.Get(s.db, ws); err != nil {
		return nil, err
	}
	rows, err := listRows(s.db, `workspace_id = ?`, ws)
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.item(r))
	}
	return out, nil
}

// Get returns one workflow.
func (s *Service) Get(ws string, id int64) (Item, error) {
	r, err := getRow(s.db, ws, id)
	if err != nil {
		return Item{}, err
	}
	return s.item(r), nil
}

func (s *Service) item(r Row) Item {
	p := Parse(r.Text)
	it := Item{ID: r.ID, Slug: r.Slug, Text: r.Text, Hash: r.Hash, UpdatedAt: r.UpdatedAt, Problems: p.Problems}
	if p.Workflow != nil {
		it.Name, it.Description = p.Workflow.Name, p.Workflow.Description
		it.Enabled = r.Enabled && p.Workflow.Enabled
	}
	it.Blocked = blockedBy(p)
	if p.Workflow != nil {
		it.Commands = s.commands(r.WorkspaceID, p.Workflow)
		it.NeedsApproval = s.unapproved(r, p.Workflow)
	}
	return it
}

// blockedBy says why a workflow can not be switched on ("" when it can):
// the text has an error, or it uses what the engine does not run yet.
func blockedBy(p Parsed) string {
	if !p.OK || p.Workflow == nil {
		for _, pr := range p.Problems {
			if pr.Level == "error" {
				return "The text has an error: " + pr.Message
			}
		}
		return "The text is not a workflow."
	}
	return unsupported(p.Workflow)
}

// unsupported names the first part the engine can not run yet.
func unsupported(w *Workflow) string {
	for _, c := range w.Parts {
		switch c.Kind {
		case "event":
			if !Startable(c.Type) {
				return fmt.Sprintf("events.%s starts on %s, which can not start a run yet.", c.ID, c.Type)
			}
		case "action":
			if t := ActionType(c.Type); t != nil && !t.Supported {
				return fmt.Sprintf("actions.%s is a %s action: the engine can not run it yet.", c.ID, c.Type)
			}
			if c.Type == "wait" {
				if kind := strString(plainWith(c)["event"]); kind != "" && !Startable(kind) {
					return fmt.Sprintf("actions.%s waits for %s, which is not dispatched yet.", c.ID, kind)
				}
			}
		}
	}
	return ""
}

func strString(v any) string { s, _ := v.(string); return s }

// roots are the project folders the workflow's commands may run in.
func (s *Service) roots(ws string) []string {
	list, _ := project.NewService(s.db).Projects(ws)
	out := make([]string, 0, len(list))
	for _, p := range list {
		out = append(out, p.Path)
	}
	return out
}

func (s *Service) commands(ws string, w *Workflow) []CommandText {
	var out []CommandText
	roots := s.roots(ws)
	for _, c := range w.Parts {
		if c.Kind != "action" || c.Type != "run_command" {
			continue
		}
		run := strString(plainWith(c)["run"])
		scripts := map[string]bool{}
		for _, root := range roots {
			for f := range hook.ScriptSet(root, run) {
				scripts[f] = true
			}
		}
		out = append(out, CommandText{Action: c.ID, Run: run, Scripts: sortedKeys(scripts)})
	}
	return out
}

func plainWith(c Part) map[string]any {
	m, _ := c.Data["with"].(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m
}

// unapproved lists the run_command actions the stored approval does not cover.
func (s *Service) unapproved(r Row, w *Workflow) []string {
	var out []string
	roots := s.roots(r.WorkspaceID)
	for _, c := range w.Parts {
		if c.Kind != "action" || c.Type != "run_command" {
			continue
		}
		run := strString(plainWith(c)["run"])
		if r.Approved.Commands[c.ID] != hook.HashCommand(run) {
			out = append(out, c.ID)
			continue
		}
		for _, root := range roots {
			if len(hook.ScriptDiff(r.Approved.Scripts[c.ID][root], hook.ScriptSet(root, run))) > 0 {
				out = append(out, c.ID)
				break
			}
		}
	}
	return out
}

// Check parses and checks a text without storing it.
func (s *Service) Check(text string) Parsed { return Parse(text) }

// SaveRequest stores a text: a new workflow (ID 0) or a change.
type SaveRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ID          int64  `json:"id,omitempty"`
	Text        string `json:"text"`
}

// Save stores a text that passes the checker. The id (the slug) is the text's
// `workflow:`. A change to a run_command action's text, or to a script it names,
// switches the workflow off: it needs the owner's approval again.
func (s *Service) Save(req SaveRequest) (Item, error) {
	return s.save(req, false)
}

// SaveDraft is what a model's workflow_save does: the same, but the workflow
// is switched off, whatever it was, and nothing is approved.
func (s *Service) SaveDraft(req SaveRequest) (Item, error) {
	return s.save(req, true)
}

func (s *Service) save(req SaveRequest, draft bool) (Item, error) {
	if _, err := workspace.Get(s.db, req.WorkspaceID); err != nil {
		return Item{}, err
	}
	if len(req.Text) > MaxTextBytes {
		return Item{}, fmt.Errorf("%w: the text is longer than %d KB", apperr.Invalid, MaxTextBytes>>10)
	}
	p := Parse(req.Text)
	if !p.OK || p.Workflow == nil {
		return Item{}, fmt.Errorf("%w: %s", apperr.Invalid, firstError(p))
	}
	w := Row{WorkspaceID: req.WorkspaceID, Slug: p.Workflow.ID, Text: req.Text, Hash: hashText(req.Text), UpdatedAt: s.now()}
	if req.ID != 0 {
		old, err := getRow(s.db, req.WorkspaceID, req.ID)
		if err != nil {
			return Item{}, err
		}
		w.ID, w.CreatedAt, w.Enabled, w.Approved = old.ID, old.CreatedAt, old.Enabled, old.Approved
	} else {
		w.CreatedAt = w.UpdatedAt
	}
	if other, err := getRowBySlug(s.db, req.WorkspaceID, w.Slug); err == nil && other.ID != w.ID {
		return Item{}, fmt.Errorf("%w: a workflow with the id %q exists", apperr.Conflict, w.Slug)
	} else if err != nil && !errors.Is(err, apperr.NotFound) {
		return Item{}, err
	}
	if draft {
		w.Enabled = false
	} else if w.Enabled && len(s.unapproved(w, p.Workflow)) > 0 {
		w.Enabled = false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Item{}, err
	}
	defer tx.Rollback()
	id, err := putRow(tx, w)
	if err != nil {
		return Item{}, err
	}
	if err := keepText(tx, w.Hash, w.Text); err != nil {
		return Item{}, err
	}
	if err := tx.Commit(); err != nil {
		return Item{}, err
	}
	if s.eng != nil {
		s.eng.Changed(req.WorkspaceID)
	}
	return s.Get(req.WorkspaceID, id)
}

func firstError(p Parsed) string {
	for _, pr := range p.Problems {
		if pr.Level == "error" {
			if pr.Line > 0 {
				return fmt.Sprintf("line %d: %s", pr.Line, pr.Message)
			}
			return pr.Message
		}
	}
	return "the text is not a workflow"
}

// EnableRequest switches a workflow on or off. Approve says that the owner
// has read the run_command actions' texts and the scripts they name.
type EnableRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ID          int64  `json:"id"`
	Enabled     bool   `json:"enabled"`
	Approve     bool   `json:"approve,omitempty"`
}

// SetEnabled is the only way to switch a workflow on, and where its command
// actions are approved: the exact text of each, and the scripts it names, by
// content, in each project folder.
func (s *Service) SetEnabled(req EnableRequest) (Item, error) {
	r, err := getRow(s.db, req.WorkspaceID, req.ID)
	if err != nil {
		return Item{}, err
	}
	if req.Enabled {
		p := Parse(r.Text)
		if why := blockedBy(p); why != "" {
			return Item{}, fmt.Errorf("%w: %s", apperr.Invalid, why)
		}
		if need := s.unapproved(r, p.Workflow); len(need) > 0 {
			if !req.Approve {
				return Item{}, fmt.Errorf("%w: approve the command text of %s to switch this on", apperr.Invalid, strings.Join(need, ", "))
			}
			r.Approved = s.approval(r.WorkspaceID, p.Workflow)
		}
		if !p.Workflow.Enabled {
			return Item{}, fmt.Errorf("%w: the text says `enabled: false`; remove that line first", apperr.Invalid)
		}
	}
	r.Enabled, r.UpdatedAt = req.Enabled, s.now()
	if _, err := putRow(s.db, r); err != nil {
		return Item{}, err
	}
	if s.eng != nil {
		s.eng.Changed(req.WorkspaceID)
	}
	return s.Get(req.WorkspaceID, r.ID)
}

func (s *Service) approval(ws string, w *Workflow) Approval {
	a := Approval{Commands: map[string]string{}, Scripts: map[string]map[string]map[string]string{}}
	roots := s.roots(ws)
	for _, c := range w.Parts {
		if c.Kind != "action" || c.Type != "run_command" {
			continue
		}
		run := strString(plainWith(c)["run"])
		a.Commands[c.ID] = hook.HashCommand(run)
		a.Scripts[c.ID] = map[string]map[string]string{}
		for _, root := range roots {
			a.Scripts[c.ID][root] = hook.ScriptSet(root, run)
		}
	}
	return a
}

// Delete removes a workflow, stops its active runs and removes its run
// history (what the delete confirm says).
func (s *Service) Delete(ws string, id int64) error {
	r, err := getRow(s.db, ws, id)
	if err != nil {
		return err
	}
	runs, err := listRuns(s.db, `workflow_id = ?`, r.ID)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if s.eng != nil && slices.Contains([]string{RunQueued, RunRunning, RunWaiting}, run.Status) {
			_ = s.eng.Stop(run)
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM workflow_steps WHERE run_id IN (SELECT id FROM workflow_runs WHERE workflow_id = ?)`,
		`DELETE FROM workflow_runs WHERE workflow_id = ?`,
		`DELETE FROM workflows WHERE id = ?`,
	} {
		if _, err := tx.Exec(q, r.ID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM workflow_webhooks WHERE workspace_id = ? AND slug = ?`, ws, r.Slug); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.eng != nil {
		s.eng.Changed(ws)
	}
	return nil
}

// RunsRequest asks for a page of runs, newest first.
type RunsRequest struct {
	WorkspaceID string `json:"workspaceId"`
	// WorkflowID narrows to one workflow (0: all).
	WorkflowID int64 `json:"workflowId,omitempty"`
	// Before is the id to page from (0: the newest).
	Before int64 `json:"before,omitempty"`
	Limit  int   `json:"limit,omitempty"`
}

// Runs lists runs, newest first.
func (s *Service) Runs(req RunsRequest) ([]Run, error) {
	limit := req.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	where, args := `workspace_id = ?`, []any{req.WorkspaceID}
	if req.WorkflowID != 0 {
		where += ` AND workflow_id = ?`
		args = append(args, req.WorkflowID)
	}
	if req.Before != 0 {
		where += ` AND id < ?`
		args = append(args, req.Before)
	}
	runs, err := listRuns(s.db, where+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if runs == nil {
		runs = []Run{}
	}
	return runs, err
}

// RunDetail is a run with its steps and the text it read.
type RunDetail struct {
	Run   Run    `json:"run"`
	Steps []Step `json:"steps"`
	Text  string `json:"text"`
}

// RunDetail returns a run, its steps and its text.
func (s *Service) RunDetail(ws string, id int64) (RunDetail, error) {
	r, err := getRun(s.db, ws, id)
	if err != nil {
		return RunDetail{}, err
	}
	steps, err := stepsOf(s.db, id)
	if err != nil {
		return RunDetail{}, err
	}
	if steps == nil {
		steps = []Step{}
	}
	text, _ := textOf(s.db, r.TextHash)
	return RunDetail{Run: r, Steps: steps, Text: text}, nil
}

// Stop ends a run that has not finished: "stopped by you at 14:02".
func (s *Service) Stop(ws string, id int64) error {
	r, err := getRun(s.db, ws, id)
	if err != nil {
		return err
	}
	if !slices.Contains([]string{RunQueued, RunRunning, RunWaiting}, r.Status) {
		return fmt.Errorf("%w: the run has finished", apperr.Invalid)
	}
	if s.eng == nil {
		return fmt.Errorf("the engine is not running")
	}
	return s.eng.Stop(r)
}

// RunRequest is the Run button of a workflow.
type RunRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ID          int64  `json:"id"`
	// Data is the JSON in the box (any JSON; empty is {}): event.data.
	Data string `json:"data,omitempty"`
}

// Run starts a workflow by hand: it emits manual.run for that one workflow
// (event.by is owner) and says what it started.
func (s *Service) Run(req RunRequest) (EmitResult, error) {
	if s.eng == nil {
		return EmitResult{}, fmt.Errorf("%w: the engine is not running", apperr.Conflict)
	}
	r, err := getRow(s.db, req.WorkspaceID, req.ID)
	if err != nil {
		return EmitResult{}, err
	}
	var data any
	if strings.TrimSpace(req.Data) != "" {
		if len(req.Data) > MaxEmitBytes {
			return EmitResult{}, fmt.Errorf("%w: the payload is %d bytes; at most %d KB", apperr.Invalid, len(req.Data), MaxEmitBytes>>10)
		}
		if err := json.Unmarshal([]byte(req.Data), &data); err != nil {
			return EmitResult{}, fmt.Errorf("%w: the box is not JSON: %v", apperr.Invalid, err)
		}
	}
	return s.eng.RunManual(r, data)
}

// FireRequest is the Fire button: emit a custom event as the owner.
type FireRequest struct {
	WorkspaceID string `json:"workspaceId"`
	// Name is custom.<name> (the bare name is taken too).
	Name string `json:"name"`
	// Data is the JSON in the box (any JSON; empty is {}).
	Data string `json:"data,omitempty"`
	// Project is the project it is emitted for (a name); empty: none.
	Project string `json:"project,omitempty"`
}

// Fire emits a custom event as the owner (event.emitted_by is owner) and says
// what it started.
func (s *Service) Fire(req FireRequest) (EmitResult, error) {
	if s.eng == nil {
		return EmitResult{}, fmt.Errorf("%w: the engine is not running", apperr.Conflict)
	}
	var data any
	if strings.TrimSpace(req.Data) != "" {
		if len(req.Data) > MaxEmitBytes {
			return EmitResult{}, fmt.Errorf("%w: the payload is %d bytes; at most %d KB", apperr.Invalid, len(req.Data), MaxEmitBytes>>10)
		}
		if err := json.Unmarshal([]byte(req.Data), &data); err != nil {
			return EmitResult{}, fmt.Errorf("%w: the box is not JSON: %v", apperr.Invalid, err)
		}
	}
	return s.eng.EmitCustom(EmitRequest{WorkspaceID: req.WorkspaceID, Name: req.Name, Data: data, Project: req.Project, By: Emitter{Kind: ByOwner}})
}
