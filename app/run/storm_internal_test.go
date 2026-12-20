package run

import (
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
)

func filler(n int) []agent.MessageData {
	out := make([]agent.MessageData, n)
	for i := range out {
		out[i] = agent.MessageData{From: agent.FromAgent, Body: "x"}
	}
	return out
}

func compactions(seen ...int) []agent.MessageData {
	var out []agent.MessageData
	for _, s := range seen {
		out = append(out, agent.MessageData{From: agent.FromCompaction, Seen: s})
	}
	return out
}

// Agent 197: compactions at 2565, 2585 and 2611, then the fourth was due at 2653.
func TestStormStopsTheFourthCompactionOfTheAgent197Run(t *testing.T) {
	conv := filler(2653)
	conv[2640] = agent.MessageData{From: agent.FromTool, Results: []llm.ToolResult{{CallID: "c", Content: strings.Repeat("x", 30_039)}}}
	conv[2639] = agent.MessageData{From: agent.FromAgent, Calls: []llm.ToolCall{{ID: "c", Name: "bash"}}}
	why := compactionStorm(compactions(1156, 2547, 2565, 2585, 2611), conv)
	for _, want := range []string{"filled up 3 times within 90 messages", "30039 bytes from bash", "Send a message to continue"} {
		if !strings.Contains(why, want) {
			t.Errorf("missing %q in %q", want, why)
		}
	}
}

func TestStormLeavesSpacedCompactionsAlone(t *testing.T) {
	// 184's normal rhythm: a compaction every 130 messages or so.
	if why := compactionStorm(compactions(500, 640, 770), filler(900)); why != "" {
		t.Fatalf("stopped a healthy agent: %s", why)
	}
	if why := compactionStorm(compactions(800, 850), filler(900)); why != "" {
		t.Fatalf("two compactions are not a storm: %s", why)
	}
}

func TestStormCountResetsWhenTheOwnerWrites(t *testing.T) {
	conv := filler(900)
	conv[880] = agent.MessageData{From: agent.FromOwner, Body: "carry on"}
	if why := compactionStorm(compactions(820, 840, 860), conv); why != "" {
		t.Fatalf("the owner's message did not reset the count: %s", why)
	}
	conv = append(conv, filler(5)...)
	if why := compactionStorm(compactions(820, 840, 860, 890, 893, 899), conv); why == "" {
		t.Fatal("three compactions since the owner wrote should stop it")
	}
}
