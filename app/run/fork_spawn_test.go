package run_test

import (
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/provider"
)

// spawn_agent with fork makes a subagent that starts with the caller's
// conversation; the spawn call itself tells the fork it made it.
func TestSpawnAgentFork(t *testing.T) {
	spawn := tc("s", "spawn_agent", map[string]any{"task": "check the other branch", "fork": true})
	h := setup(t, toolModel([]llm.ToolCall{spawn}))
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}})
	auto := policy.Policy{Access: "rw", Review: "auto", Commit: "allowed"}
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "plan", Provider: "f", Model: "m1", Policy: &auto})
	h.waitStatus(t, a.ID, agent.StatusComplete)
	snap, _ := h.s.Agents.Snapshot(ws)
	var child agent.Agent
	for _, x := range snap.Agents {
		if x.ParentID == a.ID {
			child = x
		}
	}
	if child.ID == 0 || child.ForkOf != a.ID || child.Role != "Subagent" {
		t.Fatalf("child = %+v", child)
	}
	h.waitStatus(t, child.ID, agent.StatusComplete)
	turns := h.turnsOf(child.ID)
	if len(turns) == 0 {
		t.Fatal("the fork never ran")
	}
	msgs := turns[0].Messages
	if len(msgs) != 4 || msgs[0].Text != "plan" || msgs[1].Calls[0].ID != "s" || msgs[2].Results[0].IsError ||
		!strings.Contains(msgs[2].Results[0].Content, "This call made you") || !strings.Contains(msgs[3].Text, "check the other branch") {
		t.Fatalf("fork saw %+v", msgs)
	}
	if st := h.tools(t, child.ID); len(st) != 0 {
		t.Fatalf("the fork ran its parent's spawn call: %+v", st)
	}
}
