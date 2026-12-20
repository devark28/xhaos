package recall

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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

// window is the filter schema both tools share.
func window(what string) map[string]any {
	return map[string]any{
		"since":    map[string]any{"type": "string", "description": "Only " + what + " from this recent: a span back from now (30m, 2h, 1d, 1w) or a time (2026-12-20 15:04, in UTC as the results show it)."},
		"seq_from": map[string]any{"type": "integer", "description": "Only " + what + " at or after this seq."},
		"seq_to":   map[string]any{"type": "integer", "description": "Only " + what + " at or before this seq."},
		"kind": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": Kinds},
			"description": "Only these kinds: owner (the owner's messages), agent (the agent's own words), bash (commands run: bash, node_run), write (write_file, edit_file), call (other tool calls), result (tool output), answer (the owner's ask_user answers), channel (other agents' messages), summary (compaction summaries)."},
	}
}

func (t *Tools) Specs(string) []llm.Tool {
	search := window("turns")
	search["query"] = map[string]any{"type": "string", "description": "What you are looking for, in words: a question, a decision, a file or function, what some code did. Optional with last."}
	search["scope"] = map[string]any{"type": "string", "enum": []string{"self", "project"}, "description": "self (default): your own conversation; project: every agent in your project."}
	search["limit"] = map[string]any{"type": "integer", "description": "How many hits (default 8, at most 20)."}
	search["last"] = map[string]any{"type": "integer", "description": "Instead of the best matches, the newest N turns that pass the filters and contain every word of query (all turns when there is no query), newest first; at most 50. E.g. last 5 with kind bash: the last five commands you ran."}
	read := window("turns")
	read["agent"] = map[string]any{"type": "integer", "description": "The agent whose history to read (default: yours). Any agent in your project."}
	read["seq"] = map[string]any{"type": "integer", "description": "A seq from history_search: read the turns around it. Without seq, read the newest turns in the window instead."}
	read["before"] = map[string]any{"type": "integer", "description": "With seq: turns before it (default 2, at most 10)."}
	read["after"] = map[string]any{"type": "integer", "description": "With seq: turns after it (default 2, at most 10)."}
	read["last"] = map[string]any{"type": "integer", "description": "Without seq: how many of the newest turns in the window (default 10, at most 50), shown oldest first."}
	return []llm.Tool{
		{Name: "history_search", Description: "Search past conversation turns by meaning and keyword: your own history, including what compaction took out of your context, or with scope \"project\" every agent's in your project (forks and siblings too). Use it to find an earlier decision, a file or command you used, or what was found before. Matches are ranked by how well they fit, newer first among close ones; narrow to recent turns with since or seq_from, to kinds with kind, or ask for the newest matches with last. Each hit gives an agent and a seq: read around it with history_read.",
			Schema: llm.ToolSchema{Properties: search}},
		{Name: "history_read", Description: "Read conversation turns in full (tool outputs clipped): the turns around a seq from history_search, or without seq the newest turns of a window (since, seq_from, seq_to, kind, last), e.g. the last 10 turns before a compaction or every file you wrote in the last 2h. Works for your own history and any agent's in your project.",
			Schema: llm.ToolSchema{Properties: read}},
	}
}

// kindList is kind as an array, or one string.
type kindList []string

func (k *kindList) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*k = kindList{one}
		return nil
	}
	var many []string
	err := json.Unmarshal(b, &many)
	*k = many
	return err
}

type input struct {
	Query   string   `json:"query"`
	Scope   string   `json:"scope"`
	Limit   int      `json:"limit"`
	Agent   int64    `json:"agent"`
	Seq     int64    `json:"seq"`
	Before  *int     `json:"before"`
	After   *int     `json:"after"`
	Since   string   `json:"since"`
	SeqFrom int64    `json:"seq_from"`
	SeqTo   int64    `json:"seq_to"`
	Kind    kindList `json:"kind"`
	Last    int      `json:"last"`
}

// windowed reports whether in narrows the turns (other than by seq).
func (in input) windowed() bool {
	return in.Since != "" || in.SeqFrom != 0 || in.SeqTo != 0 || len(in.Kind) > 0 || in.Last != 0
}

