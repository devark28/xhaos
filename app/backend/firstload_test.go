package backend_test

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/scaleseed"
	"github.com/devark28/xhaos/app/workspace"
)

// The first page load must stay cheap however big the workspace grows. This
// seeds a small, busy workspace (long histories, many channels and memories)
// and fails when a call the page makes at start sends more than its budget.
// The budgets are about twice what the calls send today at this scale; a
// failure means something that is not visible at start (a long tool output,
// a closed panel's list, a finished agent's history) went back into a
// first-load call. Raise a budget only after measuring why it grew.
// The same seeding at the live server's size is in cmd/scaleseed.
// What the first-load calls may send for the small seeded workspace (JSON bytes).
const (
	SnapshotBudget = 400_000
	ChannelsBudget = 20_000
)

func TestFirstLoadStaysWithinBudget(t *testing.T) {
	s, err := backend.Open(filepath.Join(t.TempDir(), "x.db"), backend.Options{DisableRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := scaleseed.Seed(s.DB(), workspace.DefaultID, scaleseed.Small()); err != nil {
		t.Fatal(err)
	}
	size := func(name string, v any, err error, budget int) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, _ := json.Marshal(v)
		t.Logf("%-20s %8d bytes (budget %d)", name, len(b), budget)
		if len(b) > budget {
			t.Errorf("%s sends %d bytes at start, over its budget of %d", name, len(b), budget)
		}
	}
	snap, err := s.Agents.Snapshot(workspace.DefaultID)
	size("agent.Snapshot", snap, err, SnapshotBudget)
	chans, err := s.Channels.Owner().Channels(workspace.DefaultID)
	size("channel.Channels", chans, err, ChannelsBudget)

	// Nothing the page shows only when asked may be in the snapshot.
	for _, e := range snap.Transcript {
		if len(e.Data) > 8_000 {
			t.Errorf("event %d (%s) in the snapshot is %d bytes; a long one is left out and loads when opened", e.Seq, e.Kind, len(e.Data))
		}
	}
	for _, a := range snap.Agents {
		if a.Status == "terminated" {
			for _, e := range snap.Transcript {
				if e.AgentID == a.ID {
					t.Fatalf("terminated agent %d has transcript events in the snapshot", a.ID)
				}
			}
		}
	}
}
