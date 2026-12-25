package workflow

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// A Part is one entry of events: or of actions:. The canvas draws each as a
// card; here they are parts of the file.
type Part struct {
	ID   string         `json:"id"`
	Kind string         `json:"kind"` // event or action
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
	// Line and EndLine (1-based) are where the part starts and ends in the text.
	Line    int `json:"line"`
	EndLine int `json:"endLine"`
}

// Ref is how the file points at a part: events.<id> or actions.<id>.
func (p Part) Ref() string { return refOf(p.Kind, p.ID) }

func refOf(kind, id string) string { return kind + "s." + id }

// A Problem is one thing the checker found. Its messages are written for a
// model to read and fix the text with. Part is the reference of the event
// entry or action it is about (events.<id>, actions.<id>).
type Problem struct {
	Level   string `json:"level"` // error or warning
	Message string `json:"message"`
	Part    string `json:"part,omitempty"`
	Line    int    `json:"line,omitempty"`
}

// A Workflow is a parsed text.
type Workflow struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Enabled     bool           `json:"enabled"`
	Vars        map[string]any `json:"vars"`
	Limits      map[string]any `json:"limits"`
	// OnFail is the id of the action that runs when a run fails or is stopped.
	OnFail string `json:"onFail,omitempty"`
	Parts  []Part `json:"parts"`
}

// Parsed is what Parse returns: the workflow (nil when the text is not YAML
// of the right shape), every problem, and whether none is an error.
type Parsed struct {
	Workflow *Workflow `json:"workflow"`
	Problems []Problem `json:"problems"`
	OK       bool      `json:"ok"`
}

// Part returns the event entry or action a reference names.
func (w *Workflow) Part(ref string) *Part {
	for i := range w.Parts {
		if w.Parts[i].Ref() == ref {
			return &w.Parts[i]
		}
	}
	return nil
}

// Action returns the action with this id.
func (w *Workflow) Action(id string) *Part { return w.Part(refOf("action", id)) }

// Event returns the event entry with this id.
func (w *Workflow) Event(id string) *Part { return w.Part(refOf("event", id)) }

var rootKeys = []string{"workflow", "name", "description", "enabled", "vars", "limits", "events", "actions", "on_fail"}

var sections = []struct{ name, kind string }{{"events", "event"}, {"actions", "action"}}

// startingVerbs open an action’s id (verb + object). An event entry says what
// happened, so one that starts like this reads as a command.
var startingVerbs = []string{"start", "send", "message", "terminate", "switch", "restore", "clean", "open", "ask", "notify", "wait", "emit", "move"}

// verbObject is the id the checker suggests for a one-word action of a type.
var verbObject = map[string]string{
	"agent.start": "start_agent", "agent.message": "message_agent", "agent.terminate": "terminate_agent",
	"model.switch": "switch_model", "model.restore": "restore_model", "run_command": "run_script",
	"clean_caches": "clean_caches", "github.pull_request": "open_pull_request", "owner.ask": "ask_owner",
	"notify": "notify_owner", "wait": "wait_for_event", "event.emit": "emit_event",
}

// ToList reads a field that is one id or a list of ids.
func ToList(v any) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		if x == "" {
			return nil
		}
		return []string{x}
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = fmt.Sprint(e)
		}
		return out
	}
	return []string{fmt.Sprint(v)}
}

func isTemplate(v any) bool { s, ok := v.(string); return ok && strings.Contains(s, "${") }

func plain(v any) (map[string]any, bool) { m, ok := v.(map[string]any); return m, ok }

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func isInteger(v any) bool {
	n, ok := number(v)
	return ok && n == math.Trunc(n) && !math.IsInf(n, 0)
}

var (
	reFunc     = regexp.MustCompile(`\b([A-Za-z_]\w*)\s*\(`)
	reRoot     = regexp.MustCompile(`(event|incoming|actions|vars|run|steps|start)\.([A-Za-z_]\w*)`)
	reTemplate = regexp.MustCompile(`\$\{([^}]*)\}`)
	reQuoted   = regexp.MustCompile(`'[^']*'|"[^"]*"`)
	reField    = regexp.MustCompile(`^\.([A-Za-z_]\w*)`)
	reAgentEv  = regexp.MustCompile(`^agent\.`)
	reAnyRef   = regexp.MustCompile(`^(actions|events)\.(.*)$`)
)

// A ref is something `then`, `after` or `on_fail` points at.
type ref struct{ kind, id string }

// scope says what an expression may read where it stands.
type scope struct {
	event    []string // the fields of `event.`; none: not checked
	incoming bool     // inside a wait's `where`
	inFields []string // the fields of `incoming.`
	actions  bool
	run      bool
}

