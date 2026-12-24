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
		Card    string `json:"card"`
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
		return fmt.Sprintf("%s|%s|%s|line %d", p.Level, p.Card, p.Message, p.Line)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var want, got []string
			for _, p := range c.Problems {
				want = append(want, line(Problem{Level: p.Level, Message: p.Message, Card: p.Card, Line: p.Line}))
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

func TestParseKeepsTheCards(t *testing.T) {
	p := Parse("workflow: a-b\nname: A\nevents:\n  e:\n    type: agent.completed\nwhen:\n  w:\n    event: e\n    where: event.agent.id == 1\nactions:\n  n:\n    type: notify\n    after: w\n    with:\n      message: hi\n")
	if !p.OK || p.Workflow == nil {
		t.Fatalf("%+v", p.Problems)
	}
	w := p.Workflow
	if w.ID != "a-b" || len(w.Cards) != 3 || !w.Enabled {
		t.Fatalf("%+v", w)
	}
	if n := w.Card("n"); n == nil || n.Type != "notify" || n.Line != 11 || n.EndLine != 15 {
		t.Fatalf("card n: %+v", n)
	}
	if got := Parse("enabled: false\nworkflow: a\nname: A\n").Workflow; got.Enabled {
		t.Error("enabled: false was read as true")
	}
}
