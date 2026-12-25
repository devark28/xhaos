package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/workflow"
)

const whenIdle = `workflow: when-idle
name: When idle
events:
  rested:
    type: agent.idle
    idle_for: 1s
actions:
  notify_owner:
    type: notify
    after: events.rested
    with: { message: "${event.agent.title} rested" }
`

func TestAgentIdleStartsARunAfterTheRest(t *testing.T) {
	e := setup(t)
	e.on(e.save(whenIdle))
	t0 := time.Now()
	e.agent("one") // completes: a rest begins
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("a run before the rest was long enough: %+v", r)
	}
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
	if time.Since(t0) < time.Second {
		t.Errorf("it came after %v, before idle_for", time.Since(t0))
	}
	if n := e.notices(); len(n) != 1 || n[0] != "one rested" {
		t.Fatalf("notices = %q", n)
	}
	if r := e.runs()[0]; r.Info.Cause == nil || r.Info.Cause.Kind != "agent.idle" {
		t.Fatalf("cause = %+v", r.Info.Cause)
	}
	// It happens once for that rest.
	time.Sleep(1500 * time.Millisecond)
	if r := e.runs(); len(r) != 1 {
		t.Fatalf("runs = %d", len(r))
	}
}

func TestAgentIdleIsCancelledWhenTheAgentEnds(t *testing.T) {
	e := setup(t)
	e.on(e.save(strings.Replace(whenIdle, "1s", "2s", 1)))
	a := e.agent("brief")
	e.terminate(a)
	time.Sleep(2500 * time.Millisecond)
	e.flush()
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("a terminated agent counted as idle: %+v", r)
	}
}

// Switching a workflow on counts a rest that began before it.
func TestAgentIdleCountsARestThatBeganBeforeTheWorkflowWasOn(t *testing.T) {
	e := setup(t)
	it := e.save(whenIdle)
	e.agent("early")
	time.Sleep(1200 * time.Millisecond)
	e.on(it)
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
	if n := e.notices(); len(n) != 1 || n[0] != "early rested" {
		t.Fatalf("notices = %q", n)
	}
}

func TestAgentIdleSurvivesARestart(t *testing.T) {
	e := setup(t)
	e.on(e.save(strings.Replace(whenIdle, "1s", "3s", 1)))
	e.agent("one")
	// The rest's timer is set when the engine has the turn's event; a restart before that would lose it.
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if p, _ := e.s.Timers.Pending("workflow.idle"); len(p) == 1 {
			break
		}
	}
	e.s.Close()
	e.open()
	e.until("a finished run after the restart", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
}
