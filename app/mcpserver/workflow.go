package mcpserver

import (
	"context"
	"fmt"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/workflow"
)

// Workflows is what the tools may do with workflows: read them, check a text,
// and save a draft. Switching one on (and approving the commands in it) is
// not here: only the owner does that, on the page.
type Workflows interface {
	Workflows(ws string) ([]workflow.Item, error)
	Check(text string) workflow.Parsed
	SaveDraft(req workflow.SaveRequest) (workflow.Item, error)
}

type workflowRef struct {
	// ID is the workflow's id: the `workflow:` line of its text.
	ID string `json:"id"`
}
type workflowCheckIn struct {
	Text string `json:"text"`
}
type workflowSaveIn struct {
	Text string `json:"text"`
}

func (s *Server) workflowsAvailable() error {
	if s.d.Workflows == nil {
		return fmt.Errorf("workflows unavailable")
	}
	return nil
}

func (s *Server) workflowList(_ context.Context, id identity, _ struct{}) (any, error) {
	if err := s.workflowsAvailable(); err != nil {
		return nil, err
	}
	items, err := s.d.Workflows.Workflows(id.Workspace)
	if err != nil {
		return nil, err
	}
	type row struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Enabled     bool   `json:"enabled"`
		Problems    int    `json:"problems"`
		Blocked     string `json:"blocked,omitempty"`
	}
	out := make([]row, 0, len(items))
	for _, it := range items {
		errs := 0
		for _, p := range it.Problems {
			if p.Level == "error" {
				errs++
			}
		}
		out = append(out, row{it.Slug, it.Name, it.Description, it.Enabled, errs, it.Blocked})
	}
	return map[string]any{"workflows": out}, nil
}

func (s *Server) workflowGet(_ context.Context, id identity, in workflowRef) (any, error) {
	if err := s.workflowsAvailable(); err != nil {
		return nil, err
	}
	items, err := s.d.Workflows.Workflows(id.Workspace)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if it.Slug == in.ID {
			return it, nil
		}
	}
	return nil, fmt.Errorf("%w: workflow %q", apperr.NotFound, in.ID)
}

func (s *Server) workflowCheck(_ context.Context, _ identity, in workflowCheckIn) (any, error) {
	if err := s.workflowsAvailable(); err != nil {
		return nil, err
	}
	p := s.d.Workflows.Check(in.Text)
	return map[string]any{"ok": p.OK, "problems": p.Problems}, nil
}

// workflowSave stores a draft: the text must pass the checker, the workflow is
// off, and nothing in it is approved. A text whose `workflow:` is the id of an
// existing workflow replaces it (and switches it off).
func (s *Server) workflowSave(_ context.Context, id identity, in workflowSaveIn) (any, error) {
	if err := s.workflowsAvailable(); err != nil {
		return nil, err
	}
	req := workflow.SaveRequest{WorkspaceID: id.Workspace, Text: in.Text}
	if p := s.d.Workflows.Check(in.Text); p.Workflow != nil {
		items, err := s.d.Workflows.Workflows(id.Workspace)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.Slug == p.Workflow.ID {
				req.ID = it.ID
			}
		}
	}
	it, err := s.d.Workflows.SaveDraft(req)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": it.Slug, "enabled": it.Enabled, "needs_approval": it.NeedsApproval,
		"note": "Saved as a draft: it is off. Only the owner switches it on, on the Workflows page, and approves any command in it."}, nil
}
