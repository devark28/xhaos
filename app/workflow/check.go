package workflow

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// A Card is one entry of events:, when: or actions:.
type Card struct {
	ID   string         `json:"id"`
	Kind string         `json:"kind"` // event, when, action
	Type string         `json:"type"` // events and actions: their type; when cards: "when"
	Data map[string]any `json:"data"`
	// Line and EndLine (1-based) are where the card starts and ends in the text.
	Line    int `json:"line"`
	EndLine int `json:"endLine"`
}

// A Problem is one thing the checker found. Its messages are written for a
// model to read and fix the text with.
type Problem struct {
	Level   string `json:"level"` // error or warning
	Message string `json:"message"`
	Card    string `json:"card,omitempty"`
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
	OnFail      string         `json:"onFail,omitempty"`
	Cards       []Card         `json:"cards"`
}

// Parsed is what Parse returns: the workflow (nil when the text is not YAML
// of the right shape), every problem, and whether none is an error.
type Parsed struct {
	Workflow *Workflow `json:"workflow"`
	Problems []Problem `json:"problems"`
	OK       bool      `json:"ok"`
}

// Card returns the card with this id.
func (w *Workflow) Card(id string) *Card {
	for i := range w.Cards {
		if w.Cards[i].ID == id {
			return &w.Cards[i]
		}
	}
	return nil
}

var rootKeys = []string{"workflow", "name", "description", "enabled", "vars", "limits", "events", "when", "actions", "on_fail"}

var sections = []struct{ name, kind string }{{"events", "event"}, {"when", "when"}, {"actions", "action"}}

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
	reRef      = regexp.MustCompile(`(steps|start|event|vars|run)\.([A-Za-z_]\w*)`)
	reTemplate = regexp.MustCompile(`\$\{([^}]*)\}`)
	reQuoted   = regexp.MustCompile(`'[^']*'|"[^"]*"`)
	reField    = regexp.MustCompile(`^\.([A-Za-z_]\w*)`)
	reAgentEv  = regexp.MustCompile(`^agent\.`)
)

type checker struct {
	problems []Problem
	cardLine map[string]int
	cards    []Card
	byID     map[string]*Card
	vars     map[string]any
	onFail   string
	before   map[string]map[string]bool
	start    map[string]bool
}

