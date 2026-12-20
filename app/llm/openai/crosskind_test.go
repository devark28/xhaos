package openai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

// History made by another provider kind, native replies included, goes out as
// plain Chat Completions messages: text, tool calls and their results.
func TestHistoryFromOtherProviderKinds(t *testing.T) {
	native := json.RawMessage(`[{"role":"assistant","content":[{"type":"thinking","thinking":"RAW-LEAK","signature":"x"}]}]`)
	for _, kind := range []string{"anthropic", "claude-cli", "codex-cli"} {
		t.Run(kind+" to openai", func(t *testing.T) {
			srv, got, _ := server(t, `{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
			turn := llm.Turn{Model: "m", Messages: []llm.Message{
				{Role: "user", Text: "first"},
				{Role: "assistant", Text: "looking", RawKind: kind, Raw: native, StripThinking: true, Calls: []llm.ToolCall{{ID: "call_1", Name: "read_file", Input: json.RawMessage(`{"path":"a.txt"}`)}}},
				{Role: "user", Results: []llm.ToolResult{{CallID: "call_1", Content: "hello"}}},
				{Role: "assistant", Text: "done", RawKind: kind, Raw: native},
				{Role: "user", Text: "next"},
			}}
			if _, err := (Adapter{}).Stream(context.Background(), llm.Credentials{BaseURL: srv.URL + "/v1"}, turn, func(string) {}); err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(*got)
			s := string(body)
			if strings.Contains(s, "RAW-LEAK") || !strings.Contains(s, `"tool_call_id":"call_1"`) || !strings.Contains(s, `"id":"call_1"`) || !strings.Contains(s, `"looking"`) || !strings.Contains(s, `"done"`) {
				t.Fatalf("request = %s", s)
			}
			roles := []string{}
			for _, m := range (*got)["messages"].([]any) {
				roles = append(roles, m.(map[string]any)["role"].(string))
			}
			if strings.Join(roles, ",") != "user,assistant,tool,assistant,user" {
				t.Fatalf("roles = %v", roles)
			}
		})
	}
}
