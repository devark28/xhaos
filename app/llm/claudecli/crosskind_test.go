package claudecli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

// History made by another provider kind, native replies included, is
// restored from its text and tool calls. The native reply of an Anthropic API
// provider is a different shape from Claude Code's own and must not be replayed.
func TestHistoryFromOtherProviderKinds(t *testing.T) {
	native := json.RawMessage(`{"id":"m","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"RAW-LEAK","signature":"x"}]}`)
	for _, kind := range []string{"anthropic", "codex-cli", "openai"} {
		t.Run(kind+" to claude-cli", func(t *testing.T) {
			turn := llm.Turn{Model: "claude-sonnet-5-5", Tools: []llm.Tool{readFile}, Messages: []llm.Message{
				{Role: "user", Text: "first"},
				{Role: "assistant", Text: "looking", RawKind: kind, Raw: native, StripThinking: true, Calls: []llm.ToolCall{{ID: "call_1", Name: "read_file", Input: json.RawMessage(`{"path":"a.txt"}`)}}},
				{Role: "user", Results: []llm.ToolResult{{CallID: "call_1", Content: "hello"}}},
				{Role: "assistant", Text: "done", RawKind: kind, Raw: native},
				{Role: "user", Text: "next"},
			}}
			n, err := toolNames(turn.Tools)
			if err != nil {
				t.Fatal(err)
			}
			out, err := frames(turn.Messages, n)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(out)
			s := string(body)
			if strings.Contains(s, "RAW-LEAK") || !strings.Contains(s, `"id":"call_1"`) || !strings.Contains(s, `"tool_use_id":"call_1"`) || !strings.Contains(s, `"looking"`) || !strings.Contains(s, `"done"`) {
				t.Fatalf("frames = %s", s)
			}
		})
	}
}