func (c *checker) err(msg, card string, line int) {
	if line == 0 && card != "" {
		line = c.cardLine[card]
	}
	c.problems = append(c.problems, Problem{"error", msg, card, line})
}
func (c *checker) warn(msg, card string) {
	c.problems = append(c.problems, Problem{"warning", msg, card, c.cardLine[card]})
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
	c := &checker{problems: problems, cardLine: map[string]int{}, byID: map[string]*Card{}}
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
		if !slices.Contains(rootKeys, k) {
			c.err(fmt.Sprintf("Unknown top-level key “%s”. Allowed: %s.", k, strings.Join(rootKeys, ", ")), "", keyLine(k))
		}
	}
	if s, ok := root["workflow"].(string); !ok || !SlugPattern.MatchString(s) {
		c.err("`workflow:` is the workflow’s id: lower-case words joined by “-”, e.g. review-loop.", "", max(keyLine("workflow"), 1))
	}
	if s, ok := root["name"].(string); !ok || strings.TrimSpace(s) == "" {
		c.err("`name:` is required: a short title.", "", max(keyLine("name"), 1))
	}

	// ---- the cards
	for _, sec := range sections {
		node := valNode[sec.name]
		if node == nil || (node.Kind == yaml.ScalarNode && node.Tag == "!!null") {
			continue
		}
		if node.Kind != yaml.MappingNode {
			c.err(fmt.Sprintf("`%s:` is a mapping of id → card.", sec.name), "", keyLine(sec.name))
			continue
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			id := k.Value
			c.cardLine[id] = k.Line
			if !IDPattern.MatchString(id) {
				c.err(fmt.Sprintf("“%s” is not a card id: use lower-case words joined by “_”, starting with a letter.", id), id, k.Line)
			}
			if c.byID[id] != nil {
				c.err(fmt.Sprintf("The id “%s” is used twice. Ids are unique across events, when cards and actions.", id), id, k.Line)
				continue
			}
			var data map[string]any
			if v.Kind != yaml.MappingNode || v.Decode(&data) != nil {
				c.err(fmt.Sprintf("Card “%s” must be a mapping.", id), id, k.Line)
				continue
			}
			if data == nil {
				data = map[string]any{}
			}
			typ := "when"
			if sec.kind != "when" {
				typ = ""
				if t, ok := data["type"]; ok && t != nil {
					typ = fmt.Sprint(t)
				}
			}
			c.cards = append(c.cards, Card{ID: id, Kind: sec.kind, Type: typ, Data: data, Line: k.Line, EndLine: lastLine(v)})
			c.byID[id] = &c.cards[len(c.cards)-1]
		}
	}
	// pointers into the slice may have moved while it grew
	for i := range c.cards {
		c.byID[c.cards[i].ID] = &c.cards[i]
	}
	hasKind := func(kind string) bool {
		return slices.ContainsFunc(c.cards, func(x Card) bool { return x.Kind == kind })
	}
	if !hasKind("when") {
		c.err("A workflow needs at least one when card: it is what starts a run.", "", 0)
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
	if s, ok := root["on_fail"].(string); ok {
		c.onFail = s
	}
	if _, set := root["on_fail"]; set && root["on_fail"] != nil {
		if t := c.byID[c.onFail]; c.onFail == "" || t == nil || t.Kind != "action" {
			c.err("`on_fail:` names an action card: it runs when a run fails or is stopped.", "", keyLine("on_fail"))
		}
	}

	// ---- each card on its own
	for i := range c.cards {
		switch card := &c.cards[i]; card.Kind {
		case "event":
			c.checkEvent(card)
		case "when":
			c.checkWhen(card)
		default:
			c.checkAction(card)
		}
	}
	c.graph()

	wf := &Workflow{Vars: c.vars, Limits: limits, OnFail: c.onFail, Cards: c.cards, Enabled: root["enabled"] != false}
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

func (c *checker) params(card *Card, defs []Param, values map[string]any, where string) {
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
			c.err(fmt.Sprintf("%s has no field “%s”.%s", where, k, tail), card.ID, 0)
		}
	}
	for _, d := range defs {
		v := values[d.Name]
		if s, isStr := v.(string); v == nil || (isStr && s == "") {
			if d.Required {
				c.err(fmt.Sprintf("%s needs “%s”: %s", where, d.Name, d.Help), card.ID, 0)
			}
			continue
		}
		if isTemplate(v) && d.Type != "enum" {
			continue // checked when the run starts
		}
		bad := func(what string) {
			c.err(fmt.Sprintf("%s: “%s” must be %s.", where, d.Name, what), card.ID, 0)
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
			if !isStr && !(d.Name == "after" && allStrings(v)) {
				bad("text")
			}
		}
	}
}

func allStrings(v any) bool {
	list, ok := v.([]any)
	if !ok {
		return false
	}
	for _, e := range list {
		if _, ok := e.(string); !ok {
			return false
		}
	}
	return true
}

func (c *checker) checkEvent(card *Card) {
	info := EventType(card.Type)
	if info == nil {
		what := "no type"
		if card.Type != "" {
			what = fmt.Sprintf("unknown type “%s”", card.Type)
		}
		c.err(fmt.Sprintf("Event “%s” has %s. Types: %s. A custom event is custom.<name>: lowercase letters, digits and _, starting with a letter.", card.ID, what, names(EventTypes)), card.ID, 0)
		return
	}
	rest := map[string]any{}
	for k, v := range card.Data {
		if k != "type" {
			rest[k] = v
		}
	}
	c.params(card, info.Params, rest, fmt.Sprintf("Event “%s” (%s)", card.ID, card.Type))
}