type checker struct {
	problems []Problem
	line     map[string]int
	parts    []Part
	byID     map[string]*Part
	vars     map[string]any
	onFail   string
	after    map[string][]ref
	then     map[string][]ref
	before   map[string]map[string]bool
	evFields []string
	// refBad is set when a reference (`after`, `then`, `on_fail`) is already an
	// error: the graph is then missing an edge, and what follows from that is
	// not reported on top of it.
	refBad bool
}

func (c *checker) err(msg, part string, line int) {
	if line == 0 && part != "" {
		line = c.line[part]
	}
	c.problems = append(c.problems, Problem{"error", msg, part, line})
}
func (c *checker) warn(msg, part string) {
	c.problems = append(c.problems, Problem{"warning", msg, part, c.line[part]})
}

// Parse reads a workflow text and checks it. It is the checker the engine runs
// before it stores a workflow; frontend/src/workflows/model.ts is its twin for
// instant feedback, and testdata/cases.json (written by the twin) keeps them
// saying the same.
func Parse(text string) Parsed {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		msg, line := yamlError(err)
		return Parsed{Problems: []Problem{{"error", msg, "", line}}}
	}
	var top *yaml.Node
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
		top = doc.Content[0]
	}
	var root map[string]any
	if top != nil && top.Kind == yaml.MappingNode {
		if err := top.Decode(&root); err != nil {
			msg, line := yamlError(err)
			return Parsed{Problems: []Problem{{"error", msg, "", line}}}
		}
	}
	var problems []Problem
	if alias := firstAlias(top); alias > 0 {
		problems = append(problems, Problem{"error", "Anchors and aliases (&x, *x) are not allowed. Write the value out.", "", alias})
	}
	if top == nil || top.Kind != yaml.MappingNode {
		return Parsed{Problems: append(problems, Problem{"error", "A workflow is a mapping: it starts with `workflow: <id>`.", "", 1})}
	}
	c := &checker{problems: problems, line: map[string]int{}, byID: map[string]*Part{}, after: map[string][]ref{}, then: map[string][]ref{}}
	keyNode := map[string]*yaml.Node{}
	valNode := map[string]*yaml.Node{}
	for i := 0; i+1 < len(top.Content); i += 2 {
		keyNode[top.Content[i].Value] = top.Content[i]
		valNode[top.Content[i].Value] = top.Content[i+1]
	}
	keyLine := func(k string) int {
		if n := keyNode[k]; n != nil {
			return n.Line
		}
		return 0
	}
	for _, k := range sortedKeys(root) {
		if slices.Contains(rootKeys, k) {
			continue
		}
		if k == "when" {
			c.err(fmt.Sprintf("“when” is gone: list the events that start the workflow under `events:`, each with its own `where` and `concurrency`. Allowed: %s.", strings.Join(rootKeys, ", ")), "", keyLine(k))
			continue
		}
		c.err(fmt.Sprintf("Unknown top-level key “%s”. Allowed: %s.", k, strings.Join(rootKeys, ", ")), "", keyLine(k))
	}
	if s, ok := root["workflow"].(string); !ok || !SlugPattern.MatchString(s) {
		c.err("`workflow:` is the workflow’s id: lower-case words joined by “-”, e.g. review-loop.", "", max(keyLine("workflow"), 1))
	}
	if s, ok := root["name"].(string); !ok || strings.TrimSpace(s) == "" {
		c.err("`name:` is required: a short title.", "", max(keyLine("name"), 1))
	}

	// ---- the parts
	for _, sec := range sections {
		node := valNode[sec.name]
		if node == nil || (node.Kind == yaml.ScalarNode && node.Tag == "!!null") {
			continue
		}
		if node.Kind != yaml.MappingNode {
			c.err(fmt.Sprintf("`%s:` is a mapping of id → %s.", sec.name, sec.kind), "", keyLine(sec.name))
			continue
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			id := k.Value
			c.line[id] = k.Line
			if !IDPattern.MatchString(id) {
				c.err(fmt.Sprintf("“%s” is not an id: use lower-case words joined by “_”, starting with a letter.", id), id, k.Line)
			}
			if c.byID[id] != nil {
				c.err(fmt.Sprintf("The id “%s” is used twice. Ids are unique across events and actions.", id), id, k.Line)
				continue
			}
			var data map[string]any
			if v.Kind != yaml.MappingNode || v.Decode(&data) != nil {
				c.err(fmt.Sprintf("“%s” must be a mapping.", id), id, k.Line)
				continue
			}
			if data == nil {
				data = map[string]any{}
			}
			typ := ""
			if t, ok := data["type"]; ok && t != nil {
				typ = fmt.Sprint(t)
			}
			c.parts = append(c.parts, Part{ID: id, Kind: sec.kind, Type: typ, Data: data, Line: k.Line, EndLine: lastLine(v)})
			c.byID[id] = &c.parts[len(c.parts)-1]
		}
	}
	// pointers into the slice may have moved while it grew
	for i := range c.parts {
		c.byID[c.parts[i].ID] = &c.parts[i]
	}
	hasKind := func(kind string) bool {
		return slices.ContainsFunc(c.parts, func(x Part) bool { return x.Kind == kind })
	}
	if !hasKind("event") {
		c.err("A workflow needs at least one event under `events:`: it is what starts a run.", "", 0)
	}
	if !hasKind("action") {
		c.err("A workflow needs at least one action: it is what a run does.", "", 0)
	}

	c.vars, _ = plain(root["vars"])
	if c.vars == nil {
		c.vars = map[string]any{}
	}
	limits, _ := plain(root["limits"])
	if limits == nil {
		limits = map[string]any{}
	}
	for _, k := range sortedKeys(limits) {
		v := limits[k]
		info := limitInfo(k)
		switch {
		case info == nil:
			c.err(fmt.Sprintf("Unknown limit “%s”. Limits: %s.", k, strings.Join(limitNames(), ", ")), "", keyLine("limits"))
		case info.Duration:
			if s, ok := v.(string); !ok || !durationPattern.MatchString(s) {
				c.err(fmt.Sprintf("Limit “%s” must be a duration such as 12h.", k), "", keyLine("limits"))
			}
		default:
			if n, _ := number(v); !isInteger(v) || n < 1 {
				c.err(fmt.Sprintf("Limit “%s” must be a whole number of 1 or more.", k), "", keyLine("limits"))
			}
		}
	}
	for _, k := range sortedKeys(c.vars) {
		if !IDPattern.MatchString(k) {
			c.err(fmt.Sprintf("Variable “%s”: use lower-case words joined by “_”.", k), "", keyLine("vars"))
		}
	}
	if v, set := root["on_fail"]; set && v != nil {
		if rs := c.refs("", "", "on_fail", v, false, keyLine("on_fail")); len(rs) == 1 {
			c.onFail = rs[0].id
		}
	}

	// the fields `event.` may have in an action: those of every entry
	seen := map[string]bool{}
	for _, x := range c.parts {
		if x.Kind != "event" {
			continue
		}
		if info := EventType(x.Type); info != nil {
			for _, f := range info.Fields {
				if !seen[f.Name] {
					seen[f.Name] = true
					c.evFields = append(c.evFields, f.Name)
				}
			}
		}
	}

	// ---- each part on its own
	for i := range c.parts {
		if part := &c.parts[i]; part.Kind == "event" {
			c.checkEvent(part)
		} else {
			c.checkAction(part)
		}
	}
	c.graph()

	wf := &Workflow{Vars: c.vars, Limits: limits, OnFail: c.onFail, Parts: c.parts, Enabled: root["enabled"] != false}
	wf.ID, _ = root["workflow"].(string)
	wf.Name, _ = root["name"].(string)
	wf.Description, _ = root["description"].(string)
	ok := !slices.ContainsFunc(c.problems, func(p Problem) bool { return p.Level == "error" })
	if c.problems == nil {
		c.problems = []Problem{}
	}
	return Parsed{Workflow: wf, Problems: c.problems, OK: ok}
}

