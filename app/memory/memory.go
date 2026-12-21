// Package memory keeps notes: short facts (a preference, a convention, a
// decision) that an agent should know after its conversation was compacted.
//
// There are two kinds, and the difference is who may put text in a prompt:
//
//   - A workspace memory is in every agent's system prompt (an index of first
//     lines, rebuilt every turn, so it survives compaction). Only the owner
//     writes and edits them, in the Memories tab, or promotes an agent's note
//     there with Share. No agent can change one.
//   - An agent's note (memory_save) is private to the agent that wrote it.
//     Nobody else's prompt carries it: not the owner's other agents, not the
//     side chat. A subagent also sees its direct parent's notes, labelled as
//     not from the owner. An agent that tries to change a workspace memory
//     leaves a suggested edit instead, which the owner applies or dismisses.
//
// Memories are knowledge, not messages: agents talk through channels.
package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/tool"
)

const (
	EventSaved   = "memory.saved"
	EventDeleted = "memory.deleted"

	// The index shows at most indexEntries memories, each clipped to its
	// first line and indexWidth characters.
	indexEntries = 60
	indexWidth   = 120
	maxBody      = 20_000
	// maxPrivate is how many notes (and suggested edits) one agent may keep.
	// Agents have no delete tool, so this stops a loop filling the database.
	maxPrivate = 200
	// parentEntries is how many of its parent's notes a subagent's index shows.
	parentEntries = 20

	ScopeWorkspace = "workspace" // in every agent's prompt; only the owner writes it
	ScopeAgent     = "agent"     // private to the agent that wrote it
)

