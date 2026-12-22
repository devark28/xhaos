package agent

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/idempotency"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// A fork is a new agent that starts with another agent's whole context. It
// is copy-on-write: nothing is copied. The fork's row names its source and
// the fork point (fork_of, fork_seq); its conversation is the source's
// agent.message events up to that seq, read in place, then its own. A fork of
// a fork reads through both. Since the run loop and compaction read the
// conversation through Store.Messages, both see one history, and a summary the
// source made carries over.
//
// The source keeps running. What it had in flight at the fork point stays
// its own: a call still open there (running, waiting for approval, an
// ask_user question) gets a "not run here" result in the fork, so the fork
// never runs it again. Nothing that is granted per agent is inherited:
// secret and node grants, danger mode, schedules, subagents, channel
// membership. The fork gets the source's project, policy, provider and model
// (each can be set when forking), and what every agent sees: memories, skills.

// maxForkDepth bounds a chain of forks of forks.
const maxForkDepth = 32

// ForkRequest makes a fork of SourceID (Fork).
type ForkRequest struct {
	IdempotencyKey string `json:"idempotencyKey"`
	WorkspaceID    string `json:"workspaceId"`
	SourceID       int64  `json:"sourceId"`
	// At is the fork point: an agent.message event seq in the source's
	// conversation. 0: its latest message.
	At       int64          `json:"at,omitempty"`
	Title    string         `json:"title,omitempty"`  // one line; default "Fork of #N: <title>"
	Prompt   string         `json:"prompt,omitempty"` // the fork's task; it starts on it at once
	Provider string         `json:"provider,omitempty"`
	Model    string         `json:"model,omitempty"`
	Policy   *policy.Policy `json:"policy,omitempty"` // nil: the source's
	// Brief starts the fork from a summary and the last few turns instead of
	// the whole conversation (Service.Brief); the rest stays searchable.
	Brief bool `json:"brief,omitempty"`
	// ParentID makes the fork a subagent of that agent: spawn_agent with
	// fork, where the parent is the caller. Never from a client.
	ParentID int64  `json:"-"`
	Role     string `json:"-"`
	// Self is the ID of the source's call that made this fork (spawn_agent):
	// in the fork, that call's result says so instead of "not run here".
	Self string `json:"-"`
	Via  string `json:"-"`
}

// segment is one agent's part of a conversation: its messages up to upTo.
type segment struct {
	agent int64
	upTo  int64 // 0: no limit
}

// lineage returns id's chain of sources, id first, with the seq each one is
// read up to (0 for id itself: all of it).
func lineage(q sqlitedb.Querier, workspaceID string, id int64) ([]segment, error) {
	segs := []segment{{agent: id}}
	var limit int64
	for depth := 0; ; depth++ {
		var forkOf, forkSeq int64
		err := q.QueryRow(`SELECT fork_of, fork_seq FROM agents WHERE workspace_id = ? AND id = ?`, workspaceID, id).Scan(&forkOf, &forkSeq)
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("%w: agent #%d in workspace %q", apperr.NotFound, id, workspaceID)
		}
		if err != nil {
			return nil, err
		}
		if forkOf == 0 {
			return segs, nil
		}
		if depth >= maxForkDepth {
			return nil, fmt.Errorf("%w: agent #%d is more than %d forks deep", apperr.Invalid, segs[0].agent, maxForkDepth)
		}
		if limit == 0 || forkSeq < limit {
			limit = forkSeq
		}
		id = forkOf
		segs = append(segs, segment{agent: id, upTo: limit})
	}
}

// lineageMessages returns the agent.message events of id's conversation in
// order: its sources' up to their fork points, then its own.
func lineageMessages(q sqlitedb.Querier, workspaceID string, id int64) ([]eventlog.Event, error) {
	segs, err := lineage(q, workspaceID, id)
	if err != nil {
		return nil, err
	}
	var out []eventlog.Event
	// Oldest source first: its events all come before the next one's fork
	// point, and seqs grow across the workspace.
	for i := len(segs) - 1; i >= 0; i-- {
		var events []eventlog.Event
		if segs[i].upTo == 0 {
			events, err = eventlog.ListAgent(q, workspaceID, segs[i].agent, EventMessage)
		} else {
			events, err = eventlog.ListAgentTo(q, workspaceID, segs[i].agent, EventMessage, segs[i].upTo)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, events...)
	}
	return out, nil
}