func limitInfo(name string) *LimitInfo {
	for i := range Limits {
		if Limits[i].Name == name {
			return &Limits[i]
		}
	}
	return nil
}

func limitNames() []string {
	out := make([]string, len(Limits))
	for i, l := range Limits {
		out[i] = l.Name
	}
	return out
}

func yamlError(err error) (string, int) {
	msg := strings.TrimPrefix(err.Error(), "yaml: ")
	line := 0
	if rest, ok := strings.CutPrefix(msg, "line "); ok {
		fmt.Sscanf(rest, "%d", &line)
		if _, after, ok := strings.Cut(msg, ": "); ok {
			msg = after
		}
	}
	return strings.SplitN(msg, "\n", 2)[0], line
}

func firstAlias(n *yaml.Node) int {
	if n == nil {
		return 0
	}
	if n.Kind == yaml.AliasNode {
		return n.Line
	}
	for _, c := range n.Content {
		if l := firstAlias(c); l > 0 {
			return l
		}
	}
	return 0
}

// lastLine is the last line a node's text reaches.
func lastLine(n *yaml.Node) int {
	last := n.Line
	if n.Kind == yaml.ScalarNode && (n.Style&yaml.LiteralStyle != 0 || n.Style&yaml.FoldedStyle != 0) {
		last += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
	}
	for _, c := range n.Content {
		last = max(last, lastLine(c))
	}
	return last
}

