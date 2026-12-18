package codexcli

import (
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

// Codex refuses dynamic tools named "mcp__…" (reserved for its own MCP servers),
// so Xhaos' MCP tools are offered under another name and mapped back.
func TestMCPToolsAvoidCodexReservedPrefix(t *testing.T) {
	tools := []llm.Tool{{Name: "mcp__plane__collection"}, {Name: "read_file"}}
	if err := checkTools(tools); err != nil {
		t.Fatalf("checkTools: %v", err)
	}
	for _, d := range dynamicTools(tools) {
		name := d.(map[string]any)["name"].(string)
		if len(name) >= len(reservedPrefix) && name[:len(reservedPrefix)] == reservedPrefix {
			t.Fatalf("offered %q, which Codex reserves", name)
		}
	}
	if got := wireName("mcp__plane__collection"); got != "xmcp__plane__collection" {
		t.Fatalf("wireName = %q", got)
	}
	if got := toolName("xmcp__plane__collection"); got != "mcp__plane__collection" {
		t.Fatalf("toolName = %q", got)
	}
	if got := toolName("read_file"); got != "read_file" {
		t.Fatalf("toolName(read_file) = %q", got)
	}
	items, _, err := history([]llm.Message{
		{Role: "assistant", Calls: []llm.ToolCall{{ID: "c1", Name: "mcp__plane__collection", Input: []byte(`{}`)}}},
		{Role: "user", Results: []llm.ToolResult{{CallID: "c1", Content: "ok"}}, Text: "next"},
	})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if n := items[0].(map[string]any)["name"]; n != "xmcp__plane__collection" {
		t.Fatalf("history replays the call as %v", n)
	}
	if err := checkTools([]llm.Tool{{Name: "xmcp__a__b"}}); err == nil {
		t.Fatal("a native tool named xmcp__… must be refused: it would be mistaken for an MCP tool")
	}
}