// Lineage returns the agents whose history id's conversation is made of, id
// first, each with the seq it is read up to (0: all). History search uses it.
func (st *Store) Lineage(workspaceID string, id int64) ([][2]int64, error) {
	segs, err := lineage(st.db, workspaceID, id)
	if err != nil {
		return nil, err
	}
	out := make([][2]int64, len(segs))
	for i, s := range segs {
		out[i] = [2]int64{s.agent, s.upTo}
	}
	return out, nil
}

// ForkNote is the notice in a fork's transcript, for the owner.
func ForkNote(source Agent, at int64) string {
	return fmt.Sprintf("Forked from #%d %q at event %d. Its conversation up to there is this agent's context; #%d keeps running on its own.", source.ID, source.Title, at, source.ID)
}

// InFlight is the result a fork gets for a call its source had open at the
// fork point.
func InFlight(sourceID int64) string {
	return fmt.Sprintf("Not run here: this agent is a fork of #%d, made while this call was in flight. #%d runs it (or already ran it); its outcome is in #%d's history (history_read), not here. Do not repeat it unless your own task needs it.", sourceID, sourceID, sourceID)
}

// openCalls returns results for the calls of the last reply in history that
// have none yet. self is the call that made the fork, if one did.
func openCalls(history []MessageData, sourceID int64, self string) []llm.ToolResult {
	for i := len(history) - 1; i >= 0; i-- {
		switch history[i].From {
		case FromTool:
			return nil // the latest reply's calls are answered
		case FromAgent:
			var out []llm.ToolResult
			for _, c := range history[i].Calls {
				if c.ID == self && self != "" {
					out = append(out, llm.ToolResult{CallID: c.ID, Content: fmt.Sprintf("This call made you: you are the fork it started, a subagent of #%d. Your task follows.", sourceID)})
					continue
				}
				out = append(out, llm.ToolResult{CallID: c.ID, Content: InFlight(sourceID), IsError: true})
			}
			return out
		}
	}
	return nil
}