// distance is the edit distance of two ids.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// closest is the id of the list nearest to id (within two edits), or "".
func closest(id string, ids []string) string {
	best, bestD := "", 3
	for _, x := range ids {
		if d := distance(id, x); d < bestD {
			best, bestD = x, d
		}
	}
	return best
}

func (c *checker) ids(kind string) []string {
	var out []string
	for _, x := range c.parts {
		if x.Kind == kind {
			out = append(out, x.ID)
		}
	}
	return out
}

// refs reads a `then`, `after` or `on_fail` field: one reference or a list.
// who names the action it is on ("" for the root); events says whether
// events.<id> is allowed.
func (c *checker) refs(who, part, field string, v any, events bool, line int) []ref {
	prefix := ""
	if who != "" {
		prefix = who + ": "
	}
	pointsAt, form := "an action", "`actions.<id>`"
	if events {
		pointsAt, form = "an action or an event entry", "`actions.<id>` or `events.<id>`"
	}
	fail := func(msg string) { c.refBad = true; c.err(prefix+msg, part, line) }
	var items []any
	switch x := v.(type) {
	case []any:
		items = x
	default:
		items = []any{x}
	}
	if len(items) == 0 {
		fail(fmt.Sprintf("`%s` is empty. It points at %s: write %s.", field, pointsAt, form))
		return nil
	}
	var out []ref
	for _, it := range items {
		s, ok := it.(string)
		if !ok {
			fail(fmt.Sprintf("`%s` takes references such as `actions.notify_owner`, or a list of them.", field))
			continue
		}
		m := reAnyRef.FindStringSubmatch(s)
		if m == nil {
			if IDPattern.MatchString(s) {
				fix := "actions." + s
				if o := c.byID[s]; events && o != nil && o.Kind == "event" {
					fix = "events." + s
				}
				fail(fmt.Sprintf("`%s` points at %s: write `%s`, not `%s`.", field, pointsAt, fix, s))
			} else {
				fail(fmt.Sprintf("`%s` “%s” is not a reference. Write %s.", field, s, form))
			}
			continue
		}
		kind, id := strings.TrimSuffix(m[1], "s"), m[2]
		if !IDPattern.MatchString(id) {
			fail(fmt.Sprintf("`%s` “%s” is not a reference: ids are lower-case words joined by “_”.", field, s))
			continue
		}
		if kind == "event" && !events {
			fail(fmt.Sprintf("`%s` points at an action, and `%s` is an event entry. To run an action only for that entry, put `after: events.%s` on the action.", field, s, id))
			continue
		}
		if o := c.byID[id]; o == nil || o.Kind != kind {
			msg := fmt.Sprintf("there is no %s ‘%s’.", map[string]string{"action": "action", "event": "event entry"}[kind], id)
			switch {
			case o != nil && events:
				msg += fmt.Sprintf(" ‘%s’ is %s: write `%s.%s`.", id, map[string]string{"action": "an action", "event": "an event entry"}[o.Kind], o.Kind+"s", id)
			case closest(id, c.ids(kind)) != "":
				msg += fmt.Sprintf(" Did you mean `%ss.%s`?", kind, closest(id, c.ids(kind)))
			default:
				list := strings.Join(c.ids(kind), ", ")
				if list == "" {
					list = "none yet"
				}
				msg += fmt.Sprintf(" %s: %s.", map[string]string{"action": "Actions", "event": "Event entries"}[kind], list)
			}
			fail(msg)
			continue
		}
		out = append(out, ref{kind, id})
	}
	return out
}

