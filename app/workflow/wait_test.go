package workflow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/workflow"
)

// waitForPartner is the review-loop's shape: a run starts on one event, then
// waits for another agent to complete.
const waitForPartner = `workflow: wait-for-partner
name: Wait for the partner
events:
  agent_ended:
    type: agent.terminated
actions:
  wait_for_partner:
    type: wait
    after: events.agent_ended
    with:
      event: agent.completed
      where: incoming.agent.title == 'partner'
      timeout: 1h
  notify_owner_matched:
    type: notify
    after: actions.wait_for_partner
    with:
      message: "Partner ${actions.wait_for_partner.event.agent.title} came, run ${run.id}."
`

// until polls the runs until check says so.
func (e *env) until(what string, check func(runs []workflow.Run) bool) []workflow.Run {
	e.t.Helper()
	var r []workflow.Run
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if r = e.runs(); check(r) {
			return r
		}
	}
	e.t.Fatalf("never saw %s: %+v", what, r)
	return nil
}

func TestWaitHoldsTheRunUntilTheEventComes(t *testing.T) {
	e := setup(t)
	e.on(e.save(waitForPartner))
	e.terminate(e.agent("one"))
	r := e.until("a waiting run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunWaiting })
	if got := e.steps(r[0]); got["wait_for_partner"] != "waiting" || got["notify_owner_matched"] != "" {
		t.Fatalf("steps = %v", got)
	}
	if r[0].Info.AtAction != "wait_for_partner" {
		t.Fatalf("a waiting run says where it waits: %q", r[0].Info.AtAction)
	}
	e.agent("someone else") // completes, but is not the one
	time.Sleep(200 * time.Millisecond)
	if r := e.runs(); r[0].Status != workflow.RunWaiting {
		t.Fatalf("the wrong event woke the run: %+v", r[0])
	}
	e.agent("partner")
	r = e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
	if n := e.notices(); len(n) != 1 || !strings.Contains(n[0], "Partner partner came") {
		t.Fatalf("notices = %q", n)
	}
	if got := e.steps(r[0]); got["wait_for_partner"] != "done" || r[0].Info.AtAction != "" {
		t.Fatalf("steps = %v, at %q", got, r[0].Info.AtAction)
	}
}

func TestWaitDoesNotMissAnEventThatCameBeforeItBegan(t *testing.T) {
	e := setup(t)
	e.on(e.save(`workflow: race
name: Race
events:
  agent_ended:
    type: agent.terminated
actions:
  run_slow_command:
    type: run_command
    after: events.agent_ended
    with:
      access: rw
      run: sleep 1
  wait_for_partner:
    type: wait
    after: actions.run_slow_command
    with:
      event: agent.completed
      where: incoming.agent.title == 'partner'
      timeout: 1h
`))
	one := e.agent("one")
	if _, err := e.s.Agents.Terminate(agent.ControlRequest{IdempotencyKey: "t", WorkspaceID: ws, AgentID: one.ID}); err != nil {
		t.Fatal(err)
	}
	e.until("the command running", func(r []workflow.Run) bool { return len(r) == 1 && e.steps(r[0])["run_slow_command"] == "running" })
	e.agent("partner") // completes while the action before the wait is still running
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
}

func TestWaitDelayAndTimeout(t *testing.T) {
	e := setup(t)
	e.on(e.save(`workflow: delays
name: Delays
events:
  agent_ended:
    type: agent.terminated
actions:
  wait_a_bit:
    type: wait
    after: events.agent_ended
    with: { delay: 1s }
  wait_for_nobody:
    type: wait
    after: actions.wait_a_bit
    with:
      event: agent.completed
      where: incoming.agent.title == 'nobody'
      timeout: 1s
  notify_owner_stopped:
    type: notify
    with:
      message: "Stopped: ${run.stopped_because}"
on_fail: actions.notify_owner_stopped
`))
	e.terminate(e.agent("one"))
	r := e.until("a failed run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunFailed })
	if !strings.Contains(r[0].Info.StoppedBecause, "actions.wait_for_nobody timed out after 1s") {
		t.Fatalf("because = %q", r[0].Info.StoppedBecause)
	}
	got := e.steps(r[0])
	if got["wait_a_bit"] != "done" || got["wait_for_nobody"] != "failed" || got["notify_owner_stopped"] != "done" {
		t.Fatalf("steps = %v", got)
	}
	e.flush()
	if n := e.notices(); len(n) != 1 || !strings.Contains(n[0], "Stopped: actions.wait_for_nobody timed out after 1s") {
		t.Fatalf("notices = %q", n)
	}
}

func TestWaitSurvivesARestart(t *testing.T) {
	e := setup(t)
	e.on(e.save(waitForPartner))
	e.terminate(e.agent("one"))
	e.until("a waiting run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunWaiting })
	e.s.Close()
	e.open()
	e.until("the run waiting again", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunWaiting })
	e.agent("partner")
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
}

func TestStopEndsAWaitingRun(t *testing.T) {
	e := setup(t)
	e.on(e.save(waitForPartner))
	e.terminate(e.agent("one"))
	r := e.until("a waiting run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunWaiting })
	if err := e.s.Workflows.Stop(ws, r[0].ID); err != nil {
		t.Fatal(err)
	}
	e.until("a stopped run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunStopped })
}
