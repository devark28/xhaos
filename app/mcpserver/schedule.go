package mcpserver

import (
	"context"
	"fmt"

	"github.com/devark28/xhaos/app/apperr"
)

type scheduleCreateIn struct {
	Cron      string `json:"cron"`
	Prompt    string `json:"prompt"`
	Recurring bool   `json:"recurring"`
}
type scheduleDeleteIn struct {
	ID int64 `json:"id"`
}

func (s *Server) scheduleCaller(id identity) error {
	if id.TokenID != localToken || id.SupervisorID == 0 {
		return fmt.Errorf("%w: schedules belong to the calling supervisor chat", apperr.Invalid)
	}
	if s.d.Schedules == nil {
		return fmt.Errorf("schedules unavailable")
	}
	return nil
}
func (s *Server) scheduleCreate(_ context.Context, id identity, in scheduleCreateIn) (any, error) {
	if err := s.scheduleCaller(id); err != nil {
		return nil, err
	}
	return s.d.Schedules.Create(id.Workspace, id.SupervisorID, in.Cron, in.Prompt, in.Recurring)
}
func (s *Server) scheduleList(_ context.Context, id identity, _ struct{}) (any, error) {
	if err := s.scheduleCaller(id); err != nil {
		return nil, err
	}
	rows, err := s.d.Schedules.List(id.Workspace, id.SupervisorID)
	return map[string]any{"schedules": rows}, err
}
func (s *Server) scheduleDelete(_ context.Context, id identity, in scheduleDeleteIn) (any, error) {
	if err := s.scheduleCaller(id); err != nil {
		return nil, err
	}
	err := s.d.Schedules.Delete(id.Workspace, id.SupervisorID, in.ID)
	return map[string]any{"deleted": in.ID}, err
}