func (c *checker) params(part *Part, defs []Param, values map[string]any, where string) {
	known := make([]string, len(defs))
	for i, d := range defs {
		known[i] = d.Name
	}
	for _, k := range sortedKeys(values) {
		if !slices.Contains(known, k) {
			tail := " It takes no fields."
			if len(known) > 0 {
				tail = " It takes: " + strings.Join(known, ", ") + "."
			}
			c.err(fmt.Sprintf("%s has no field “%s”.%s", where, k, tail), part.ID, 0)
		}
	}
	for _, d := range defs {
		v := values[d.Name]
		if s, isStr := v.(string); v == nil || (isStr && s == "") {
			if d.Required {
				c.err(fmt.Sprintf("%s needs “%s”: %s", where, d.Name, d.Help), part.ID, 0)
			}
			continue
		}
		if isTemplate(v) && d.Type != "enum" {
			continue // checked when the run starts
		}
		bad := func(what string) {
			c.err(fmt.Sprintf("%s: “%s” must be %s.", where, d.Name, what), part.ID, 0)
		}
		s, isStr := v.(string)
		_, isNum := number(v)
		switch d.Type {
		case "enum":
			if !slices.Contains(d.Options, fmt.Sprint(v)) {
				bad("one of " + strings.Join(d.Options, ", "))
			}
		case "number":
			if !isNum {
				bad("a number")
			}
		case "duration":
			if !isStr || !durationPattern.MatchString(s) {
				bad("a duration such as 90s, 30m, 24h or 2d")
			}
		case "model":
			if !isStr || !modelPattern.MatchString(s) {
				bad("provider/model, e.g. openai/gpt-6")
			}
		case "string", "text":
			if !isStr {
				bad("text")
			}
		case "map":
			if _, ok := plain(v); !ok {
				bad("a mapping")
			}
		}
	}
}

func (c *checker) checkConcurrency(part *Part, who string) {
	cc, set := part.Data["concurrency"]
	if !set || cc == nil {
		return
	}
	m, ok := plain(cc)
	_, keyIsString := m["key"].(string)
	oc, hasOC := m["on_conflict"]
	if !ok || !keyIsString || (hasOC && oc != nil && oc != "skip" && oc != "queue") {
		c.err(fmt.Sprintf("%s: concurrency must be { key: \"…\", on_conflict: skip | queue }.", who), part.ID, 0)
	}
}

func (c *checker) checkEvent(part *Part) {
	info := EventType(part.Type)
	if info == nil {
		what := "no type"
		if part.Type != "" {
			what = fmt.Sprintf("unknown type “%s”", part.Type)
		}
		c.err(fmt.Sprintf("Event “%s” has %s. Types: %s. A custom event is custom.<name>: lowercase letters, digits and _, starting with a letter.", part.ID, what, names(EventTypes)), part.ID, 0)
		return
	}
	rest := map[string]any{}
	for k, v := range part.Data {
		if k != "type" {
			rest[k] = v
		}
	}
	who := fmt.Sprintf("Event “%s” (%s)", part.ID, part.Type)
	c.params(part, join(EventCommon, info.Params...), rest, who)
	c.checkConcurrency(part, fmt.Sprintf("Event “%s”", part.ID))
	if first, _, _ := strings.Cut(part.ID, "_"); slices.Contains(startingVerbs, first) && strings.Contains(part.ID, "_") {
		c.warn(fmt.Sprintf("Event “%s” starts with “%s”, a verb actions use. Event entries say what happened, e.g. `agent_finished`.", part.ID, first), part.ID)
	}
	if reAgentEv.MatchString(info.Name) && part.Data["where"] == nil && part.Data["concurrency"] == nil {
		c.warn(fmt.Sprintf("Event “%s” starts a run for every %s event. Add a `where` or a `concurrency` key.", part.ID, part.Type), part.ID)
	}
}

