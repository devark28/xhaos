package recall

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/tool"
)

// Tools are history_search and history_read, for the runner. Both only
// read, inside the agent's own project, so they need no approval: scope
// "self" is the agent's conversation (with its sources up to the fork
// point), "project" every agent in its project. Other projects never.
type Tools struct {
	main   *sql.DB
	agents *agent.Store
	index  *Indexer
}

func NewTools(main *sql.DB, agents *agent.Store, index *Indexer) *Tools {
	return &Tools{main: main, agents: agents, index: index}
}

var names = map[string]bool{"history_search": true, "history_read": true}

func (t *Tools) Owns(name string) bool { return names[name] }

// Catalog lists the tools for the Tools section.
func (t *Tools) Catalog() []tool.Info {
	var out []tool.Info
	for _, spec := range t.Specs("") {
		out = append(out, tool.Info{Name: spec.Name, Description: spec.Description, Effect: tool.Read, Source: "history"})
	}
	return out
}

func (t *Tools) Specs(string) []llm.Tool {
	return []llm.Tool{
		{Name: "history_search", Description: "Search past conversation turns by meaning and keyword: your own history, including what compaction took out of your context, or with scope \"project\" every agent's in your project (forks and siblings too). Use it to find an earlier decision, a file or command you used, or what was found before. Each hit gives an agent and a seq: read around it with history_read.",
			Schema: llm.ToolSchema{Properties: map[string]any{
				"query": map[string]any{"type": "string", "description": "What you are looking for, in words: a question, a decision, a file or function, what some code did."},
				"scope": map[string]any{"type": "string", "enum": []string{"self", "project"}, "description": "self (default): your own conversation; project: every agent in your project."},
				"limit": map[string]any{"type": "integer", "description": "How many hits (default 8, at most 20)."},
			}, Required: []string{"query"}}},
		{Name: "history_read", Description: "Read the conversation turns around a seq from history_search: the turn itself and some before and after it, in full (tool outputs clipped). Works for your own history and any agent's in your project.",
			Schema: llm.ToolSchema{Properties: map[string]any{
				"agent":  map[string]any{"type": "integer", "description": "The agent the hit came from."},
				"seq":    map[string]any{"type": "integer", "description": "The hit's seq."},
				"before": map[string]any{"type": "integer", "description": "Turns before it (default 2, at most 10)."},
				"after":  map[string]any{"type": "integer", "description": "Turns after it (default 2, at most 10)."},
			}, Required: []string{"agent", "seq"}}},
	}
}

type input struct {
	Query  string `json:"query"`
	Scope  string `json:"scope"`
	Limit  int    `json:"limit"`
	Agent  int64  `json:"agent"`
	Seq    int64  `json:"seq"`
	Before *int   `json:"before"`
	After  *int   `json:"after"`
}

func parse(raw json.RawMessage) (input, error) {
	var in input
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	err := dec.Decode(&in)
	return in, err
}

func (t *Tools) Prepare(ws string, a agent.Agent, c llm.ToolCall) (tool.Call, error) {
	call := tool.Call{ID: c.ID, Name: c.Name, Effect: tool.Read, Args: c.Input}
	in, err := parse(c.Input)
	if err != nil {
		return call, fmt.Errorf("invalid input for %s: %v", c.Name, err)
	}
	switch c.Name {
	case "history_search":
		if strings.TrimSpace(in.Query) == "" {
			return call, errors.New("history_search needs a query")
		}
		if in.Scope != "" && in.Scope != "self" && in.Scope != "project" {
			return call, fmt.Errorf("scope is self or project, not %q", in.Scope)
		}
		call.Summary = firstLine(in.Query)
		if in.Scope == "project" {
			call.Summary += " (project)"
		}
	case "history_read":
		call.Summary = fmt.Sprintf("#%d at %d", in.Agent, in.Seq)
	}
	return call, nil
}

// scope is the agents a's search may see.
func (t *Tools) scope(ws string, a agent.Agent, which string) (Scope, error) {
	sc := Scope{}
	lin, err := t.agents.Lineage(ws, a.ID)
	if err != nil {
		return nil, err
	}
	for _, s := range lin {
		sc[s[0]] = s[1]
	}
	if which == "project" {
		ids, err := t.agents.InProject(ws, a.ProjectID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			sc[id] = 0
		}
	}
	return sc, nil
}

