package codexcli

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/devark28/xhaos/app/llm"
)

var toolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// maxToolName is the longest function name the Responses API accepts.
const maxToolName = 64

// Codex reserves tool names that start with "mcp__" for its own MCP servers and
// refuses a dynamic tool named that way, so Xhaos' MCP tools ("mcp__<server>__<tool>")
// go to Codex as "xmcp__<server>__<tool>" and come back under their own name.
const (
	reservedPrefix = "mcp__"
	wirePrefix     = "xmcp__"
)

// wireName is the name a tool is offered to Codex under.
func wireName(name string) string {
	if strings.HasPrefix(name, reservedPrefix) {
		return "x" + name
	}
	return name
}

// toolName is the Xhaos name of a tool Codex called by its wire name.
func toolName(wire string) string {
	if strings.HasPrefix(wire, wirePrefix) {
		return strings.TrimPrefix(wire, "x")
	}
	return wire
}

// checkTools refuses a tool list Codex could not be given.
func checkTools(tools []llm.Tool) error {
	seen := map[string]bool{}
	for _, t := range tools {
		w := wireName(t.Name)
		switch {
		case !toolNamePattern.MatchString(t.Name):
			return fmt.Errorf("tool name %q is not usable with Codex", t.Name)
		case len(w) > maxToolName:
			return fmt.Errorf("tool name %q is longer than %d characters as offered to Codex (%q), which Codex does not accept", t.Name, maxToolName, w)
		case strings.HasPrefix(t.Name, wirePrefix):
			return fmt.Errorf("tool name %q starts with %q, which Codex tools use for MCP tools", t.Name, wirePrefix)
		case seen[w]:
			return fmt.Errorf("tool name %q is offered twice", t.Name)
		}
		seen[w] = true
	}
	return nil
}

// dynamicTools describes Xhaos' tools to Codex. They are the only tools the
// model has: Codex's own are switched off.
func dynamicTools(tools []llm.Tool) []any {
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		props := t.Schema.Properties
		if props == nil {
			props = map[string]any{}
		}
		schema := map[string]any{"type": "object", "properties": props}
		if len(t.Schema.Required) > 0 {
			schema["required"] = t.Schema.Required
		}
		out = append(out, map[string]any{
			"type": "function", "name": wireName(t.Name), "description": t.Description,
			"inputSchema": schema, "deferLoading": false,
		})
	}
	return out
}

// history turns the conversation into the Responses API items that restore it
// (injected into the thread before the turn), and the input of the last user
// message, which starts the turn. The last user message's tool results are
// injected too: they answer the calls of the message before it.
func history(messages []llm.Message) (items []any, input []any, err error) {
	if len(messages) == 0 || messages[len(messages)-1].Role != "user" {
		return nil, nil, errors.New("the conversation must end with a user message")
	}
	last := len(messages) - 1
	for i, m := range messages {
		if m.Role != "user" {
			if m.Text != "" {
				items = append(items, map[string]any{"type": "message", "role": "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": m.Text}}})
			}
			for _, c := range m.Calls {
				args := string(c.Input)
				if args == "" {
					args = "{}"
				}
				items = append(items, map[string]any{"type": "function_call", "call_id": c.ID, "name": wireName(c.Name), "arguments": args})
			}
			continue
		}
		for _, r := range m.Results {
			out := r.Content
			if r.IsError {
				out = "error: " + out
			}
			items = append(items, map[string]any{"type": "function_call_output", "call_id": r.CallID, "output": out})
		}
		content, err := userContent(m)
		if err != nil {
			return nil, nil, err
		}
		if i == last {
			input = toInput(content)
			continue
		}
		if len(content) > 0 {
			items = append(items, map[string]any{"type": "message", "role": "user", "content": content})
		}
	}
	if input == nil {
		input = []any{}
	}
	return items, input, nil
}

// userContent is the text and images of a user message, as Responses API content.
func userContent(m llm.Message) ([]any, error) {
	var content []any
	if m.Text != "" {
		content = append(content, map[string]any{"type": "input_text", "text": m.Text})
	}
	for _, f := range m.Files {
		if f.Type == "application/pdf" {
			return nil, fmt.Errorf("%s is a PDF, and Codex turns take images only; attach it as text or images", f.Name)
		}
		content = append(content, map[string]any{"type": "input_image",
			"image_url": "data:" + f.Type + ";base64," + base64.StdEncoding.EncodeToString(f.Data)})
	}
	return content, nil
}

// toInput is the same content as the UserInput items that start a turn.
func toInput(content []any) []any {
	out := make([]any, 0, len(content))
	for _, c := range content {
		m, _ := c.(map[string]any)
		switch m["type"] {
		case "input_text":
			out = append(out, map[string]any{"type": "text", "text": m["text"]})
		case "input_image":
			out = append(out, map[string]any{"type": "image", "url": m["image_url"]})
		}
	}
	return out
}