func (c *checker) checkAction(part *Part) {
	d := part.Data
	info := ActionType(part.Type)
	if info == nil {
		what := "no type"
		if part.Type != "" {
			what = fmt.Sprintf("unknown type “%s”", part.Type)
		}
		c.err(fmt.Sprintf("Action “%s” has %s. Types: %s. There is no install or deploy action, on purpose.", part.ID, what, names(ActionTypes)), part.ID, 0)
		return
	}
	who := fmt.Sprintf("Action “%s”", part.ID)
	top := map[string]any{}
	for k, v := range d {
		if k != "type" && k != "with" {
			top[k] = v
		}
	}
	c.params(part, ActionCommon, top, who)
	w, withIsMap := plain(d["with"])
	if d["with"] != nil && !withIsMap {
		c.err(fmt.Sprintf("%s: `with:` is a mapping of the type’s fields.", who), part.ID, 0)
	}
	if w == nil {
		w = map[string]any{}
	}
	c.params(part, info.Params, w, fmt.Sprintf("%s (%s)", who, part.Type))
	if d["on_error"] == "retry" && d["retries"] == nil {
		c.warn(fmt.Sprintf("%s retries twice by default (retries: 2).", who), part.ID)
	}
	switch part.Type {
	case "wait":
		c.checkWait(part, who, w)
	case "run_command":
		if s, ok := w["run"].(string); ok && strings.Contains(s, "${") {
			c.err(fmt.Sprintf("%s (run_command): `run` is fixed text with no ${…}, because the owner approves its exact words. Pass values through `input`.", who), part.ID, 0)
		}
	case "event.emit":
		if s, ok := w["name"].(string); ok && !isTemplate(s) && !IsCustom(s) {
			c.err(fmt.Sprintf("%s (event.emit): “name” must be custom.<name>: lowercase letters, digits and _, starting with a letter, at most 40 characters after the dot.", who), part.ID, 0)
		}
	}

	if v, set := d["after"]; set && v != nil {
		c.after[part.ID] = c.refs(who, part.ID, "after", v, true, 0)
	}
	if v, set := d["then"]; set && v != nil {
		c.then[part.ID] = c.refs(who, part.ID, "then", v, false, 0)
	}
	for _, r := range c.after[part.ID] {
		if r.kind == "action" && r.id == part.ID {
			c.err(fmt.Sprintf("%s cannot come after itself. For a loop, go through another action.", who), part.ID, 0)
		}
	}
	for _, r := range c.then[part.ID] {
		if r.id == part.ID {
			c.err(fmt.Sprintf("%s cannot come after itself. For a loop, go through another action.", who), part.ID, 0)
		}
	}
	if !strings.Contains(part.ID, "_") {
		eg := verbObject[part.Type]
		if eg == "" {
			eg = "notify_owner"
		}
		c.warn(fmt.Sprintf("Action “%s” is one word. Actions are verb + object, e.g. `%s`.", part.ID, eg), part.ID)
	}
}

func (c *checker) checkWait(part *Part, who string, w map[string]any) {
	if part.Data["timeout"] != nil {
		c.err(fmt.Sprintf("%s: a wait’s `timeout` goes in its `with:`, next to `event`.", who), part.ID, 0)
	}
	ev, hasEv := w["event"]
	hasEv = hasEv && ev != nil && ev != ""
	hasDelay := w["delay"] != nil && w["delay"] != ""
	switch {
	case hasEv && hasDelay:
		c.err(fmt.Sprintf("%s (wait): `with` has both `event` and `delay`. Use `delay` for a pure time wait, or `event` with a `timeout`.", who), part.ID, 0)
	case !hasEv && !hasDelay:
		c.err(fmt.Sprintf("%s (wait) needs `event` (with a `timeout`) or `delay`.", who), part.ID, 0)
	case hasEv:
		if s, ok := ev.(string); ok && !isTemplate(s) && EventType(s) == nil {
			c.err(fmt.Sprintf("%s (wait): “event: %s” is not an event kind. Kinds: %s.", who, s, names(EventTypes)), part.ID, 0)
		}
		if w["timeout"] == nil {
			c.err(fmt.Sprintf("%s (wait) waits for an event, so it needs a `timeout` in `with`: a wait without an end is how a run gets stuck for ever.", who), part.ID, 0)
		}
		if s, ok := ev.(string); ok {
			if et := EventType(s); et != nil {
				c.waitSettings(part, who, s, et, w)
			}
		}
	}
	if u, set := w["until"]; set && u != nil {
		m, ok := plain(u)
		if n, _ := number(m["count"]); !ok || !isInteger(m["count"]) || n <= 1 {
			c.err(fmt.Sprintf("%s (wait): until must be { count: N } with N of 2 or more.", who), part.ID, 0)
		}
	}
}

// waitSettings checks the settings beside a wait's `event`: those of that kind,
// and no others (agent.idle needs idle_for, webhook.received needs name).
func (c *checker) waitSettings(part *Part, who, kind string, et *Type, w map[string]any) {
	own := map[string]bool{"event": true, "delay": true, "where": true, "timeout": true, "until": true, "on_timeout": true}
	mine := map[string]bool{}
	var takes []string
	for _, p := range et.Params {
		mine[p.Name] = true
		takes = append(takes, p.Name)
	}
	for _, k := range sortedKeys(w) {
		if !own[k] && !mine[k] && w[k] != nil {
			tail := " It has no settings."
			if len(takes) > 0 {
				tail = " It has: " + strings.Join(takes, ", ") + "."
			}
			c.err(fmt.Sprintf("%s (wait): “%s” is not a setting of %s.%s", who, k, kind, tail), part.ID, 0)
		}
	}
	for _, p := range et.Params {
		if v, isStr := w[p.Name].(string); p.Required && (w[p.Name] == nil || (isStr && v == "")) {
			c.err(fmt.Sprintf("%s (wait for %s) needs “%s”: %s", who, kind, p.Name, p.Help), part.ID, 0)
		}
	}
}

