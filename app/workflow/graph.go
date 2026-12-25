package workflow

import "strings"

// A Ref is a reference to an event entry or an action: events.<id>, actions.<id>.
type Ref struct{ Kind, ID string }

func (r Ref) String() string { return r.Kind + "s." + r.ID }

// ParseRef reads "actions.x" or "events.x" (the checker has already refused
// anything else in a workflow that passed).
func ParseRef(s string) (Ref, bool) {
	m := reAnyRef.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil || !IDPattern.MatchString(m[2]) {
		return Ref{}, false
	}
	return Ref{strings.TrimSuffix(m[1], "s"), m[2]}, true
}

// Edges are the order of a workflow: the union of every `then` and every
// `after`, with duplicates merged (docs section 4.7).
type Edges struct {
	// Before lists what comes before each action (an event entry or an action).
	Before map[string][]Ref
	// Reach says which actions can be reached from an action by going forward.
	Reach map[string]map[string]bool
}

// Edges computes the edges of a workflow that passed the checker.
func (w *Workflow) Edges() *Edges {
	e := &Edges{Before: map[string][]Ref{}, Reach: map[string]map[string]bool{}}
	succ := map[string][]string{}
	add := func(from Ref, to string) {
		for _, r := range e.Before[to] {
			if r == from {
				return
			}
		}
		e.Before[to] = append(e.Before[to], from)
		if from.Kind == "action" {
			succ[from.ID] = append(succ[from.ID], to)
		}
	}
	for _, p := range w.Parts {
		if p.Kind != "action" {
			continue
		}
		for _, s := range ToList(p.Data["after"]) {
			if r, ok := ParseRef(s); ok {
				add(r, p.ID)
			}
		}
	}
	for _, p := range w.Parts {
		if p.Kind != "action" {
			continue
		}
		for _, s := range ToList(p.Data["then"]) {
			if r, ok := ParseRef(s); ok && r.Kind == "action" {
				add(Ref{"action", p.ID}, r.ID)
			}
		}
	}
	for _, p := range w.Parts {
		if p.Kind != "action" {
			continue
		}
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
		rec(p.ID)
		e.Reach[p.ID] = acc
	}
	return e
}
