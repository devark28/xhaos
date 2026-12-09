package agent

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/idempotency"
)

// ModelData is an agent.model event: the provider and model in place now.
type ModelData struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// ModelRequest switches one agent to another provider and model (SetModel).
type ModelRequest struct {
	IdempotencyKey string `json:"idempotencyKey"`
	WorkspaceID    string `json:"workspaceId"`
	AgentID        int64  `json:"agentId"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
}

// SetModel switches an agent's provider and model; its next turn uses them.
// It is the owner's alone, like SetPolicy. The transcript stays: replies made
// with another provider replay without their thinking blocks (the runner
// already does that when the prompt prefix changes). A turn in progress
// finishes with the model it started with. The change is noted in the history.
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
		ev, err := eventlog.Append(tx, req.WorkspaceID, a.ID, EventModel, ModelData{Provider: req.Provider, Model: req.Model}, at)
		if err != nil {
			return err
		}
		note, err := eventlog.Append(tx, req.WorkspaceID, a.ID, EventMessage, MessageData{From: FromSystem,
			Body: fmt.Sprintf("Model changed from %s %s to %s %s by you.", a.Provider, a.Model, req.Provider, req.Model)}, at)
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