// graph checks loops, actions nothing reaches, and what expressions read.
func (c *checker) graph() {
	var actions []*Part
	for i := range c.parts {
		if c.parts[i].Kind == "action" {
			actions = append(actions, &c.parts[i])
		}
	}
	// The edges are the union of every `then` and every `after`.
	succ := map[string][]string{}
	hasIn := map[string]bool{}
	edge := func(from, to string) {
		if from == to || slices.Contains(succ[from], to) {
			return
		}
		succ[from] = append(succ[from], to)
		hasIn[to] = true
	}
	for _, x := range c.parts {
		if x.Kind != "action" {
			continue
		}
		for _, r := range c.after[x.ID] {
			edge(r.id, x.ID)
		}
	}
	for _, x := range c.parts {
		if x.Kind != "action" {
			continue
		}
		for _, r := range c.then[x.ID] {
			edge(x.ID, r.id)
		}
	}
	if c.onFail != "" && hasIn[c.onFail] {
		c.err(fmt.Sprintf("Action “%s” is the `on_fail` action: nothing may point at it. It runs only when a run fails or is stopped.", c.onFail), c.onFail, 0)
	}
	var starts []string
	for _, x := range c.parts {
		if x.Kind == "event" {
			starts = append(starts, x.ID)
		}
	}
	for _, x := range actions {
		if !hasIn[x.ID] && x.ID != c.onFail { // an entry action: nothing points at it
			starts = append(starts, x.ID)
		}
	}
	seen := map[string]bool{}
	var onStack []string
	var loops [][]string
	var walk func(id string)
	walk = func(id string) {
		seen[id] = true
		onStack = append(onStack, id)
		for _, s := range succ[id] {
			if at := slices.Index(onStack, s); at >= 0 {
				loops = append(loops, slices.Clone(onStack[at:]))
			} else if !seen[s] {
				walk(s)
			}
		}
		onStack = onStack[:len(onStack)-1]
	}
	roots := starts
	if c.onFail != "" && c.byID[c.onFail] != nil {
		roots = append(slices.Clone(starts), c.onFail)
	}
	for _, s := range roots {
		if !seen[s] {
			walk(s)
		}
	}
	for _, x := range actions {
		if !seen[x.ID] {
			c.err(fmt.Sprintf("“%s” can never run: no event entry or entry action leads to it.", x.ID), x.ID, 0)
			walk(x.ID)
		}
	}
	for _, loop := range loops {
		bounded := slices.ContainsFunc(loop, func(id string) bool { n, _ := number(c.byID[id].Data["max_visits"]); return n > 1 })
		if !bounded {
			c.err(fmt.Sprintf("Loop %s has no `max_visits`. Put `max_visits: 3` (or so) on one action of the loop, so it cannot go on for ever.", strings.Join(append(slices.Clone(loop), loop[0]), " → ")), loop[0], 0)
		}
	}
	reachOf := map[string]map[string]bool{}
	for _, x := range actions {
		acc := map[string]bool{}
		var rec func(string)
		rec = func(id string) {
			for _, s := range succ[id] {
				if !acc[s] {
					acc[s] = true
					rec(s)
				}
			}
		}
		rec(x.ID)
		reachOf[x.ID] = acc
	}
	c.before = map[string]map[string]bool{}
	for _, x := range actions {
		set := map[string]bool{}
		for _, o := range actions {
			if reachOf[o.ID][x.ID] {
				set[o.ID] = true
			}
		}
		c.before[x.ID] = set
	}

	for _, x := range c.parts {
		if x.Kind == "event" {
			info := EventType(x.Type)
			if info == nil {
				continue
			}
			sc := scope{event: fieldNames(info.Fields)}
			label := fmt.Sprintf("Event “%s”", x.ID)
			if w, ok := x.Data["where"].(string); ok {
				c.reads(&x, label+" where", w, true, sc)
			}
			if cc, ok := plain(x.Data["concurrency"]); ok {
				c.scan(&x, label+" concurrency key", cc["key"], sc)
			}
			continue
		}
		sc := scope{event: c.evFields, actions: true, run: true}
		label := fmt.Sprintf("Action “%s”", x.ID)
		if s, ok := x.Data["if"].(string); ok {
			c.reads(&x, label+" if", s, true, sc)
		}
		with, _ := plain(x.Data["with"])
		for _, k := range sortedKeys(with) {
			switch {
			case x.Type == "run_command" && k == "run":
			case x.Type == "wait" && k == "where":
				ws := sc
				ws.incoming = true
				if s, ok := with["event"].(string); ok {
					if info := EventType(s); info != nil {
						ws.inFields = fieldNames(info.Fields)
					}
				}
				if s, ok := with[k].(string); ok {
					c.reads(&x, label+" where", s, true, ws)
				}
			default:
				c.scan(&x, label, with[k], sc)
			}
		}
	}
}

