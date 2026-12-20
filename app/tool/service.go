package tool

import "github.com/devark28/xhaos/app/sandbox"

// Audience says who calls a tool. Every tool declares one, in its registry
// entry (Info here, toolDef in package mcpserver); a test checks the two
// registries agree, so a tool never reaches a caller nobody chose for it.
type Audience string

const (
	// Internal tools are the agent's own: a running agent calls them, and the
	// owner's policy gates them.
	Internal Audience = "internal"
	// External tools are the MCP endpoint's: the owner's tokens and the
	// supervisor chat call them, scoped by the token.
	External Audience = "external"
	// Both is a tool in both registries, same name and same meaning:
	// set_model, for example, is the owner's switch through MCP and the
	// agent's own request (which always asks the owner).
	Both Audience = "both"
)

// Info describes one tool for the owner's tools panel.
type Info struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Effect      string   `json:"effect"`   // read, write, or exec: what the policy gate checks
	Source      string   `json:"source"`   // "built-in", "channels", "memory" or "boards" (MCP tools are listed per server); "mcp" is the endpoint's own tools
	Audience    Audience `json:"audience"` // who calls it: internal, external or both
	// Scopes, for an external tool: the token scopes that reach it (any one).
	Scopes []string `json:"scopes,omitempty"`
}

// Catalog is what agents can call.
type Catalog struct {
	Tools   []Info         `json:"tools"`
	Sandbox sandbox.Status `json:"sandbox"` // how agents' commands are confined
}

// Service lists tools to the client. Agents do not use it.
type Service struct {
	// More lists tools that other packages add (channels, memory).
	More func() []Info
	// Sandbox is how commands run, for the panel.
	Sandbox sandbox.Config
}

func NewService() *Service { return &Service{} }

func (s *Service) Catalog() Catalog {
	c := Catalog{Sandbox: s.Sandbox.Status()}
	for _, t := range Specs() {
		c.Tools = append(c.Tools, Info{Name: t.Name, Description: t.Description, Effect: effects[t.Name], Source: "built-in", Audience: Internal})
	}
	if s.More != nil {
		c.Tools = append(c.Tools, s.More()...)
	}
	return c
}