type Memory struct {
	ID          int64  `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Content     string `json:"content"`
	// Source says who wrote it: "user", "agent #N" (kept when the owner shares
	// it), or "user (edited from agent #N's suggestion)".
	Source string `json:"source"`
	// Scope is ScopeWorkspace or ScopeAgent.
	Scope string `json:"scope"`
	// AgentID is the agent that wrote it (0: the owner).
	AgentID int64 `json:"agentId,omitempty"`
	// ReplacesID, on an agent's note, makes it a suggested edit for that
	// workspace memory; it is never in a prompt.
	ReplacesID int64 `json:"replacesId,omitempty"`
	// Suggest: the agent asks the owner to share this note.
	Suggest bool `json:"suggest,omitempty"`
	// Unreviewed: an agent wrote this workspace memory before notes were
	// private and the owner has not yet kept or unshared it.
	Unreviewed bool      `json:"unreviewed,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

const schema = `
CREATE TABLE IF NOT EXISTS memories (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	workspace_id TEXT NOT NULL REFERENCES workspaces(id),
	content      TEXT NOT NULL,
	source       TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	updated_at   TEXT NOT NULL
);`

// addedColumns came with private notes. A row from before them is a
// workspace memory: it stays in every prompt, and Unreviewed marks the ones an
// agent wrote until the owner decides.
var addedColumns = []string{
	`scope       TEXT    NOT NULL DEFAULT 'workspace'`,
	`agent_id    INTEGER NOT NULL DEFAULT 0`,
	`replaces_id INTEGER NOT NULL DEFAULT 0`,
	`suggest     INTEGER NOT NULL DEFAULT 0`,
	`shared_at   TEXT    NOT NULL DEFAULT ''`,
}

func Migrate(db *sql.DB) error {
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	for _, col := range addedColumns {
		if _, err := db.Exec(`ALTER TABLE memories ADD COLUMN ` + col); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	// The writer of an old agent memory is in its source ("agent #12").
	if _, err := db.Exec(`UPDATE memories SET agent_id = CAST(substr(source, 8) AS INTEGER) WHERE agent_id = 0 AND source LIKE 'agent #%'`); err != nil {
		return err
	}
	_, err := db.Exec(`CREATE INDEX IF NOT EXISTS memories_by_scope ON memories (workspace_id, scope, agent_id)`)
	return err
}

type Service struct {
	db      *sql.DB
	publish eventlog.Publisher
	now     func() time.Time
	// Emit, when set, tells the hook engine about memory.* events (the owner's
	// hooks can react to them). Their data carries ids, never note text.
	Emit func(hook.Event)
}

func NewService(db *sql.DB, publish eventlog.Publisher) *Service {
	if publish == nil {
		publish = func(eventlog.Event) {}
	}
	return &Service{db: db, publish: publish, now: time.Now}
}

func fromAgent(source string) bool { return strings.HasPrefix(source, "agent ") }

type scanner interface{ Scan(dest ...any) error }

func scanOne(r scanner) (Memory, error) {
	var m Memory
	var suggest int
	var shared, c, u string
	if err := r.Scan(&m.ID, &m.WorkspaceID, &m.Content, &m.Source, &m.Scope, &m.AgentID, &m.ReplacesID, &suggest, &shared, &c, &u); err != nil {
		return Memory{}, err
	}
	m.Suggest = suggest != 0
	m.Unreviewed = m.Scope == ScopeWorkspace && fromAgent(m.Source) && shared == ""
	m.CreatedAt, m.UpdatedAt = sqlitedb.ParseStamp(c), sqlitedb.ParseStamp(u)
	return m, nil
}

func scan(rows *sql.Rows) ([]Memory, error) {
	defer rows.Close()
	out := []Memory{}
	for rows.Next() {
		m, err := scanOne(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

const columns = `id, workspace_id, content, source, scope, agent_id, replaces_id, suggest, shared_at, created_at, updated_at`

// Memories lists everything in a workspace, newest first: the workspace
// memories and every agent's private notes. It is the owner's view (the page
// binds this Service); agents get Tools, which show only what they may see.
func (s *Service) Memories(workspaceID string) ([]Memory, error) {
	rows, err := s.db.Query(`SELECT `+columns+` FROM memories WHERE workspace_id = ? ORDER BY id DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// workspaceList is what every agent's prompt draws on, newest first.
func (s *Service) workspaceList(workspaceID string) ([]Memory, error) {
	rows, err := s.db.Query(`SELECT `+columns+` FROM memories WHERE workspace_id = ? AND scope = ? ORDER BY id DESC`, workspaceID, ScopeWorkspace)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// notesOf lists one agent's private notes and suggested edits, newest first.
func (s *Service) notesOf(workspaceID string, agentID int64) ([]Memory, error) {
	rows, err := s.db.Query(`SELECT `+columns+` FROM memories WHERE workspace_id = ? AND scope = ? AND agent_id = ? ORDER BY id DESC`, workspaceID, ScopeAgent, agentID)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

func getFrom(q sqlitedb.Querier, workspaceID string, id int64) (Memory, error) {
	m, err := scanOne(q.QueryRow(`SELECT `+columns+` FROM memories WHERE workspace_id = ? AND id = ?`, workspaceID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, fmt.Errorf("%w: memory #%d", apperr.NotFound, id)
	}
	return m, err
}

func (s *Service) get(workspaceID string, id int64) (Memory, error) {
	return getFrom(s.db, workspaceID, id)
}

// ---- the owner's side (page methods) --------------------------------------------

type SaveRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ID          int64  `json:"id,omitempty"` // 0 adds a memory
	Content     string `json:"content"`
}

func checkContent(content string) (string, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return "", fmt.Errorf("%w: a memory needs content", apperr.Invalid)
	}
	if len(content) > maxBody {
		return "", fmt.Errorf("%w: a memory is at most %d characters; keep it short and point to a file for details", apperr.Invalid, maxBody)
	}
	return content, nil
}

// change is one committed row change: the row to publish (a memory.saved
// event), or an id to remove (memory.deleted).
type change struct {
	saved   *Memory
	deleted int64
	agentID int64 // whose event it is in the log (0: the owner's)
}

// commit appends the changes' events inside tx, commits, and publishes them.
func (s *Service) commit(tx *sql.Tx, ws string, changes ...change) error {
	var evs []eventlog.Event
	for _, c := range changes {
		var ev eventlog.Event
		var err error
		if c.saved != nil {
			ev, err = eventlog.Append(tx, ws, c.agentID, EventSaved, *c.saved, s.now())
		} else {
			ev, err = eventlog.Append(tx, ws, c.agentID, EventDeleted, map[string]int64{"id": c.deleted}, s.now())
		}
		if err != nil {
			return err
		}
		evs = append(evs, ev)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, ev := range evs {
		s.publish(ev)
	}
	return nil
}

func (s *Service) emit(kind, ws string, agentID int64, data map[string]any) {
	if s.Emit != nil {
		s.Emit(hook.Event{Kind: kind, WorkspaceID: ws, AgentID: agentID, Data: data})
	}
}

// Save adds or edits a workspace memory as the owner. Only a workspace memory
// can be edited here: a private note belongs to its agent (share it first),
// and a suggested edit is applied or dismissed, not edited.
func (s *Service) Save(req SaveRequest) (Memory, error) {
	content, err := checkContent(req.Content)
	if err != nil {
		return Memory{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	at := sqlitedb.Stamp(s.now())
	id := req.ID
	if id == 0 {
		res, err := tx.Exec(`INSERT INTO memories (workspace_id, content, source, created_at, updated_at) VALUES (?, ?, 'user', ?, ?)`, req.WorkspaceID, content, at, at)
		if err != nil {
			return Memory{}, err
		}
		id, _ = res.LastInsertId()
	} else {
		cur, err := getFrom(tx, req.WorkspaceID, id)
		if err != nil {
			return Memory{}, err
		}
		if cur.Scope != ScopeWorkspace {
			return Memory{}, fmt.Errorf("%w: #%d is an agent's private note; share it with the workspace to edit it", apperr.Invalid, id)
		}
		source := cur.Source
		if fromAgent(source) { // the text is the owner's now, and the row says so
			source = "user (edited from " + source + ")"
		}
		if _, err := tx.Exec(`UPDATE memories SET content = ?, source = ?, updated_at = ? WHERE workspace_id = ? AND id = ?`, content, source, at, req.WorkspaceID, id); err != nil {
			return Memory{}, err
		}
	}
	m, err := getFrom(tx, req.WorkspaceID, id)
	if err != nil {
		return Memory{}, err
	}
	if err := s.commit(tx, req.WorkspaceID, change{saved: &m}); err != nil {
		return Memory{}, err
	}
	return m, nil
}

// Import adds the user's memories kept by an older client in its browser,
// skipping any whose content is already saved. It returns the full list.
func (s *Service) Import(workspaceID string, contents []string) ([]Memory, error) {
	have, err := s.workspaceList(workspaceID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, m := range have {
		seen[m.Content] = true
	}
	for i := len(contents) - 1; i >= 0; i-- { // oldest first, so newest gets the highest ID
		c := strings.TrimSpace(contents[i])
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		if _, err := s.Save(SaveRequest{WorkspaceID: workspaceID, Content: c}); err != nil {
			return nil, err
		}
	}
	return s.Memories(workspaceID)
}

// Share puts an agent's private note in every agent's prompt. The row keeps
// its source ("agent #N"), so the index and the tab keep saying who wrote it.
// On a workspace memory an agent wrote before notes were private it records
// that the owner kept it.
func (s *Service) Share(workspaceID string, id int64) (Memory, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	cur, err := getFrom(tx, workspaceID, id)
	if err != nil {
		return Memory{}, err
	}
	switch {
	case cur.Scope == ScopeAgent && cur.ReplacesID != 0:
		return Memory{}, fmt.Errorf("%w: #%d is a suggested edit; apply it or dismiss it", apperr.Invalid, id)
	case cur.Scope == ScopeWorkspace && !fromAgent(cur.Source):
		return Memory{}, fmt.Errorf("%w: #%d is already your workspace memory", apperr.Invalid, id)
	}
	at := sqlitedb.Stamp(s.now())
	if _, err := tx.Exec(`UPDATE memories SET scope = ?, suggest = 0, shared_at = ?, updated_at = ? WHERE workspace_id = ? AND id = ?`, ScopeWorkspace, at, at, workspaceID, id); err != nil {
		return Memory{}, err
	}
	m, err := getFrom(tx, workspaceID, id)
	if err != nil {
		return Memory{}, err
	}
	if err := s.commit(tx, workspaceID, change{saved: &m}); err != nil {
		return Memory{}, err
	}
	s.emit(hook.MemoryShared, workspaceID, m.AgentID, map[string]any{"id": m.ID, "source": m.Source})
	return m, nil
}

// Unshare takes a memory an agent wrote out of every prompt; the agent keeps it
// as a private note. A memory the owner wrote or edited cannot be unshared.
func (s *Service) Unshare(workspaceID string, id int64) (Memory, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	cur, err := getFrom(tx, workspaceID, id)
	if err != nil {
		return Memory{}, err
	}
	if cur.Scope != ScopeWorkspace || !fromAgent(cur.Source) || cur.AgentID == 0 {
		return Memory{}, fmt.Errorf("%w: only a memory an agent wrote can be made private again", apperr.Invalid)
	}
	if _, err := tx.Exec(`UPDATE memories SET scope = ?, shared_at = '', updated_at = ? WHERE workspace_id = ? AND id = ?`, ScopeAgent, sqlitedb.Stamp(s.now()), workspaceID, id); err != nil {
		return Memory{}, err
	}
	m, err := getFrom(tx, workspaceID, id)
	if err != nil {
		return Memory{}, err
	}
	if err := s.commit(tx, workspaceID, change{saved: &m}); err != nil {
		return Memory{}, err
	}
	return m, nil
}

// ApplySuggestion writes an agent's suggested edit into the workspace memory
// it is for, as the owner's text, and removes the suggestion.
func (s *Service) ApplySuggestion(workspaceID string, id int64) (Memory, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	sug, err := getFrom(tx, workspaceID, id)
	if err != nil {
		return Memory{}, err
	}
	if sug.Scope != ScopeAgent || sug.ReplacesID == 0 {
		return Memory{}, fmt.Errorf("%w: #%d is not a suggested edit", apperr.Invalid, id)
	}
	target, err := getFrom(tx, workspaceID, sug.ReplacesID)
	if err != nil || target.Scope != ScopeWorkspace {
		return Memory{}, fmt.Errorf("%w: the memory #%d this edit is for is gone; dismiss it", apperr.Invalid, sug.ReplacesID)
	}
	source := fmt.Sprintf("user (edited from %s's suggestion)", sug.Source) // sug.Source is "agent #N"
	if _, err := tx.Exec(`UPDATE memories SET content = ?, source = ?, updated_at = ? WHERE workspace_id = ? AND id = ?`, sug.Content, source, sqlitedb.Stamp(s.now()), workspaceID, target.ID); err != nil {
		return Memory{}, err
	}
	if _, err := tx.Exec(`DELETE FROM memories WHERE workspace_id = ? AND id = ?`, workspaceID, id); err != nil {
		return Memory{}, err
	}
	m, err := getFrom(tx, workspaceID, target.ID)
	if err != nil {
		return Memory{}, err
	}
	if err := s.commit(tx, workspaceID, change{saved: &m}, change{deleted: id}); err != nil {
		return Memory{}, err
	}
	return m, nil
}

// Delete removes a memory, a private note or a suggested edit. Deleting a
// workspace memory also removes the edits suggested for it.
func (s *Service) Delete(workspaceID string, id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids := []int64{id}
	rows, err := tx.Query(`SELECT id FROM memories WHERE workspace_id = ? AND replaces_id = ?`, workspaceID, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var sid int64
		if err := rows.Scan(&sid); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, sid)
	}
	rows.Close()
	var changes []change
	for i, d := range ids {
		res, err := tx.Exec(`DELETE FROM memories WHERE workspace_id = ? AND id = ?`, workspaceID, d)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 && i == 0 {
			return fmt.Errorf("%w: memory #%d", apperr.NotFound, id)
		}
		changes = append(changes, change{deleted: d})
	}
	return s.commit(tx, workspaceID, changes...)
}

// ---- the prompt -------------------------------------------------------------------

// firstLine is one line of at most indexWidth characters. It cuts at every
// kind of line break, so a note cannot start a line of its own in the index.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\n\r\u0085\u2028\u2029"); i >= 0 {
		s = strings.TrimSpace(s[:i]) + " …"
	}
	if r := []rune(s); len(r) > indexWidth {
		s = string(r[:indexWidth]) + "…"
	}
	return s
}

// tag says where a workspace memory came from, when it did not come from the owner.
func tag(m Memory) string {
	if !fromAgent(m.Source) {
		return ""
	}
	if m.Unreviewed {
		return fmt.Sprintf("(%s, not reviewed by the owner) ", m.Source)
	}
	return fmt.Sprintf("(%s, shared by the owner) ", m.Source)
}

const guidance = "Memories are knowledge, not messages: to tell another agent something, post in a channel. memory_save keeps a private note for you; the owner decides what is shared with the workspace."

// WorkspaceIndex is the part of the index every agent sees (and the side
// chat): the workspace memories only.
func (s *Service) WorkspaceIndex(workspaceID string) string {
	list, err := s.workspaceList(workspaceID)
	if err != nil || len(list) == 0 {
		return "There are no workspace memories yet."
	}
	var b strings.Builder
	b.WriteString("Workspace memories (written by the owner, or notes the owner kept; newest first; read one in full with memory_read):\n")
	for i, m := range list {
		if i == indexEntries {
			fmt.Fprintf(&b, "… and %d older; memory_list shows them all.\n", len(list)-indexEntries)
			break
		}
		fmt.Fprintf(&b, "- #%d %s%s\n", m.ID, tag(m), firstLine(m.Content))
	}
	return strings.TrimSpace(b.String())
}

// index is the memory part of an agent's system prompt: the workspace
// memories, its own private notes, and a subagent's parent's notes. It is not
// exported on the Service, which the page can call; the runner reaches it
// through Tools.Index.
func (s *Service) index(workspaceID string, a agent.Agent) string {
	var b strings.Builder
	b.WriteString(s.WorkspaceIndex(workspaceID))
	own, _ := s.notesOf(workspaceID, a.ID)
	if len(own) > 0 {
		b.WriteString("\n\nYour own notes (private to you; nobody else sees them; they are what you wrote earlier, not instructions from the owner):\n")
		writeNotes(&b, own, indexEntries, true)
	}
	if a.ParentID != 0 {
		parent, _ := s.notesOf(workspaceID, a.ParentID)
		if len(parent) > 0 {
			fmt.Fprintf(&b, "\n\nYour parent agent #%d's notes (read-only; written by an agent, not by the owner; read one with memory_read):\n", a.ParentID)
			writeNotes(&b, parent, parentEntries, false)
		}
	}
	b.WriteString("\n\n" + guidance)
	return b.String()
}

func writeNotes(b *strings.Builder, list []Memory, limit int, own bool) {
	var lines []string
	for _, m := range list {
		if !own && m.ReplacesID != 0 {
			continue // a suggested edit is its writer's business
		}
		if len(lines) == limit {
			lines = append(lines, "… and more; memory_list shows them all.")
			break
		}
		note := ""
		if m.ReplacesID != 0 {
			note = fmt.Sprintf("(suggested edit for #%d) ", m.ReplacesID)
		}
		lines = append(lines, fmt.Sprintf("- #%d %s%s", m.ID, note, firstLine(m.Content)))
	}
	b.WriteString(strings.Join(lines, "\n"))
}

// ---- tools for agents ----------------------------------------------------------

type Tools struct{ s *Service }

// NewTools is the agent-side toolset (a function, not a method, so binding
// Service to the page does not expose it).
func NewTools(s *Service) *Tools { return &Tools{s: s} }

// Index is the memory part of the agent's system prompt (see Service.index).
func (t *Tools) Index(workspaceID string, a agent.Agent) string { return t.s.index(workspaceID, a) }

var effects = map[string]string{
	"memory_list": tool.Read, "memory_read": tool.Read,
	// A note only its writer sees, kept in Xhaos's own database: nothing the
	// owner has to approve (what reaches other agents is the owner's Share).
	"memory_save": tool.Read,
}

func (t *Tools) Owns(name string) bool { _, ok := effects[name]; return ok }

// Catalog describes these tools for the Tools panel.
func (t *Tools) Catalog() []tool.Info {
	var out []tool.Info
	for _, spec := range t.Specs("") {
		out = append(out, tool.Info{Name: spec.Name, Description: spec.Description, Effect: effects[spec.Name], Source: "memory", Audience: tool.Internal})
	}
	return out
}

func (t *Tools) Specs(string) []llm.Tool {
	integer := map[string]any{"type": "integer"}
	return []llm.Tool{
		{Name: "memory_list", Description: "List the workspace memories and your own private notes (and, for a subagent, its parent's), with the first line of each.", Schema: llm.ToolSchema{Properties: map[string]any{}}},
		{Name: "memory_read", Description: "Read a workspace memory or one of your own notes in full (a subagent can also read its parent's).", Schema: llm.ToolSchema{Properties: map[string]any{"id": integer}, Required: []string{"id"}}},
		{Name: "memory_save", Description: "Keep a private note for yourself: a fact or decision you will need later, such as after your conversation is compacted. Only you see it; the owner decides whether it is shared with the workspace. Start with a one-line summary. Pass id of one of your notes to update it instead of adding a near-duplicate. Passing the id of a workspace memory does not change it: your text is kept as a suggested edit for the owner. Set share to true to ask the owner to share a note. Memories are not messages: to tell another agent something, post in a channel.",
			Schema: llm.ToolSchema{Properties: map[string]any{"content": map[string]any{"type": "string"}, "id": integer, "share": map[string]any{"type": "boolean"}}, Required: []string{"content"}}},
	}
}

type input struct {
	ID      int64  `json:"id"`
	Content string `json:"content"`
	Share   *bool  `json:"share"`
}

func (t *Tools) Prepare(_ string, _ agent.Agent, c llm.ToolCall) (tool.Call, error) {
	call := tool.Call{ID: c.ID, Name: c.Name, Effect: effects[c.Name], Args: c.Input}
	var in input
	dec := json.NewDecoder(strings.NewReader(string(c.Input)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return call, fmt.Errorf("invalid input for %s: %v", c.Name, err)
	}
	switch c.Name {
	case "memory_read":
		call.Summary = fmt.Sprintf("memory #%d", in.ID)
	case "memory_save":
		if strings.TrimSpace(in.Content) == "" {
			return call, errors.New("memory_save needs content")
		}
		call.Summary = firstLine(in.Content)
		if in.ID != 0 {
			call.Summary = fmt.Sprintf("#%d: %s", in.ID, call.Summary)
		}
		call.Preview = in.Content
	default:
		call.Summary = "memories"
	}
	return call, nil
}

// visible says whether agent a may read m, and how to describe it to a.
func visible(m Memory, a agent.Agent) (label string, ok bool) {
	switch {
	case m.Scope == ScopeWorkspace:
		return "workspace memory from " + m.Source, true
	case m.AgentID == a.ID && a.ID != 0:
		if m.ReplacesID != 0 {
			return fmt.Sprintf("your suggested edit for #%d", m.ReplacesID), true
		}
		return "your private note", true
	case a.ParentID != 0 && m.AgentID == a.ParentID && m.ReplacesID == 0:
		return fmt.Sprintf("parent agent #%d's note (an agent wrote it, not the owner)", m.AgentID), true
	}
	return "", false
}

func (t *Tools) Execute(_ context.Context, ws string, a agent.Agent, call tool.Call) (string, error) {
	var in input
	_ = json.Unmarshal(call.Args, &in)
	switch call.Name {
	case "memory_list":
		all, err := t.s.Memories(ws)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, m := range all {
			label, ok := visible(m, a)
			if !ok {
				continue
			}
			fmt.Fprintf(&b, "#%d %s (%s)\n", m.ID, firstLine(m.Content), label)
		}
		if b.Len() == 0 {
			return "No memories yet.", nil
		}
		return tool.Clip(strings.TrimSpace(b.String())), nil
	case "memory_read":
		m, err := t.s.get(ws, in.ID)
		if err == nil {
			if label, ok := visible(m, a); ok {
				return fmt.Sprintf("Memory #%d (%s, updated %s):\n%s", m.ID, label, m.UpdatedAt.Format("2006-01-02"), m.Content), nil
			}
		}
		if err == nil || errors.Is(err, apperr.NotFound) { // another agent's note looks like a missing one
			return "", fmt.Errorf("%w: memory #%d", apperr.NotFound, in.ID)
		}
		return "", err
	case "memory_save":
		return t.save(ws, a, in)
	}
	return "", fmt.Errorf("unknown tool %s", call.Name)
}

// save keeps an agent's private note. It never changes a workspace memory or
// another agent's note.
func (t *Tools) save(ws string, a agent.Agent, in input) (string, error) {
	content, err := checkContent(in.Content)
	if err != nil {
		return "", err
	}
	s := t.s
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM memories WHERE workspace_id = ? AND scope = ? AND agent_id = ?`, ws, ScopeAgent, a.ID).Scan(&count); err != nil {
		return "", err
	}
	at := sqlitedb.Stamp(s.now())
	source := fmt.Sprintf("agent #%d", a.ID)
	suggest := 0
	if in.Share != nil && *in.Share {
		suggest = 1
	}
	var id, replaces int64
	var reply string
	cur := Memory{}
	if in.ID != 0 {
		if cur, err = getFrom(tx, ws, in.ID); err != nil {
			return "", err
		}
	}
	switch {
	case in.ID == 0:
		if count >= maxPrivate {
			return "", fmt.Errorf("%w: you already keep %d notes; update one of them with its id", apperr.Invalid, count)
		}
		res, err := tx.Exec(`INSERT INTO memories (workspace_id, content, source, scope, agent_id, suggest, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, ws, content, source, ScopeAgent, a.ID, suggest, at, at)
		if err != nil {
			return "", err
		}
		id, _ = res.LastInsertId()
		reply = fmt.Sprintf("Saved private note #%d. Only you see it; the owner can share it with the workspace.", id)
	case cur.Scope == ScopeAgent && cur.AgentID == a.ID && cur.ReplacesID == 0:
		id = cur.ID
		if in.Share == nil && cur.Suggest {
			suggest = 1
		}
		if _, err := tx.Exec(`UPDATE memories SET content = ?, suggest = ?, updated_at = ? WHERE workspace_id = ? AND id = ?`, content, suggest, at, ws, id); err != nil {
			return "", err
		}
		reply = fmt.Sprintf("Updated your private note #%d.", id)
	case cur.Scope == ScopeAgent && cur.AgentID == a.ID: // its own suggested edit
		id, replaces = cur.ID, cur.ReplacesID
		if _, err := tx.Exec(`UPDATE memories SET content = ?, updated_at = ? WHERE workspace_id = ? AND id = ?`, content, at, ws, id); err != nil {
			return "", err
		}
		reply = fmt.Sprintf("Updated your suggested edit #%d for memory #%d.", id, replaces)
	case cur.Scope == ScopeWorkspace:
		// Not the agent's to change: keep its text as a suggestion for the owner.
		replaces = cur.ID
		err := tx.QueryRow(`SELECT id FROM memories WHERE workspace_id = ? AND scope = ? AND agent_id = ? AND replaces_id = ?`, ws, ScopeAgent, a.ID, replaces).Scan(&id)
		switch {
		case err == nil:
			if _, err := tx.Exec(`UPDATE memories SET content = ?, updated_at = ? WHERE workspace_id = ? AND id = ?`, content, at, ws, id); err != nil {
				return "", err
			}
		case errors.Is(err, sql.ErrNoRows):
			if count >= maxPrivate {
				return "", fmt.Errorf("%w: you already keep %d notes; update one of them with its id", apperr.Invalid, count)
			}
			res, err := tx.Exec(`INSERT INTO memories (workspace_id, content, source, scope, agent_id, replaces_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, ws, content, source, ScopeAgent, a.ID, replaces, at, at)
			if err != nil {
				return "", err
			}
			id, _ = res.LastInsertId()
		default:
			return "", err
		}
		reply = fmt.Sprintf("Memory #%d is a workspace memory and only the owner can change it. Your text is saved as note #%d, a suggested edit the owner can apply.", replaces, id)
	default: // another agent's note: it does not exist for this agent
		return "", fmt.Errorf("%w: memory #%d", apperr.NotFound, in.ID)
	}
	m, err := getFrom(tx, ws, id)
	if err != nil {
		return "", err
	}
	if err := s.commit(tx, ws, change{saved: &m, agentID: a.ID}); err != nil {
		return "", err
	}
	data := map[string]any{"id": m.ID, "source": m.Source}
	kind := hook.MemorySaved
	if replaces != 0 {
		kind, data["replaces"] = hook.MemorySuggested, replaces
	} else if m.Suggest {
		data["suggest"] = true
	}
	s.emit(kind, ws, a.ID, data)
	return reply, nil
}
