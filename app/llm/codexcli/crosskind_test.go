package codexcli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

// History made by another provider kind, native replies included, is
// restored from its text and tool calls; the native form is never sent.
func TestHistoryFromOtherProviderKinds(t *testing.T) {
	native := json.RawMessage(`[{"role":"assistant","content":[{"type":"thinking","thinking":"RAW-LEAK","signature":"x"}]}]`)
	for _, kind := range []string{"anthropic", "claude-cli", "openai"} {
		t.Run(kind+" to codex-cli", func(t *testing.T) {
			items, input, err := history([]llm.Message{
				{Role: "user", Text: "first"},
				{Role: "assistant", Text: "looking", RawKind: kind, Raw: native, StripThinking: true, Calls: []llm.ToolCall{{ID: "call_1", Name: "read_file", Input: json.RawMessage(`{"path":"a.txt"}`)}}},
				{Role: "user", Results: []llm.ToolResult{{CallID: "call_1", Content: "hello"}}},
				{Role: "assistant", Text: "done", RawKind: kind, Raw: native},
				{Role: "user", Text: "next"},
			})
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(items)
			want := []string{`"first"`, `"looking"`, `"type":"function_call"`, `"call_id":"call_1"`, `"output":"hello"`, `"done"`}
			for _, w := range want {
				if !strings.Contains(string(body), w) {
					t.Fatalf("items lack %s: %s", w, body)
				}
			}
			if strings.Contains(string(body), "RAW-LEAK") || len(input) != 1 || input[0].(map[string]any)["text"] != "next" {
				t.Fatalf("items = %s, input = %v", body, input)
			}
		})
	}
}
