package agent

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/idempotency"
)

// ModelData is an agent.model event: the provider and model in place now, what
// they replace, and who switched them. The event's own time says when.
type ModelData struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// FromProvider and FromModel are what the agent ran on before.
	FromProvider string `json:"fromProvider,omitempty"`
	FromModel    string `json:"fromModel,omitempty"`
	// By names an MCP client (its token's name) that switched it for the
	// owner. Empty: the owner, from the page.
	By string `json:"by,omitempty"`
	// ByHook names the hook that switched it (Settings → Hooks).
	ByHook string `json:"byHook,omitempty"`
	// ByAgent is the agent that asked to switch itself (the owner approved
	// it); Reason is why it gave. Both empty for the owner and MCP.
	ByAgent int64  `json:"byAgent,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// Running is true when a turn was running: it finishes on the model it
	// started with, and the next turn uses the new one.
	Running bool `json:"running,omitempty"`
}

// ModelRequest switches one agent to another provider and model (SetModel).
type ModelRequest struct {
	IdempotencyKey string `json:"idempotencyKey"`
	WorkspaceID    string `json:"workspaceId"`
	AgentID        int64  `json:"agentId"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	// Via: see MessageData.Via. Never read from a client call (json "-").
	Via string `json:"-"`
	// SelfBy is set when the agent asked to switch itself (and the owner
	// approved): its number. SelfReason is the reason it gave. Never read
	// from a client call.
	SelfBy     int64  `json:"-"`
	SelfReason string `json:"-"`
	// ByHook is the name of the hook that switches it. Never read from a client call.
	ByHook string `json:"-"`
}

// SetModel switches an agent's provider and model; its next turn uses them.
// It is the owner's, or an MCP client's with the drive scope. The transcript
// stays: a reply replays its thinking blocks only to the model that wrote
// them, and only the adapter of the kind that made it replays the provider's
// own form of the reply (package run). A turn in progress finishes with the
// model it started with: the runner reads the agent once at the start of a
// turn. The change is recorded in the history, with who made it.
func (s *Service) SetModel(req ModelRequest) (Agent, error) {
	req.Provider, req.Model = strings.TrimSpace(req.Provider), strings.TrimSpace(req.Model)
	if req.Provider == "" || req.Model == "" {
		return Agent{}, fmt.Errorf("%w: choose a provider and a model", apperr.Invalid)
	}
	var out Agent
	var events []eventlog.Event
	replayed, err := idempotency.Run(s.db, "agent.SetModel", req.IdempotencyKey, req, &out, func(tx *sql.Tx) error {
		a, err := get(tx, req.WorkspaceID, req.AgentID)
		if err != nil {
			return err
		}
		if a.Status == StatusTerminated {
			return fmt.Errorf("%w: agent #%d is terminated", apperr.Conflict, a.ID)
		}
		out = a
		if a.Provider == req.Provider && a.Model == req.Model {
			return nil
		}
		if _, err := tx.Exec(`UPDATE agents SET provider = ?, model = ? WHERE workspace_id = ? AND id = ?`, req.Provider, req.Model, req.WorkspaceID, a.ID); err != nil {
			return err
		}
		at := s.now()
		running := a.Status == StatusRunning
		ev, err := eventlog.Append(tx, req.WorkspaceID, a.ID, EventModel, ModelData{Provider: req.Provider, Model: req.Model,
			FromProvider: a.Provider, FromModel: a.Model, By: req.Via, ByHook: req.ByHook, ByAgent: req.SelfBy, Reason: req.SelfReason, Running: running}, at)
		if err != nil {
			return err
		}
		who := "you"
		switch {
		case req.SelfBy != 0:
			who = fmt.Sprintf("agent #%d itself, with your approval", req.SelfBy)
		case req.ByHook != "":
			who = fmt.Sprintf("the hook %q", req.ByHook)
		case req.Via != "":
			who = fmt.Sprintf("%q through MCP", req.Via)
		}
		body := fmt.Sprintf("Model changed from %s %s to %s %s by %s.", a.Provider, a.Model, req.Provider, req.Model, who)
		if req.SelfReason != "" {
			body += " Reason: " + strings.TrimRight(req.SelfReason, ".!? ") + "."
		}
		if running {
			body += fmt.Sprintf(" The turn in progress finishes on %s; the next turn uses %s.", a.Model, req.Model)
		}
		note, err := eventlog.Append(tx, req.WorkspaceID, a.ID, EventMessage, MessageData{From: FromSystem, Body: body, Via: req.Via}, at)
		if err != nil {
			return err
		}
		events = append(events, ev, note)
		out.Provider, out.Model = req.Provider, req.Model
		return nil
	})
	if err != nil {
		return Agent{}, err
	}
	if !replayed {
		s.emit(events)
	}
	return out, nil
}