func (c *checker) checkWhen(card *Card) {
	d := card.Data
	c.params(card, WhenParams, d, fmt.Sprintf("When “%s”", card.ID))
	var ev *Card
	if s, ok := d["event"].(string); ok {
		ev = c.byID[s]
	}
	if d["event"] != nil && (ev == nil || ev.Kind != "event") {
		var evs []string
		for _, x := range c.cards {
			if x.Kind == "event" {
				evs = append(evs, x.ID)
			}
		}
		list := strings.Join(evs, ", ")
		if list == "" {
			list = "none yet"
		}
		c.err(fmt.Sprintf("When “%s”: “event: %v” is not an event card. Events: %s.", card.ID, d["event"], list), card.ID, 0)
	}
	if d["after"] != nil {
		if d["timeout"] == nil {
			c.err(fmt.Sprintf("When “%s” waits (it has `after`), so it needs a `timeout`: a wait without an end is how a run gets stuck for ever.", card.ID), card.ID, 0)
		}
		for _, a := range ToList(d["after"]) {
			if t := c.byID[a]; t == nil || t.Kind == "event" {
				c.err(fmt.Sprintf("When “%s”: after “%s” is not a when or action card.", card.ID, a), card.ID, 0)
			}
		}
	} else if d["timeout"] != nil || d["on_timeout"] != nil {
		c.warn(fmt.Sprintf("When “%s” starts runs, so timeout and on_timeout do nothing here.", card.ID), card.ID)
	}
	if u, set := d["until"]; set && u != nil {
		m, ok := plain(u)
		if n, _ := number(m["count"]); !ok || !isInteger(m["count"]) || n <= 1 {
			c.err(fmt.Sprintf("When “%s”: until must be { count: N } with N of 2 or more.", card.ID), card.ID, 0)
		}
	}
	if cc, set := d["concurrency"]; set && cc != nil {
		m, ok := plain(cc)
		_, keyIsString := m["key"].(string)
		oc, hasOC := m["on_conflict"]
		if !ok || !keyIsString || (hasOC && oc != nil && oc != "skip" && oc != "queue") {
			c.err(fmt.Sprintf("When “%s”: concurrency must be { key: \"…\", on_conflict: skip | queue }.", card.ID), card.ID, 0)
		}
	}
	if d["after"] == nil && ev != nil && reAgentEv.MatchString(typeName(ev.Type)) && d["where"] == nil && d["concurrency"] == nil {
		c.warn(fmt.Sprintf("When “%s” starts a run for every %s event. Add a `where` or a `concurrency` key.", card.ID, ev.Type), card.ID)
	}
}

func typeName(t string) string {
	if info := EventType(t); info != nil {
		return info.Name
	}
	return "undefined"
}

func (c *checker) checkAction(card *Card) {
	d := card.Data
	info := ActionType(card.Type)
	if info == nil {
		what := "no type"
		if card.Type != "" {
			what = fmt.Sprintf("unknown type “%s”", card.Type)
		}
		c.err(fmt.Sprintf("Action “%s” has %s. Types: %s. There is no install or deploy action, on purpose.", card.ID, what, names(ActionTypes)), card.ID, 0)
		return
	}
	top := map[string]any{}
	for k, v := range d {
		if k != "type" && k != "with" {
			top[k] = v
		}
	}
	c.params(card, ActionCommon, top, fmt.Sprintf("Action “%s”", card.ID))
	w, withIsMap := plain(d["with"])
	if d["with"] != nil && !withIsMap {
		c.err(fmt.Sprintf("Action “%s”: `with:` is a mapping of the type’s fields.", card.ID), card.ID, 0)
	}
	if w == nil {
		w = map[string]any{}
	}
	c.params(card, info.Params, w, fmt.Sprintf("Action “%s” (%s)", card.ID, card.Type))
	if d["on_error"] == "retry" && d["retries"] == nil {
		c.warn(fmt.Sprintf("Action “%s” retries twice by default (retries: 2).", card.ID), card.ID)
	}
	after := ToList(d["after"])
	if len(after) == 0 && c.onFail != card.ID {
		hint := ", or name it in `on_fail:`"
		if c.onFail != "" {
			hint = ""
		}
		c.err(fmt.Sprintf("Action “%s” has no `after`, so nothing ever runs it. Say which card it follows%s.", card.ID, hint), card.ID, 0)
	}
	for _, a := range after {
		if t := c.byID[a]; t == nil || t.Kind == "event" {
			c.err(fmt.Sprintf("Action “%s”: after “%s” is not a when or action card.", card.ID, a), card.ID, 0)
		}
	}
	if slices.Contains(after, card.ID) {
		c.err(fmt.Sprintf("Action “%s” cannot come after itself. For a loop, go through another card.", card.ID), card.ID, 0)
	}
}

