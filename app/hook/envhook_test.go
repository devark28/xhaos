package hook

import "testing"

func TestExpandKnownNamesOnly(t *testing.T) {
	vars := map[string]string{"XHAOS_PROJECT": "7", "XHAOS_PROJECT_CACHE": "/c/p", "XHAOS_AGENT": "3", "XHAOS_PROJECT_ROOT": "/r"}
	for in, want := range map[string]string{
		"$XHAOS_PROJECT_CACHE/x":       "/c/p/x", // the longest name, not $XHAOS_PROJECT + "_CACHE"
		"${XHAOS_PROJECT}_CACHE":       "7_CACHE",
		"a${XHAOS_AGENT}b$XHAOS_AGENT": "a3b3",
		"$XHAOS_AGENTS":                "$XHAOS_AGENTS", // another name: left as typed
		"$HOME ${HOME} $(id) `id`":     "$HOME ${HOME} $(id) `id`",
		"$$XHAOS_AGENT":                "$3",
		"cost $":                       "cost $",
		"${XHAOS_AGENT":                "${XHAOS_AGENT",
		"${XHAOS_AGENT }":              "${XHAOS_AGENT }",
		"plain":                        "plain",
	} {
		if got, ok := expand(in, vars); !ok || got != want {
			t.Errorf("expand(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	// A name the agent has no value for (no project folder) skips the pair.
	if _, ok := expand("$XHAOS_PROJECT_CACHE/x", map[string]string{"XHAOS_AGENT": "3"}); ok {
		t.Error("a value without a project was expanded")
	}
}
