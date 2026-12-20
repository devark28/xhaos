package run_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/provider"
)

func writeLines(t *testing.T, root, name string, n int) {
	t.Helper()
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %d of the big file, padding padding padding padding\n", i)
	}
	if err := os.WriteFile(filepath.Join(root, name), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// What the model sees of a tool round: each result is cut for the window it has,
// and says where to continue.
func modelSaw(t *testing.T, window int64, calls ...llm.ToolCall) string {
	t.Helper()
	root := t.TempDir()
	writeLines(t, root, "big.txt", 4_000) // about 230 KB
	h := setupIn(t, root, toolModel(calls))
	if _, err := h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}, ContextTokens: window}); err != nil {
		t.Fatal(err)
	}
	auto := policy.Policy{Access: "rw", Review: "auto", Commit: "review"}
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "go", Provider: "f", Model: "m1", Policy: &auto})
	h.waitStatus(t, a.ID, agent.StatusComplete)
	return h.lastReply(t)
}

func TestAResultIsCutForASmallWindowAndSaysWhereToContinue(t *testing.T) {
	got := modelSaw(t, 8_000, tc("r", "read_file", map[string]any{"path": "big.txt"}))
	if len(got) > 4_000+900 {
		t.Fatalf("the model was given %d bytes of a 4,000 byte allowance", len(got))
	}
	shown := strings.Count(got[:strings.Index(got, "… result cut")], "\n")
	want := fmt.Sprintf("call read_file with offset=%d", shown+1)
	if !strings.Contains(got, want) {
		t.Fatalf("%d lines shown, want %q in the note:\n%s", shown, want, got[len(got)-400:])
	}
}

func TestResultsOfOneRoundShareTheRoundsAllowance(t *testing.T) {
	var calls []llm.ToolCall
	for i := 0; i < 6; i++ {
		calls = append(calls, tc(fmt.Sprintf("r%d", i), "read_file", map[string]any{"path": "big.txt"}))
	}
	got := modelSaw(t, 8_000, calls...) // 4,000 per result, 12,000 for the round
	if len(got) > 12_000+6*1_500 {
		t.Fatalf("six reads gave the model %d bytes; the round's allowance is 12,000 plus short answers", len(got))
	}
	if n := strings.Count(got, "… result cut"); n != 6 {
		t.Fatalf("%d of 6 results are marked cut", n)
	}
}

func TestA200kWindowKeepsTheToolsOwnLimit(t *testing.T) {
	got := modelSaw(t, 200_000, tc("r", "read_file", map[string]any{"path": "big.txt"}))
	if len(got) < 29_000 || len(got) > 31_000 {
		t.Fatalf("got %d bytes, want about 30,000", len(got))
	}
	if strings.Contains(got, "output cut at") || !strings.Contains(got, "call read_file with offset=") {
		t.Fatalf("the tool's own note was not replaced:\n%s", got[len(got)-300:])
	}
}

// A model whose every reply reports the window as nearly full, and which keeps
// asking for the same read: the compaction loop. After three compactions the
// agent stops and says why, instead of summarizing for ever.
func TestAnAgentThatRefillsItsContextStopsAfterThreeCompactions(t *testing.T) {
	root := t.TempDir()
	writeLines(t, root, "big.txt", 400)
	compacted := 0
	h := setupIn(t, root, func(turn llm.Turn) (llm.Result, error) {
		if strings.HasPrefix(turn.System, "You compact") {
			compacted++
			return llm.Result{Text: fmt.Sprintf("SUMMARY %d", compacted), StopReason: "end_turn"}, nil
		}
		return llm.Result{Calls: []llm.ToolCall{tc(fmt.Sprintf("c%d", len(turn.Messages)), "read_file", map[string]any{"path": "big.txt"})},
			StopReason: "tool_use", InputTokens: 900}, nil
	})
	if _, err := h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}, ContextTokens: 1000}); err != nil {
		t.Fatal(err)
	}
	auto := policy.Policy{Access: "rw", Review: "auto", Commit: "review"}
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "read it", Provider: "f", Model: "m1", Policy: &auto})
	h.waitStatus(t, a.ID, agent.StatusAttention)
	if compacted != 3 {
		t.Fatalf("compacted %d times, want 3", compacted)
	}
	var stop string
	for _, raw := range transcript(t, h) {
		var m agent.MessageData
		json.Unmarshal([]byte(raw), &m)
		if m.From == agent.FromSystem {
			stop = m.Body
		}
	}
	if !strings.Contains(stop, "context filled up 3 times") || !strings.Contains(stop, "from read_file") {
		t.Fatalf("system note = %q", stop)
	}
}
