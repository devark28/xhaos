package agent

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
)

// ElideAbove is how long (in bytes) a finished tool call's output, or a
// write's diff, can be before a page gets it only when the call is opened.
// Both show inside a closed <details>, and a snapshot of a busy workspace
// carried megabytes of them.
const ElideAbove = 1024

// elideForPages shrinks a run of transcript events for the pages (it is
// applied after slim, and only to what goes to a page; the log is unchanged):
//
//   - a tool event a later event for the same call replaces (the page shows a
//     call's latest state) loses its output and diff;
//   - a finished call's output, or a write's diff, longer than ElideAbove is
//     left out and the event says Elided: the page asks for it (ToolEvent)
//     when the call is opened.
//
// A call waiting for the owner, an ask_user call and a board write keep
// everything: the page shows them without being opened, or reads them.
func elideForPages(events []eventlog.Event) []eventlog.Event {
	latest := map[string]int{} // agent+call -> index of its last event
	for i, e := range events {
		if d, ok := toolOf(e); ok {
			latest[fmt.Sprintf("%d/%s", e.AgentID, d.CallID)] = i
		}
	}
	for i, e := range events {
		d, ok := toolOf(e)
		if !ok || d.Name == "ask_user" {
			continue
		}
		changed := false
		if latest[fmt.Sprintf("%d/%s", e.AgentID, d.CallID)] != i {
			changed = d.Output != "" || d.Preview != ""
			d.Output, d.Preview = "", ""
		} else if d.State != ToolPending && (!strings.HasPrefix(d.Name, "board_") || d.Name == "board_read" || d.Name == "board_list") {
			if len(d.Output) > ElideAbove {
				d.Output, d.Elided, changed = "", true, true
			}
			if d.Effect == "write" && !strings.HasPrefix(d.Name, "mcp__") && len(d.Preview) > ElideAbove {
				d.Preview, d.Elided, changed = "", true, true
			}
		}
		if !changed {
			continue
		}
		if data, err := json.Marshal(d); err == nil {
			events[i].Data = data
		}
	}
	return events
}

func toolOf(e eventlog.Event) (ToolData, bool) {
	var d ToolData
	if e.Kind != EventTool || json.Unmarshal(e.Data, &d) != nil {
		return d, false
	}
	return d, true
}

// ToolEvent returns one of an agent's tool events whole: what a page asks for
// when it opens a call the snapshot or a page of history sent without its output.
func (s *Service) ToolEvent(workspaceID string, agentID, seq int64) (eventlog.Event, error) {
	e, err := eventlog.Get(s.db, workspaceID, agentID, seq)
	if errors.Is(err, sql.ErrNoRows) {
		return e, fmt.Errorf("%w: event %d of agent #%d", apperr.NotFound, seq, agentID)
	}
	if err != nil {
		return e, err
	}
	if e.Kind != EventTool {
		return eventlog.Event{}, fmt.Errorf("%w: event %d is not a tool call", apperr.NotFound, seq)
	}
	return e, nil
}