func (c *checker) scan(part *Part, label string, v any, sc scope) {
	switch x := v.(type) {
	case string:
		c.reads(part, label, x, false, sc)
	case []any:
		for _, e := range x {
			c.scan(part, label, e, sc)
		}
	case map[string]any:
		for _, k := range sortedKeys(x) {
			c.scan(part, label, x[k], sc)
		}
	}
}

// reads checks what an expression (or the ${…} parts of a text) reads.
func (c *checker) reads(part *Part, label, text string, expr bool, sc scope) {
	code := text
	if !expr {
		var parts []string
		for _, m := range reTemplate.FindAllStringSubmatch(text, -1) {
			parts = append(parts, m[1])
		}
		code = strings.Join(parts, " ; ")
	}
	code = reQuoted.ReplaceAllString(code, "''")
	if strings.TrimSpace(code) == "" {
		return
	}
	for _, m := range reFunc.FindAllStringSubmatch(code, -1) {
		if !slices.Contains(Functions, m[1]) {
			c.err(fmt.Sprintf("%s: unknown function “%s”. Functions: %s.", label, m[1], strings.Join(Functions, ", ")), part.ID, 0)
		}
	}
	for _, m := range reRoot.FindAllStringSubmatchIndex(code, -1) {
		if m[0] > 0 {
			if prev := code[m[0]-1]; prev == '.' || prev == '_' || (prev >= '0' && prev <= '9') || (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') {
				continue
			}
		}
		root, name := code[m[2]:m[3]], code[m[4]:m[5]]
		switch root {
		case "event":
			if len(sc.event) > 0 && !slices.Contains(sc.event, name) {
				c.err(fmt.Sprintf("%s: the event has no “%s”. It has: %s.", label, name, strings.Join(sc.event, ", ")), part.ID, 0)
			}
		case "incoming":
			if !sc.incoming {
				c.err(fmt.Sprintf("%s: `incoming.` only exists in a wait’s `where`: it is the event the wait is testing. Elsewhere use `event.`, the event that started the run.", label), part.ID, 0)
			} else if len(sc.inFields) > 0 && !slices.Contains(sc.inFields, name) {
				c.err(fmt.Sprintf("%s: the incoming event has no “%s”. It has: %s.", label, name, strings.Join(sc.inFields, ", ")), part.ID, 0)
			}
		case "start":
			c.err(fmt.Sprintf("%s: `start.` is now `event.`, the event that started the run.", label), part.ID, 0)
		case "steps":
			c.err(fmt.Sprintf("%s: `steps.` is now `actions.`: write `actions.<id>`.", label), part.ID, 0)
		case "vars":
			if _, ok := c.vars[name]; !ok {
				c.err(fmt.Sprintf("%s: no variable “%s”. Define it under `vars:`.", label, name), part.ID, 0)
			}
		case "run":
			if !sc.run {
				c.err(fmt.Sprintf("%s: `run.` does not exist yet when an event entry is tested.", label), part.ID, 0)
			} else if !slices.Contains(RunFields, name) {
				c.err(fmt.Sprintf("%s: run has no “%s”. It has: %s.", label, name, strings.Join(RunFields, ", ")), part.ID, 0)
			}
		default: // actions
			if !sc.actions {
				c.err(fmt.Sprintf("%s: `actions.` does not exist yet when an event entry is tested. Only `event.` and `vars.` are there.", label), part.ID, 0)
				continue
			}
			target := c.byID[name]
			switch {
			case target == nil || target.Kind != "action":
				c.err(fmt.Sprintf("%s: “actions.%s” is not an action.", label, name), part.ID, 0)
			case !c.before[part.ID][name] && part.ID != c.onFail && !c.refBad:
				c.err(fmt.Sprintf("%s: “actions.%s” may not have run when “%s” runs. Only actions that come before it can be read.", label, name, part.ID), part.ID, 0)
			default:
				if fm := reField.FindStringSubmatch(code[m[1]:]); fm != nil {
					if info := ActionType(target.Type); info != nil && len(info.Fields) > 0 && !slices.Contains(fieldNames(info.Fields), fm[1]) {
						c.err(fmt.Sprintf("%s: “actions.%s” (%s) has no “%s”. It has: %s.", label, name, target.Type, fm[1], strings.Join(fieldNames(info.Fields), ", ")), part.ID, 0)
					}
				}
			}
		}
	}
}