// Fork makes a new agent that starts with the source's context (see the top
// of this file). The owner's forks are top-level agents; an agent's
// (spawn_agent with fork) are its subagents. With a prompt the fork starts at
// once; without one it waits for the owner's first message.
func (s *Service) Fork(req ForkRequest) (Agent, error) {
	req.Title = strings.TrimSpace(req.Title)
	if strings.ContainsAny(req.Title, "\r\n") {
		return Agent{}, fmt.Errorf("%w: title must be one line", apperr.Invalid)
	}
	var created Agent
	var events []eventlog.Event
	_, err := idempotency.Run(s.db, "agent.Fork", req.IdempotencyKey, req, &created, func(tx *sql.Tx) error {
		src, err := get(tx, req.WorkspaceID, req.SourceID)
		if err != nil {
			return err
		}
		if src.Role == RoleSupervisor {
			return fmt.Errorf("%w: the supervisor chat cannot be forked", apperr.Invalid)
		}
		history, err := lineageMessages(tx, req.WorkspaceID, src.ID)
		if err != nil {
			return err
		}
		if len(history) == 0 {
			return fmt.Errorf("%w: agent #%d has no conversation to fork yet", apperr.Invalid, src.ID)
		}
		at := history[len(history)-1].Seq
		if req.At != 0 {
			found := -1
			for i, e := range history {
				if e.Seq == req.At {
					found = i
				}
			}
			if found < 0 {
				return fmt.Errorf("%w: event %d is not a message in agent #%d's conversation", apperr.Invalid, req.At, src.ID)
			}
			at, history = req.At, history[:found+1]
		}
		msgs := make([]MessageData, 0, len(history))
		for _, e := range history {
			var m MessageData
			if err := json.Unmarshal(e.Data, &m); err != nil {
				return err
			}
			msgs = append(msgs, m)
		}

		p := src.Policy
		parentID, projectID := int64(0), src.ProjectID
		if req.ParentID != 0 {
			parent, err := get(tx, req.WorkspaceID, req.ParentID)
			if err != nil {
				return err
			}
			if parent.Status == StatusTerminated {
				return fmt.Errorf("%w: parent #%d is terminated", apperr.Conflict, parent.ID)
			}
			if parent.ProjectID != src.ProjectID {
				return fmt.Errorf("%w: a subagent works in its parent's project", apperr.Invalid)
			}
			if !src.Policy.Within(parent.Policy) {
				p = parent.Policy
			}
			if req.Policy != nil && !req.Policy.Within(parent.Policy) {
				return fmt.Errorf("%w: subagent policy exceeds parent #%d", apperr.Invalid, parent.ID)
			}
			parentID = parent.ID
		}
		if req.Policy != nil {
			p = *req.Policy
		}
		if err := p.Validate(); err != nil {
			return err
		}
		provider, model := src.Provider, src.Model
		if req.Provider != "" || req.Model != "" {
			if req.Provider == "" || req.Model == "" {
				return fmt.Errorf("%w: give both a provider and a model, or neither", apperr.Invalid)
			}
			provider, model = req.Provider, req.Model
		}
		title := req.Title
		if title == "" {
			title = TitleFrom(fmt.Sprintf("Fork of #%d: %s", src.ID, src.Title))
		}

		// The fork takes the source's hook depth and chain, so forking an agent
		// a hook started cannot get out of the loop guard (package hook). It is
		// not "started by" the hook: that stays on the source.
		now := s.now()
		res, err := tx.Exec(`INSERT INTO agents (workspace_id, parent_id, title, role, status, provider, model, access, review, commit_policy, created_at, project_id, title_auto, fork_of, fork_seq, hook_depth, hook_chain)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
			req.WorkspaceID, sqlitedb.NullID(parentID), title, req.Role, StatusIdle, provider, model,
			p.Access, p.Review, p.Commit, sqlitedb.Stamp(now), sqlitedb.NullID(projectID), src.ID, at, src.HookDepth, src.HookChain)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		if created, err = get(tx, req.WorkspaceID, id); err != nil {
			return err
		}
		add := func(kind string, data any) error {
			ev, err := eventlog.Append(tx, req.WorkspaceID, id, kind, data, now)
			if err == nil {
				events = append(events, ev)
			}
			return err
		}
		if err := add(EventCreated, created); err != nil {
			return err
		}
		if err := add(EventMessage, MessageData{From: FromSystem, Body: ForkNote(src, at)}); err != nil {
			return err
		}
		if results := openCalls(msgs, src.ID, req.Self); len(results) > 0 {
			stub := MessageData{From: FromTool, Results: results}
			if err := add(EventMessage, stub); err != nil {
				return err
			}
			msgs = append(msgs, stub)
		}
		if req.Brief && s.Brief != nil {
			if summary, ok := s.Brief(src, at, msgs); ok {
				if err := add(EventMessage, summary); err != nil {
					return err
				}
			}
		}
		if strings.TrimSpace(req.Prompt) != "" {
			if err := add(EventMessage, MessageData{From: FromOwner, Body: req.Prompt, Via: req.Via}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Agent{}, err
	}
	s.emit(events)
	if strings.TrimSpace(req.Prompt) != "" {
		s.wake(req.WorkspaceID, created.ID)
	}
	return created, nil
}

// InProject returns the IDs of the agents in the workspace's project (none
// for project 0: an agent there sees only itself). History search uses it.
func (st *Store) InProject(workspaceID string, projectID int64) ([]int64, error) {
	if projectID == 0 {
		return nil, nil
	}
	rows, err := st.db.Query(`SELECT id FROM agents WHERE workspace_id = ? AND project_id = ? ORDER BY id`, workspaceID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
