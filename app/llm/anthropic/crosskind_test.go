package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

// History made by another provider kind replays from its text and tool calls.
// The native form (Raw) of a claude-cli reply is a different shape and must
// not be parsed or sent; nor must anything the other kinds left in it.
func TestHistoryFromOtherProviderKinds(t *testing.T) {
	foreign := map[string]json.RawMessage{
		"claude-cli": json.RawMessage(`[{"role":"assistant","content":[{"type":"thinking","thinking":"RAW-LEAK","signature":"x"},{"type":"tool_use","id":"RAW-LEAK","name":"x","input":{}}]}]`),
		"codex-cli":  nil,
		"openai":     nil,
	}
	for kind, raw := range foreign {
		t.Run(kind+" to anthropic", func(t *testing.T) {
			out, err := params([]llm.Message{
				{Role: "user", Text: "first"},
				{Role: "assistant", Text: "looking", RawKind: kind, Raw: raw, StripThinking: true, Calls: []llm.ToolCall{{ID: "call_1", Name: "read_file", Input: json.RawMessage(`{"path":"a.txt"}`)}}},
				{Role: "user", Results: []llm.ToolResult{{CallID: "call_1", Content: "hello"}}},
				{Role: "assistant", Text: "done", RawKind: kind, Raw: raw},
				{Role: "user", Text: "next"},
			})
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(out)
			s := string(body)
			if strings.Contains(s, "RAW-LEAK") || !strings.Contains(s, `"id":"call_1"`) || !strings.Contains(s, `"tool_use_id":"call_1"`) ||
				!strings.Contains(s, `"looking"`) || !strings.Contains(s, `"done"`) || len(out) != 5 {
				t.Fatalf("request = %s", s)
			}
		})
	}
}