func parse(raw json.RawMessage) (input, error) {
	var in input
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	err := dec.Decode(&in)
	return in, err
}

const maxLast = 50

// check validates the filters both tools share.
func (in input) check(now time.Time) error {
	if _, err := parseSince(in.Since, now); err != nil {
		return err
	}
	if in.SeqFrom < 0 || in.SeqTo < 0 || in.SeqTo != 0 && in.SeqFrom > in.SeqTo {
		return fmt.Errorf("seq_from %d and seq_to %d are not a range", in.SeqFrom, in.SeqTo)
	}
	if in.Last < 0 || in.Last > maxLast {
		return fmt.Errorf("last is 1 to %d, not %d", maxLast, in.Last)
	}
	for _, k := range in.Kind {
		if !slices.Contains(Kinds, k) {
			return fmt.Errorf("kind %q is not one of %s", k, strings.Join(Kinds, ", "))
		}
	}
	return nil
}

// sinceUnit is a span back from now: 30m, 2h, 1.5d, 1w.
var sinceUnit = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*(s|m|min|h|d|w)$`)

// parseSince reads since: a span back from now, or a time (UTC unless it
// says otherwise). Zero for "".
func parseSince(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if m := sinceUnit.FindStringSubmatch(strings.ToLower(s)); m != nil {
		n, _ := strconv.ParseFloat(m[1], 64)
		unit := map[string]time.Duration{"s": time.Second, "m": time.Minute, "min": time.Minute, "h": time.Hour, "d": 24 * time.Hour, "w": 7 * 24 * time.Hour}[m[2]]
		return now.Add(-time.Duration(n * float64(unit))), nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, strings.TrimSuffix(s, " UTC"), time.UTC); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("since %q is neither a span (30m, 2h, 1d, 1w) nor a time (2026-12-20 15:04)", s)
}

// filter turns in's window into a Filter for workspace ws.
func (t *Tools) filter(ws string, in input) (Filter, error) {
	f := Filter{From: in.SeqFrom, To: in.SeqTo}
	if len(in.Kind) > 0 {
		f.Kinds = map[string]bool{}
		for _, k := range in.Kind {
			f.Kinds[k] = true
		}
	}
	since, err := parseSince(in.Since, time.Now())
	if err != nil || since.IsZero() {
		return f, err
	}
	from, err := t.index.store.SeqSince(ws, since)
	if err != nil {
		return f, err
	}
	f.From = max(f.From, from)
	return f, nil
}

// describe says in words what in's window is, for the answer's first line.
func (in input) describe() string {
	var parts []string
	if in.Since != "" {
		parts = append(parts, "since "+in.Since)
	}
	if in.SeqFrom != 0 {
		parts = append(parts, fmt.Sprintf("from seq %d", in.SeqFrom))
	}
	if in.SeqTo != 0 {
		parts = append(parts, fmt.Sprintf("to seq %d", in.SeqTo))
	}
	if len(in.Kind) > 0 {
		parts = append(parts, "kind "+strings.Join(in.Kind, ", "))
	}
	if len(parts) == 0 {
		return "all time"
	}
	return strings.Join(parts, ", ")
}

func (t *Tools) Prepare(ws string, a agent.Agent, c llm.ToolCall) (tool.Call, error) {
	call := tool.Call{ID: c.ID, Name: c.Name, Effect: tool.Read, Args: c.Input}
	in, err := parse(c.Input)
	if err != nil {
		return call, fmt.Errorf("invalid input for %s: %v", c.Name, err)
	}
	if err := in.check(time.Now()); err != nil {
		return call, err
	}
	switch c.Name {
	case "history_search":
		if strings.TrimSpace(in.Query) == "" && in.Last == 0 && !in.windowed() {
			return call, errors.New("history_search needs a query, or filters (last, since, kind...) to list the newest turns")
		}
		if in.Scope != "" && in.Scope != "self" && in.Scope != "project" {
			return call, fmt.Errorf("scope is self or project, not %q", in.Scope)
		}
		call.Summary = firstLine(in.Query)
		if in.Last > 0 {
			call.Summary = strings.TrimSpace(fmt.Sprintf("last %d %s", in.Last, call.Summary))
		}
		if in.windowed() && in.describe() != "all time" {
			call.Summary += " · " + in.describe()
		}
		if in.Scope == "project" {
			call.Summary += " (project)"
		}
	case "history_read":
		if in.Seq != 0 && in.windowed() {
			return call, errors.New("history_read reads either around a seq (with before and after) or a window (since, seq_from, seq_to, kind, last), not both")
		}
		who := "own"
		if in.Agent != 0 && in.Agent != a.ID {
			who = fmt.Sprintf("#%d", in.Agent)
		}
		if in.Seq != 0 {
			call.Summary = fmt.Sprintf("%s at %d", who, in.Seq)
		} else {
			call.Summary = fmt.Sprintf("%s, newest · %s", who, in.describe())
		}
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
	// What is in the log but not yet indexed is indexed first, so the tools
	// see the turns just before them.
	_, _ = t.index.indexText(ws, roundBatches)
	switch call.Name {
	case "history_search":
		return t.search(ctx, ws, a, in)
	case "history_read":
		if in.Seq != 0 {
			return t.around(ws, a, in)
		}
		return t.recent(ws, a, in)
	}
	return "", fmt.Errorf("unknown tool %s", call.Name)
}

func (t *Tools) search(ctx context.Context, ws string, a agent.Agent, in input) (string, error) {
	sc, err := t.scope(ws, a, in.Scope)
	if err != nil {
		return "", err
	}
	f, err := t.filter(ws, in)
	if err != nil {
		return "", err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 8
	}
	limit = min(limit, 20)
	q := Query{Text: in.Query, Scope: sc, Filter: f, Limit: limit}
	if in.Last > 0 || strings.TrimSpace(in.Query) == "" {
		q.Latest = true
		if in.Last > 0 {
			q.Limit = in.Last
		}
	}
	var emb Embedder
	if !q.Latest {
		emb = t.index.Embedder()
	}
	hits, semantic, err := t.index.store.Search(ctx, ws, emb, q)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	who := "your history"
	if in.Scope == "project" {
		who = "your project's agents"
	}
	if q.Latest {
		how := "the newest turns"
		if strings.TrimSpace(in.Query) != "" {
			how = "the newest turns with every word of the query"
		}
		fmt.Fprintf(&b, "(%s · %s · %s, newest first)\n", who, in.describe(), how)
	} else {
		fmt.Fprintf(&b, "(%s · %s · best matches, newer first among close ones)\n", who, in.describe())
		if !semantic {
			b.WriteString("(keyword search only: the embedding model is not available)\n")
		}
		if st := t.index.Status(ws); semantic && st.Embedded < st.Chunks {
			fmt.Fprintf(&b, "(%d of %d chunks have meaning vectors so far; the rest match by keyword)\n", st.Embedded, st.Chunks)
		}
	}
	if len(hits) == 0 {
		b.WriteString("No matches.")
		if in.windowed() {
			b.WriteString(" Widen the window (since, seq_from, kind) to look further back.")
		}
		return b.String(), nil
	}
	for _, h := range hits {
		via := ""
		if !q.Latest {
			via = " · " + h.Via
		}
		fmt.Fprintf(&b, "\n#%d seq %d · %s · %s%s\n%s\n", h.Agent, h.Seq, label(h.Kind, h.Tool), stamp(h.At), via, snippet(h.Text, 400))
	}
	return tool.Clip(strings.TrimSpace(b.String())), nil
}

// label names a kind for a person: "bash", "result of read_file".
func label(kind, toolName string) string {
	switch {
	case kind == KindCall && toolName != "":
		return "call " + toolName
	case kind == KindResult && toolName != "":
		return "result of " + toolName
	}
	return kind
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// readable is the agents a may read (its project's, with its lineage) and
// the agent to read: in.Agent, or a itself.
func (t *Tools) readable(ws string, a agent.Agent, in input) (Scope, int64, error) {
	sc, err := t.scope(ws, a, "project")
	if err != nil {
		return nil, 0, err
	}
	id := in.Agent
	if id == 0 {
		id = a.ID
	}
	if _, ok := sc[id]; !ok {
		return nil, 0, fmt.Errorf("agent #%d is not in your project; history_read reads only your project's agents", id)
	}
	return sc, id, nil
}

func (t *Tools) around(ws string, a agent.Agent, in input) (string, error) {
	sc, id, err := t.readable(ws, a, in)
	if err != nil {
		return "", err
	}
	upTo := sc[id]
	before, after := 2, 2
	if in.Before != nil {
		before = max(0, min(*in.Before, 10))
	}
	if in.After != nil {
		after = max(0, min(*in.After, 10))
	}
	kinds := []string{agent.EventMessage}
	older, err := eventlog.Before(t.main, ws, id, kinds, in.Seq, before)
	if err != nil {
		return "", err
	}
	rest, err := eventlog.From(t.main, ws, id, kinds, in.Seq, after+1)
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
		return fmt.Sprintf("Agent #%d has no messages around seq %d.", id, in.Seq), nil
	}
	var b strings.Builder
	for _, e := range events {
		t.write(&b, ws, e, e.Seq == in.Seq, nil)
	}
	return tool.Clip(strings.TrimSpace(b.String())), nil
}

// recent reads the newest turns in in's window: of in.Agent, or of a's own
// line (with its fork sources up to the fork point).
func (t *Tools) recent(ws string, a agent.Agent, in input) (string, error) {
	sc, id, err := t.readable(ws, a, in)
	if err != nil {
		return "", err
	}
	if in.Agent == 0 || in.Agent == a.ID {
		if sc, err = t.scope(ws, a, "self"); err != nil {
			return "", err
		}
	} else {
		sc = Scope{id: sc[id]}
	}
	f, err := t.filter(ws, in)
	if err != nil {
		return "", err
	}
	n := in.Last
	if n == 0 {
		n = 10
	}
	hits, err := t.index.store.latest(ws, "", sc, f, n)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "(%s · the newest %d turns, oldest first)\n", in.describe(), n)
	if len(hits) == 0 {
		b.WriteString("No turns in that window.")
		return b.String(), nil
	}
	for i := len(hits) - 1; i >= 0; i-- {
		h := hits[i]
		events, err := eventlog.From(t.main, ws, h.Agent, []string{agent.EventMessage}, h.Seq, 1)
		if err != nil {
			return "", err
		}
		if len(events) == 1 && events[0].Seq == h.Seq {
			t.write(&b, ws, events[0], false, f.Kinds)
		}
	}
	return tool.Clip(strings.TrimSpace(b.String())), nil
}

// write adds one message to b, only its parts of kinds when given.
func (t *Tools) write(b *strings.Builder, ws string, e eventlog.Event, here bool, kinds map[string]bool) {
	var m agent.MessageData
	if json.Unmarshal(e.Data, &m) != nil {
		return
	}
	mark := ""
	if here {
		mark = " ◀"
	}
	text := render(m, kinds, func(id string) string { return toolOf(t.index.store.db, ws, e.AgentID, id) })
	if text == "" {
		return
	}
	fmt.Fprintf(b, "--- #%d seq %d · %s · %s%s\n%s\n", e.AgentID, e.Seq, m.From, stamp(e.At), mark, text)
}

// render is one message as text: its body, the calls it made, the
// results; with kinds, only the parts of those kinds.
func render(m agent.MessageData, kinds map[string]bool, toolOf func(callID string) string) string {
	keep := func(kind string) bool { return len(kinds) == 0 || kinds[kind] }
	var parts []string
	if body := strings.TrimSpace(m.Body); body != "" {
		role := map[string]string{agent.FromOwner: RoleOwner, agent.FromSchedule: RoleOwner, agent.FromChannel: RoleChannel, agent.FromCompaction: RoleSummary, agent.FromAgent: RoleAgent}[m.From]
		if keep(kindOf(role, "")) {
			parts = append(parts, body)
		}
	}
	for _, c := range m.Calls {
		if keep(kindOf(RoleCall, c.Name)) {
			parts = append(parts, "→ "+c.Name+" "+clip(callInput(c.Input), 1500))
		}
	}
	for _, r := range m.Results {
		name := toolOf(r.CallID)
		if keep(kindOf(RoleResult, name)) {
			if name != "" {
				name += " "
			}
			parts = append(parts, "← "+name+clip(strings.TrimSpace(r.Content), 1500))
		}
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
