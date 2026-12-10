package agent_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
)

// SetModel changes the provider and model, notes it in the history, and does
// nothing when asked twice or for the same model.
func TestSetModel(t *testing.T) {
	s, published, _ := open(t)
	a := mustCreate(t, s, agent.CreateRequest{IdempotencyKey: "a", Title: "Worker", Provider: "p1", Model: "m1"})
	*published = nil

	if _, err := s.Agents.SetModel(agent.ModelRequest{IdempotencyKey: "bad", WorkspaceID: ws, AgentID: a.ID, Provider: "p2"}); !errors.Is(err, apperr.Invalid) {
		t.Fatalf("no model: err = %v, want Invalid", err)
	}
	got, err := s.Agents.SetModel(agent.ModelRequest{IdempotencyKey: "m1", WorkspaceID: ws, AgentID: a.ID, Provider: "p2", Model: "m2"})
	if err != nil || got.Provider != "p2" || got.Model != "m2" {
		t.Fatalf("SetModel = %+v, %v", got, err)
	}
	if now := agentNow(t, s.Agents, a.ID); now.Provider != "p2" || now.Model != "m2" {
		t.Fatalf("stored = %s %s", now.Provider, now.Model)
	}
	if k := kinds(*published); len(k) != 2 || k[0] != agent.EventModel || k[1] != agent.EventMessage {
		t.Fatalf("events = %v, want model then a note", k)
	}
	var d agent.ModelData
	if err := json.Unmarshal((*published)[0].Data, &d); err != nil || d.Provider != "p2" || d.Model != "m2" {
		t.Fatalf("model event = %+v, %v", d, err)
	}
	var note agent.MessageData
	json.Unmarshal((*published)[1].Data, &note)
	if note.From != agent.FromSystem || !strings.Contains(note.Body, "from p1 m1 to p2 m2 by you") {
		t.Fatalf("note = %+v", note)
	}

	*published = nil
	for _, key := range []string{"m1", "m2"} { // a retry, then the same model again
		if _, err := s.Agents.SetModel(agent.ModelRequest{IdempotencyKey: key, WorkspaceID: ws, AgentID: a.ID, Provider: "p2", Model: "m2"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(*published) != 0 {
		t.Fatalf("unchanged model published %v", kinds(*published))
	}
	if _, err := s.Agents.SetModel(agent.ModelRequest{IdempotencyKey: "nf", WorkspaceID: ws, AgentID: 99, Provider: "p", Model: "m"}); !errors.Is(err, apperr.NotFound) {
		t.Fatalf("missing agent: err = %v, want NotFound", err)
	}
}
