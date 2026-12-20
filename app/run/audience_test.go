package run_test

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/tool"
)

// Every tool names who calls it, in its registry entry (tool.Info for the
// agent's tools, the MCP endpoint's own list for the owner's), and the two
// registries agree: a name in both is Both in both, and nothing else is.
func TestEveryToolSaysWhoCallsIt(t *testing.T) {
	h := setup(t, nil)
	catalog := h.s.Tools.Catalog().Tools
	internal, external := map[string]tool.Audience{}, map[string]tool.Audience{}
	for _, info := range catalog {
		reg := internal
		if info.Source == "mcp" {
			reg = external
		}
		if _, dup := reg[info.Name]; dup {
			t.Errorf("%s is listed twice (%s)", info.Name, info.Source)
		}
		reg[info.Name] = info.Audience
	}
	if len(internal) < 15 || len(external) < 15 {
		t.Fatalf("registries look empty: %d internal, %d external", len(internal), len(external))
	}
	for name, aud := range internal {
		_, inMCP := external[name]
		switch {
		case aud == tool.Internal && inMCP:
			t.Errorf("%s is an MCP tool too, but the agent's registry says internal: declare both", name)
		case aud == tool.Both && !inMCP:
			t.Errorf("%s is both, but the MCP endpoint has no such tool", name)
		case aud != tool.Internal && aud != tool.Both:
			t.Errorf("%s: an agent's tool says %q; want internal or both", name, aud)
		}
	}
	for name, aud := range external {
		_, inRunner := internal[name]
		switch {
		case aud == tool.External && inRunner:
			t.Errorf("%s is an agent's tool too, but the MCP registry says external: declare both", name)
		case aud == tool.Both && !inRunner:
			t.Errorf("%s is both, but agents have no such tool", name)
		case aud != tool.External && aud != tool.Both:
			t.Errorf("%s: an MCP tool says %q; want external or both", name, aud)
		}
		if aud == tool.Both && internal[name] != tool.Both {
			t.Errorf("%s is both for MCP but %q for agents", name, internal[name])
		}
	}
	if internal["set_model"] != tool.Both {
		t.Errorf("set_model is %q; it is both", internal["set_model"])
	}

	// docs/mcp.md lists them, each under the right audience.
	doc, err := os.ReadFile("../../docs/mcp.md")
	if err != nil {
		t.Fatal(err)
	}
	section := string(doc)
	if i := strings.Index(section, "## Who calls which tool"); i >= 0 {
		section = section[i:]
		if j := strings.Index(section[3:], "\n## "); j >= 0 {
			section = section[:j+3]
		}
	} else {
		t.Fatal("docs/mcp.md has no “Who calls which tool” section")
	}
	listed := map[tool.Audience]map[string]bool{}
	for _, aud := range []tool.Audience{tool.Internal, tool.External, tool.Both} {
		listed[aud] = map[string]bool{}
		m := regexp.MustCompile(`(?m)^- \*\*` + strings.Title(string(aud)) + `\*\*[^\n]*(?:\n  [^\n]*)*`).FindString(section)
		for _, name := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(m, -1) {
			listed[aud][name[1]] = true
		}
	}
	want := map[tool.Audience][]string{}
	for name, aud := range internal {
		if aud == tool.Internal {
			want[aud] = append(want[aud], name)
		}
	}
	for name, aud := range external {
		if aud == tool.External || aud == tool.Both {
			want[aud] = append(want[aud], name)
		}
	}
	for aud, names := range want {
		sort.Strings(names)
		for _, n := range names {
			if !listed[aud][n] {
				t.Errorf("docs/mcp.md does not list %s under %s", n, aud)
			}
		}
		for n := range listed[aud] {
			if !slicesHas(names, n) {
				t.Errorf("docs/mcp.md lists %s under %s, but it is not", n, aud)
			}
		}
	}
}

func slicesHas(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
