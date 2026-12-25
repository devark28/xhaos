package workflow

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

type sharedCase struct {
	Name     string `json:"name"`
	Text     string `json:"text"`
	Problems []struct {
		Level   string `json:"level"`
		Message string `json:"message"`
		Part    string `json:"part"`
		Line    int    `json:"line"`
	} `json:"problems"`
}

// The Go checker says what model.ts says, case by case (see cases.ts). The
// YAML syntax errors are the only thing left out: each library words them its own way.
func TestSharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []sharedCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 30 {
		t.Fatalf("only %d cases", len(cases))
	}
	line := func(p Problem) string {
		return fmt.Sprintf("%s|%s|%s|line %d", p.Level, p.Part, p.Message, p.Line)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var want, got []string
			for _, p := range c.Problems {
				want = append(want, line(Problem{Level: p.Level, Message: p.Message, Part: p.Part, Line: p.Line}))
			}
			for _, p := range Parse(c.Text).Problems {
				got = append(got, line(p))
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(want, got) {
				t.Errorf("problems differ\nwant (model.ts):\n  %s\ngot (check.go):\n  %s", strings.Join(want, "\n  "), strings.Join(got, "\n  "))
			}
		})
	}
}

func TestParseKeepsTheParts(t *testing.T) {
	p := Parse("workflow: a-b\nname: A\nevents:\n  agent_ended:\n    type: agent.completed\n    where: event.agent.id == 1\nactions:\n  notify_owner:\n    type: notify\n    after: events.agent_ended\n    with:\n      message: hi\n")
	if !p.OK || p.Workflow == nil {
		t.Fatalf("%+v", p.Problems)
	}
	w := p.Workflow
	if w.ID != "a-b" || len(w.Parts) != 2 || !w.Enabled {
		t.Fatalf("%+v", w)
	}
	if n := w.Action("notify_owner"); n == nil || n.Type != "notify" || n.Line != 8 || n.EndLine != 12 {
		t.Fatalf("action notify_owner: %+v", n)
	}
	if e := w.Event("agent_ended"); e == nil || e.Type != "agent.completed" {
		t.Fatalf("event agent_ended: %+v", e)
	}
	if got := Parse("enabled: false\nworkflow: a\nname: A\n").Workflow; got.Enabled {
		t.Error("enabled: false was read as true")
	}
}

// Every whole workflow written in the design doc passes the real checker. The
// doc is the spec; if an example fails, either the example or the checker is wrong.
func TestDocExamplesPassTheChecker(t *testing.T) {
	raw, err := os.ReadFile("../../docs/workflows-design.md")
	if err != nil {
		t.Fatal(err)
	}
	const open, closing = "```yaml\n", "```"
	text, n := string(raw), 0
	for {
		i := strings.Index(text, open)
		if i < 0 {
			break
		}
		text = text[i+len(open):]
		j := strings.Index(text, closing)
		if j < 0 {
			break
		}
		block := text[:j]
		text = text[j+len(closing):]
		if !strings.HasPrefix(block, "workflow:") || strings.Contains(block, "<id>") {
			continue // a fragment, or the skeleton with placeholders
		}
		n++
		name := strings.SplitN(block, "\n", 2)[0]
		t.Run(name, func(t *testing.T) {
			for _, p := range Parse(block).Problems {
				if p.Level == "error" {
					t.Errorf("line %d: %s", p.Line, p.Message)
				}
			}
		})
	}
	if n < 8 {
		t.Fatalf("found %d whole workflows in the doc, want at least 8", n)
	}
}
