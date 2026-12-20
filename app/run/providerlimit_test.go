package run_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/provider"
)

// A provider that says its weekly limit is used up stops the agent with the
// reset time in plain words. It is not retried, and a message sent before the
// reset does not call the provider again.
func TestUsedUpLimitStopsTheAgentWithItsResetAndIsNotRetried(t *testing.T) {
	resets := time.Now().Add(30 * time.Hour).UTC()
	var mu sync.Mutex
	calls := 0
	h := setup(t, func(llm.Turn) (llm.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return llm.Result{}, &llm.LimitError{Window: llm.WindowSevenDay, ResetsAt: resets, Detail: "You've hit your limit"}
	})
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}})
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "hi", Provider: "f", Model: "m1"})
	h.waitStatus(t, a.ID, agent.StatusAttention)

	got := strings.Join(transcript(t, h), "\n")
	if !strings.Contains(got, "weekly limit reached, resets ") || !strings.Contains(got, resets.Local().Format("Mon 15:04")) {
		t.Fatalf("the agent did not say when the limit resets:\n%s", got)
	}
	if strings.Contains(got, "Model call failed") || strings.Contains(got, "retrying in") {
		t.Fatalf("a used-up limit was reported as a failure or retried:\n%s", got)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if b := h.s.Limits.Check(ws, "f", "m1"); b == nil || !b.ResetsAt.Equal(resets.Truncate(time.Second)) && !b.ResetsAt.Equal(resets) {
		t.Fatalf("the limit is not on record: %+v", b)
	}

	// Another message before the reset: the provider is not called.
	if _, err := h.s.Agents.Message(agent.MessageRequest{IdempotencyKey: "m", WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: "again"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	h.waitStatus(t, a.ID, agent.StatusAttention)
	if calls != 1 {
		t.Fatalf("the provider was called again before its reset: %d calls", calls)
	}
	if n := strings.Count(strings.Join(transcript(t, h), "\n"), "weekly limit reached, resets "); n != 2 {
		t.Fatalf("the second message was not answered with the reset time (%d)", n)
	}
}
