package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/llm"
)

// Supervisor is the name the owner's supervisor chat acts under (Via). A token
// cannot take it, so "via supervisor" on the page always means the chat.
const Supervisor = "supervisor"

// localToken is the identity's TokenID for in-process callers: not a row of
// mcp_tokens, so nothing to revoke and nothing to look up.
const localToken = -1

// Local runs this server's tools in-process, for the supervisor chat (package
// supervisor). It is the same declarations the MCP endpoint serves, with the
// same handlers, scope checks and lock check; only the transport differs.
// The caller holds every scope: what a token with all four may do, no more
// (file changes, commands and protected branches stay the owner's).
type Local struct{ s *Server }

// Local returns the in-process view of the tools.
func (s *Server) Local() *Local { return &Local{s: s} }

func (l *Local) identity(ws string) identity {
	return identity{TokenID: localToken, Workspace: ws, Name: Supervisor, Scopes: slices.Clone(Scopes)}
}

// Names lists the tools, in the order MCP clients see them.
func (l *Local) Names() []string {
	var out []string
	for _, t := range l.s.tools() {
		out = append(out, t.name)
	}
	return out
}

// Spec describes one tool for a model: its name, description and input schema.
func (l *Local) Specs() ([]llm.Tool, error) {
	var out []llm.Tool
	for _, t := range l.s.tools() {
		sc, err := t.schema()
		if err != nil {
			return nil, fmt.Errorf("schema of %s: %w", t.name, err)
		}
		raw, err := json.Marshal(sc)
		if err != nil {
			return nil, err
		}
		var parts struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(raw, &parts); err != nil {
			return nil, err
		}
		if parts.Properties == nil {
			parts.Properties = map[string]any{}
		}
		out = append(out, llm.Tool{Name: t.name, Description: t.desc, Schema: llm.ToolSchema{Properties: parts.Properties, Required: parts.Required}})
	}
	return out, nil
}

// Owns reports whether name is one of the tools.
func (l *Local) Owns(name string) bool { return slices.Contains(l.Names(), name) }

// Call runs a tool for the workspace and returns its result as the MCP
// endpoint would (indented JSON).
func (l *Local) Call(ctx context.Context, ws, name string, input json.RawMessage) (string, error) {
	return l.CallFor(ctx, ws, 0, name, input)
}

// CallFor carries the supervisor chat identity into its schedule tools.
func (l *Local) CallFor(ctx context.Context, ws string, supervisor int64, name string, input json.RawMessage) (string, error) {
	for _, t := range l.s.tools() {
		if t.name != name {
			continue
		}
		id := l.identity(ws)
		id.SupervisorID = supervisor
		if !slices.ContainsFunc(t.scopes, id.has) {
			return "", fmt.Errorf("the supervisor lacks the %s scope", t.scopes)
		}
		if err := l.s.unlocked(id); err != nil {
			return "", err
		}
		out, err := t.run(ctx, id, input)
		if err != nil {
			return "", err
		}
		if shown, ok := out.(*withImage); ok { // this caller has text only
			out = shown.plain
		}
		text, err := json.MarshalIndent(out, "", "  ")
		return string(text), err
	}
	return "", fmt.Errorf("%w: no tool %q", apperr.NotFound, name)
}

var errReserved = errors.New("the name \"" + Supervisor + "\" is the supervisor chat's own; choose another")
