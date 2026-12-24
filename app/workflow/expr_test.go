package workflow

import "testing"

func roots() map[string]any {
	return map[string]any{
		"event": map[string]any{
			"agent":   map[string]any{"id": float64(7), "title": "Fix it", "origin": "owner"},
			"git":     map[string]any{"branch": "fix/x"},
			"outcome": "complete",
		},
		"start": map[string]any{"agent": map[string]any{"id": float64(7)}},
		"steps": map[string]any{"test": map[string]any{"ok": true, "output": "done"}},
		"vars":  map[string]any{"model": "openai/gpt-6"},
		"run":   map[string]any{"id": "r-1"},
	}
}

func TestEval(t *testing.T) {
	for src, want := range map[string]any{
		"event.agent.id == 7":                                             true,
		"event.agent.origin != 'workflow'":                                true,
		"event.agent.id == 7 && event.outcome == \"complete\"":            true,
		"event.agent.id > 7 || !steps.test.ok":                            false,
		"startsWith(event.git.branch, 'fix/')":                            true,
		"endsWith(event.git.branch, '/x') && len(event.agent.title) == 6": true,
		"contains(steps.test.output, 'on')":                               true,
		"event.nothing.at.all == null":                                    true,
		"event.nothing == 'x'":                                            false,
		"event.agent.id < 10":                                             true,
		"(1 < 2) == true":                                                 true,
		"steps.test.ok":                                                   true,
		"2.5 >= 2.5":                                                      true,
	} {
		got, err := Eval(src, roots())
		if err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", src, got, err, want)
		}
	}
	for _, src := range []string{"event.agent.id ==", "foo(1)", "event.agent.title < 3", "'open", "event.agent.id @ 3", "colour.red", "len(1, 2)", "(1"} {
		if v, err := Eval(src, roots()); err == nil {
			t.Errorf("%s: want an error, got %v", src, v)
		}
	}
}

func TestExpand(t *testing.T) {
	v, err := Expand("${start.agent.id}", roots())
	if err != nil || v != float64(7) {
		t.Errorf("whole value keeps its type: %v %v", v, err)
	}
	s, err := ExpandText("#${start.agent.id} “${event.agent.title}” on ${vars.model} ${steps.test.nope}.", roots())
	if err != nil || s != "#7 “Fix it” on openai/gpt-6 ." {
		t.Errorf("%q %v", s, err)
	}
	if _, err := Expand("${oops", roots()); err == nil {
		t.Error("an open ${ is an error")
	}
	got, _ := ExpandAll(map[string]any{"a": []any{"x ${vars.model}", float64(1)}}, roots())
	if got.(map[string]any)["a"].([]any)[0] != "x openai/gpt-6" {
		t.Errorf("%v", got)
	}
	ok, err := Condition("", roots())
	if !ok || err != nil {
		t.Error("an empty condition is true")
	}
}