func (t *Tools) Execute(ctx context.Context, ws string, a agent.Agent, call tool.Call) (string, error) {
	in, err := parse(call.Args)
	if err != nil {
		return "", err
	}
	switch call.Name {
	case "history_search":
		return t.search(ctx, ws, a, in)
	case "history_read":
		return t.read(ws, a, in)
	}
	return "", fmt.Errorf("unknown tool %s", call.Name)
}

func (t *Tools) search(ctx context.Context, ws string, a agent.Agent, in input) (string, error) {
	sc, err := t.scope(ws, a, in.Scope)
	if err != nil {
		return "", err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 8
	}
	limit = min(limit, 20)
	// What is in the log but not yet indexed is indexed first, so a search
	// sees the turns just before it.
	_, _ = t.index.indexText(ws, roundBatches)
	hits, semantic, err := t.index.store.Search(ctx, ws, in.Query, t.index.Embedder(), sc, limit)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if !semantic {
		b.WriteString("(keyword search only: the embedding model is not available)\n")
	}
	if st := t.index.Status(ws); semantic && st.Embedded < st.Chunks {
		fmt.Fprintf(&b, "(%d of %d chunks have meaning vectors so far; the rest match by keyword)\n", st.Embedded, st.Chunks)
	}
	if len(hits) == 0 {
		b.WriteString("No matches.")
		return b.String(), nil
	}
	for _, h := range hits {
		fmt.Fprintf(&b, "\n#%d seq %d · %s · %s · %s\n%s\n", h.Agent, h.Seq, h.Role, h.At.Format("2006-01-02 15:04"), h.Via, snippet(h.Text, 400))
	}
	return tool.Clip(strings.TrimSpace(b.String())), nil
}

func (t *Tools) read(ws string, a agent.Agent, in input) (string, error) {
	sc, err := t.scope(ws, a, "project")
	if err != nil {
		return "", err
	}
	upTo, ok := sc[in.Agent]
	if !ok {
		return "", fmt.Errorf("agent #%d is not in your project; history_read reads only your project's agents", in.Agent)
	}
	before, after := 2, 2
	if in.Before != nil {
		before = max(0, min(*in.Before, 10))
	}
	if in.After != nil {
		after = max(0, min(*in.After, 10))
	}
	kinds := []string{agent.EventMessage}
	older, err := eventlog.Before(t.main, ws, in.Agent, kinds, in.Seq, before)
	if err != nil {
		return "", err
	}
	rest, err := eventlog.From(t.main, ws, in.Agent, kinds, in.Seq, after+1)
	if err != nil {
		return "", err
	}
	var events []eventlog.Event
	for _, e := range append(older, rest...) {
		if upTo == 0 || e.Seq <= upTo { // a fork reads its source only up to the fork point
			events = append(events, e)
		}
	}
	if len(events) == 0 {
		return fmt.Sprintf("Agent #%d has no messages around seq %d.", in.Agent, in.Seq), nil
	}
	var b strings.Builder
	for _, e := range events {
		var m agent.MessageData
		if json.Unmarshal(e.Data, &m) != nil {
			continue
		}
		mark := ""
		if e.Seq == in.Seq {
			mark = " ◀"
		}
		fmt.Fprintf(&b, "--- #%d seq %d · %s · %s%s\n%s\n", e.AgentID, e.Seq, m.From, e.At.Format("2006-01-02 15:04"), mark, render(m))
	}
	return tool.Clip(strings.TrimSpace(b.String())), nil
}

// render is one message as text: its body, the calls it made, the results.
func render(m agent.MessageData) string {
	var parts []string
	if body := strings.TrimSpace(m.Body); body != "" {
		parts = append(parts, body)
	}
	for _, c := range m.Calls {
		parts = append(parts, "→ "+c.Name+" "+clip(callInput(c.Input), 1500))
	}
	for _, r := range m.Results {
		parts = append(parts, "← "+clip(strings.TrimSpace(r.Content), 1500))
	}
	text, _ := Scrub(strings.Join(parts, "\n"))
	return text
}

func snippet(text string, n int) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > n {
		return clip(text, n) + "…"
	}
	return text
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return clip(s, 120)
}