// graph checks loops, cards nothing reaches, and what expressions read.
func (c *checker) graph() {
	var flow []*Card
	for i := range c.cards {
		if c.cards[i].Kind != "event" {
			flow = append(flow, &c.cards[i])
		}
	}
	succ := map[string][]string{}
	for _, x := range flow {
		succ[x.ID] = nil
	}
	for _, x := range flow {
		for _, a := range ToList(x.Data["after"]) {
			if _, ok := succ[a]; ok && a != x.ID {
				succ[a] = append(succ[a], x.ID)
			}
		}
	}
	var starts []string
	for _, x := range flow {
		if x.Kind == "when" && x.Data["after"] == nil {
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
	if _, ok := succ[c.onFail]; c.onFail != "" && ok {
		roots = append(slices.Clone(starts), c.onFail)
	}
	for _, s := range roots {
		if !seen[s] {
			walk(s)
		}
	}
	for _, x := range flow { // map order in TS is the flow order
		if !seen[x.ID] {
			c.err(fmt.Sprintf("“%s” can never run: no starting when card leads to it.", x.ID), x.ID, 0)
			walk(x.ID)
		}
	}
	for _, loop := range loops {
		bounded := slices.ContainsFunc(loop, func(id string) bool { n, _ := number(c.byID[id].Data["max_visits"]); return n > 1 })
		if !bounded {
			c.err(fmt.Sprintf("Loop %s has no `max_visits`. Put `max_visits: 3` (or so) on one card of the loop, so it cannot go on for ever.", strings.Join(append(slices.Clone(loop), loop[0]), " → ")), loop[0], 0)
		}
	}
	reach := func(from string) map[string]bool {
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
		rec(from)
		return acc
	}
	reachOf := map[string]map[string]bool{}
	for _, x := range flow {
		reachOf[x.ID] = reach(x.ID)
	}
	c.before = map[string]map[string]bool{}
	for _, x := range flow {
		set := map[string]bool{}
		for _, o := range flow {
			if reachOf[o.ID][x.ID] {
				set[o.ID] = true
			}
		}
		c.before[x.ID] = set
	}
	c.start = map[string]bool{}
	for _, f := range WhenFields {
		c.start[f.Name] = true
	}
	for _, t := range flow {
		if t.Kind == "when" && t.Data["after"] == nil {
			for _, f := range c.eventFields(t) {
				c.start[f] = true
			}
		}
	}
	type scope struct {
		event []string
		hasEv bool
		start bool
	}
	for _, x := range flow {
		if x.Kind == "when" {
			starting := x.Data["after"] == nil
			ev := c.eventFields(x)
			if w, ok := x.Data["where"].(string); ok {
				c.refs(x, fmt.Sprintf("When “%s” where", x.ID), w, true, ev, true, !starting)
			}
			if cc, ok := plain(x.Data["concurrency"]); ok {
				c.scan(x, fmt.Sprintf("When “%s” concurrency key", x.ID), cc["key"], ev, true, false)
			}
			continue
		}
		if s, ok := x.Data["if"].(string); ok {
			c.refs(x, fmt.Sprintf("Action “%s” if", x.ID), s, true, nil, false, true)
		}
		c.scan(x, fmt.Sprintf("Action “%s”", x.ID), x.Data["with"], nil, false, true)
	}
}

// eventFields are the fields of the event a when card waits for.
func (c *checker) eventFields(when *Card) []string {
	s, _ := when.Data["event"].(string)
	ev := c.byID[s]
	if ev == nil {
		return nil
	}
	info := EventType(ev.Type)
	if info == nil {
		return nil
	}
	return fieldNames(info.Fields)
}

func (c *checker) scan(card *Card, label string, v any, ev []string, hasEv, start bool) {
	switch x := v.(type) {
	case string:
		c.refs(card, label, x, false, ev, hasEv, start)
	case []any:
		for _, e := range x {
			c.scan(card, label, e, ev, hasEv, start)
		}
	case map[string]any:
		for _, k := range sortedKeys(x) {
			c.scan(card, label, x[k], ev, hasEv, start)
		}
	}
}

// refs checks what an expression (or the ${…} parts of a text) reads.
func (c *checker) refs(card *Card, label, text string, expr bool, ev []string, hasEv, start bool) {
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
			c.err(fmt.Sprintf("%s: unknown function “%s”. Functions: %s.", label, m[1], strings.Join(Functions, ", ")), card.ID, 0)
		}
	}
	for _, m := range reRef.FindAllStringSubmatchIndex(code, -1) {
		if m[0] > 0 {
			if prev := code[m[0]-1]; prev == '.' || prev == '_' || (prev >= '0' && prev <= '9') || (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') {
				continue
			}
		}
		root, name := code[m[2]:m[3]], code[m[4]:m[5]]
		switch root {
		case "event":
			if !hasEv {
				c.err(fmt.Sprintf("%s: `event.` only exists in a when card’s `where`. Here use `start.` (the event that started the run) or `steps.<id>`.", label), card.ID, 0)
			} else if !slices.Contains(ev, name) {
				c.err(fmt.Sprintf("%s: this event has no “%s”. It has: %s.", label, name, strings.Join(ev, ", ")), card.ID, 0)
			}
		case "start":
			if !start {
				c.err(fmt.Sprintf("%s: a starting when card has no `start.` yet: use `event.`.", label), card.ID, 0)
			} else if !c.start[name] {
				c.err(fmt.Sprintf("%s: the starting event has no “%s”. It has: %s.", label, name, strings.Join(c.startNames(), ", ")), card.ID, 0)
			}
		case "vars":
			if _, ok := c.vars[name]; !ok {
				c.err(fmt.Sprintf("%s: no variable “%s”. Define it under `vars:`.", label, name), card.ID, 0)
			}
		case "run":
			if !slices.Contains(RunFields, name) {
				c.err(fmt.Sprintf("%s: run has no “%s”. It has: %s.", label, name, strings.Join(RunFields, ", ")), card.ID, 0)
			}
		default: // steps
			target := c.byID[name]
			switch {
			case target == nil || target.Kind == "event":
				c.err(fmt.Sprintf("%s: “steps.%s” is not a when or action card.", label, name), card.ID, 0)
			case !c.before[card.ID][name] && card.ID != c.onFail:
				c.err(fmt.Sprintf("%s: “steps.%s” may not have run when “%s” runs. Only cards that come before it can be read.", label, name, card.ID), card.ID, 0)
			case target.Kind == "action":
				if fm := reField.FindStringSubmatch(code[m[1]:]); fm != nil {
					if info := ActionType(target.Type); info != nil && len(info.Fields) > 0 && !slices.Contains(fieldNames(info.Fields), fm[1]) {
						c.err(fmt.Sprintf("%s: “steps.%s” (%s) has no “%s”. It has: %s.", label, name, target.Type, fm[1], strings.Join(fieldNames(info.Fields), ", ")), card.ID, 0)
					}
				}
			}
		}
	}
}

// startNames lists the fields of the starting event in the order the checker met them.
func (c *checker) startNames() []string {
	var out []string
	for _, f := range WhenFields {
		out = append(out, f.Name)
	}
	seen := map[string]bool{}
	for _, f := range out {
		seen[f] = true
	}
	for _, x := range c.cards {
		if x.Kind == "when" && x.Data["after"] == nil {
			for _, f := range c.eventFields(&x) {
				if !seen[f] {
					seen[f] = true
					out = append(out, f)
				}
			}
		}
	}
	return out
}
