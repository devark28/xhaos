package workflow_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/workflow"
)

// forwardA ends by emitting custom.fix_ready; forwardB starts on it.
const forwardA = `workflow: forward-a
name: Forward A
events:
  agent_ended:
    type: agent.terminated
actions:
  emit_fix_ready:
    type: event.emit
    after: events.agent_ended
    with:
      name: custom.fix_ready
      data: { branch: "${event.agent.title}", env: prod }
`

const forwardB = `workflow: forward-b
name: Forward B
events:
  fix_ready:
    type: custom.fix_ready
    where: event.data.env == 'prod'
actions:
  notify_owner:
    type: notify
    after: events.fix_ready
    with:
      message: "fix on ${event.data.branch} by ${event.emitted_by} (${event.emitter.workflow}, run ${event.emitter.run})"
`

func (e *env) runOf(slug string) []workflow.Run {
	var out []workflow.Run
	for _, r := range e.runs() {
		if r.Slug == slug {
			out = append(out, r)
		}
	}
	return out
}

// Workflow A's event.emit starts workflow B (docs 5.4).
func TestEmitActionStartsAnotherWorkflow(t *testing.T) {
	e := setup(t)
	e.on(e.save(forwardA))
	e.on(e.save(forwardB))
	e.terminate(e.agent("hotfix"))
	e.until("both runs finished", func(r []workflow.Run) bool {
		a, b := e.runOf("forward-a"), e.runOf("forward-b")
		return len(a) == 1 && len(b) == 1 && a[0].Status == workflow.RunSucceeded && b[0].Status == workflow.RunSucceeded
	})
	n := e.notices()
	if len(n) != 1 || n[0] != "fix on hotfix by workflow (forward-a, run "+itoa(e.runOf("forward-a")[0].ID)+")" {
		t.Fatalf("notices = %q", n)
	}
	b := e.runOf("forward-b")[0]
	// The agent's end is not a workflow start: A is depth 1, B (started by A's emit) depth 2.
	if b.Info.Depth != 2 || strings.Join(b.Info.Chain, ",") != "forward-a,forward-b" {
		t.Fatalf("B ran at depth %d, chain %v", b.Info.Depth, b.Info.Chain)
	}
	if b.Info.Cause == nil || b.Info.Cause.Kind != "custom.fix_ready" {
		t.Fatalf("cause = %+v", b.Info.Cause)
	}
	d, err := e.s.Workflows.RunDetail(ws, e.runOf("forward-a")[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range d.Steps {
		if s.Action == "emit_fix_ready" && !strings.Contains(s.Data.Note, "logged, 1 run started") {
			t.Errorf("A's step says %q", s.Data.Note)
		}
	}
	// The emit is in the event log whether or not the workspace keeps it.
	if got := e.s.HookEngine.EventsSince(ws, "custom.fix_ready", time.Now().Add(-time.Hour)); len(got) != 1 {
		t.Fatalf("event log: %+v", got)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestEmitWithNobodyListeningIsLogged(t *testing.T) {
	e := setup(t)
	e.on(e.save(forwardB))
	// where fails: the entry does not match
	res, err := e.s.Workflows.Fire(workflow.FireRequest{WorkspaceID: ws, Name: "fix_ready", Data: `{"env":"dev"}`})
	if err != nil || res.Message != "logged, 0 runs started" || len(res.Runs) != 0 || res.EventID == "" {
		t.Fatalf("%+v %v", res, err)
	}
	res, err = e.s.Workflows.Fire(workflow.FireRequest{WorkspaceID: ws, Name: "custom.nobody_home"})
	if err != nil || res.Message != "logged, 0 runs started" {
		t.Fatalf("%+v %v", res, err)
	}
	if got := e.s.HookEngine.EventsSince(ws, "custom.nobody_home", time.Now().Add(-time.Hour)); len(got) != 1 {
		t.Fatalf("event log: %+v", got)
	}
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("runs = %+v", r)
	}
}

func TestFireStartsRunsAsTheOwner(t *testing.T) {
	e := setup(t)
	e.on(e.save(strings.Replace(forwardB, "event.emitter.workflow, run ${event.emitter.run}", "x", 1)))
	res, err := e.s.Workflows.Fire(workflow.FireRequest{WorkspaceID: ws, Name: "custom.fix_ready", Data: `{"env":"prod","branch":"main"}`})
	if err != nil || len(res.Runs) != 1 || res.Message != "logged, 1 run started" {
		t.Fatalf("%+v %v", res, err)
	}
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
	if n := e.notices(); len(n) != 1 || !strings.HasPrefix(n[0], "fix on main by owner") {
		t.Fatalf("notices = %q", n)
	}
}

func TestEmitChecksTheNameAndThePayload(t *testing.T) {
	e := setup(t)
	for _, name := range []string{"", "Deploy-Done", "custom.9x", "custom.", strings.Repeat("a", 41), "agent.completed"} {
		if _, err := e.s.WorkflowEngine.EmitCustom(workflow.EmitRequest{WorkspaceID: ws, Name: name, By: workflow.Emitter{Kind: workflow.ByHTTP}}); !errors.Is(err, apperr.Invalid) {
			t.Errorf("%q: %v", name, err)
		}
	}
	big := map[string]string{"x": strings.Repeat("a", workflow.MaxEmitBytes)}
	if _, err := e.s.WorkflowEngine.EmitCustom(workflow.EmitRequest{WorkspaceID: ws, Name: "big", Data: big, By: workflow.Emitter{Kind: workflow.ByHTTP}}); !errors.Is(err, apperr.Invalid) || !strings.Contains(err.Error(), "16 KB") {
		t.Errorf("16 KB: %v", err)
	}
	// Just under the limit goes through.
	ok := map[string]string{"x": strings.Repeat("a", workflow.MaxEmitBytes-100)}
	if _, err := e.s.WorkflowEngine.EmitCustom(workflow.EmitRequest{WorkspaceID: ws, Name: "big", Data: ok, By: workflow.Emitter{Kind: workflow.ByHTTP}}); err != nil {
		t.Errorf("under the limit: %v", err)
	}
	if _, err := e.s.WorkflowEngine.EmitCustom(workflow.EmitRequest{WorkspaceID: ws, Name: "x", By: workflow.Emitter{}}); err == nil {
		t.Error("nobody emitted")
	}
}

func TestEmitIsLimitedPerNamePerMinute(t *testing.T) {
	e := setup(t)
	emit := func(name string) error {
		_, err := e.s.WorkflowEngine.EmitCustom(workflow.EmitRequest{WorkspaceID: ws, Name: name, By: workflow.Emitter{Kind: workflow.ByHTTP}})
		return err
	}
	for i := range workflow.MaxEmitsPerMinute {
		if err := emit("busy"); err != nil {
			t.Fatalf("emit %d: %v", i, err)
		}
	}
	err := emit("busy")
	if !errors.Is(err, workflow.ErrTooMany) {
		t.Fatalf("the 61st: %v", err)
	}
	if err := emit("another"); err != nil {
		t.Fatalf("another name: %v", err)
	}
}

// A workflow that emits the event it starts on is stopped by the loop guard.
func TestEmitLoopIsStoppedByTheDepthLimit(t *testing.T) {
	e := setup(t)
	e.on(e.save(`workflow: ping-pong
name: Ping pong
events:
  ping:
    type: custom.ping
actions:
  emit_ping:
    type: event.emit
    after: events.ping
    with: { name: custom.ping }
`))
	if _, err := e.s.Workflows.Fire(workflow.FireRequest{WorkspaceID: ws, Name: "ping"}); err != nil {
		t.Fatal(err)
	}
	e.until("a refused run", func(r []workflow.Run) bool {
		for _, x := range r {
			if x.Status == workflow.RunRefused {
				return true
			}
		}
		return false
	})
	e.flush()
	var refused, ok int
	for _, r := range e.runs() {
		switch r.Status {
		case workflow.RunRefused:
			refused++
			if !strings.Contains(r.Info.StoppedBecause, "limit depth") {
				t.Errorf("because = %q", r.Info.StoppedBecause)
			}
		case workflow.RunSucceeded:
			ok++
		}
	}
	if refused != 1 || ok < 1 {
		t.Fatalf("ok %d, refused %d: %+v", ok, refused, e.runs())
	}
}

func TestRunFinishedStartsAWorkflow(t *testing.T) {
	e := setup(t)
	e.on(e.save(`workflow: first
name: First
events:
  agent_ended:
    type: agent.terminated
actions:
  notify_owner:
    type: notify
    after: events.agent_ended
    with: { message: "first ran" }
`))
	e.on(e.save(`workflow: after-first
name: After first
events:
  first_done:
    type: workflow.run_finished
    workflow: first
    status: succeeded
actions:
  notify_owner:
    type: notify
    after: events.first_done
    with: { message: "${event.workflow} run ${event.run} ${event.status}" }
`))
	e.terminate(e.agent("one"))
	e.until("both", func(r []workflow.Run) bool {
		a := e.runOf("after-first")
		return len(a) == 1 && a[0].Status == workflow.RunSucceeded
	})
	first := e.runOf("first")[0]
	n := e.notices()
	if len(n) != 2 || n[1] != "first run "+itoa(first.ID)+" succeeded" {
		t.Fatalf("notices = %q", n)
	}
	if a := e.runOf("after-first")[0]; a.Info.Depth != 2 {
		t.Errorf("a run started by a run's end is one level deeper: depth %d", a.Info.Depth)
	}
	// It does not start on its own end, nor on a run of another workflow.
	if len(e.runOf("first")) != 1 {
		t.Errorf("first ran %d times", len(e.runOf("first")))
	}
}

func TestHTTPEmit(t *testing.T) {
	e := setup(t)
	e.on(e.save(forwardB))
	h := e.s.WorkflowEngine.CustomHandler(func(*http.Request) string { return ws })
	post := func(path, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	code, out := post(workflow.CustomPath+"fix_ready", `{"env":"prod","branch":"ci"}`)
	if code != http.StatusCreated || out["eventId"] == "" || len(out["runs"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
	if n := e.notices(); len(n) != 1 || !strings.HasPrefix(n[0], "fix on ci by http") {
		t.Fatalf("notices = %q", n)
	}
	if code, _ := post(workflow.CustomPath+"Bad-Name", `{}`); code != http.StatusBadRequest {
		t.Errorf("bad name: %d", code)
	}
	if code, _ := post(workflow.CustomPath+"x", `not json`); code != http.StatusBadRequest {
		t.Errorf("not json: %d", code)
	}
	if code, _ := post(workflow.CustomPath+"x", `"`+strings.Repeat("a", workflow.MaxEmitBytes)+`"`); code != http.StatusRequestEntityTooLarge {
		t.Errorf("too big: %d", code)
	}
	if code, out := post(workflow.CustomPath+"nobody", ``); code != http.StatusCreated || out["message"] != "logged, 0 runs started" {
		t.Errorf("empty body: %d %v", code, out)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, workflow.CustomPath+"x", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
	nobody := e.s.WorkflowEngine.CustomHandler(func(*http.Request) string { return "" })
	w = httptest.NewRecorder()
	nobody.ServeHTTP(w, httptest.NewRequest(http.MethodPost, workflow.CustomPath+"x", strings.NewReader(`{}`)))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("no session: %d", w.Code)
	}
	for range workflow.MaxEmitsPerMinute {
		post(workflow.CustomPath+"flood", `{}`)
	}
	if code, _ := post(workflow.CustomPath+"flood", `{}`); code != http.StatusTooManyRequests {
		t.Errorf("flood: %d", code)
	}
}

func TestCustomWaitIsOfferedTheEvent(t *testing.T) {
	e := setup(t)
	e.on(e.save(`workflow: wait-custom
name: Wait custom
events:
  agent_ended:
    type: agent.terminated
actions:
  wait_for_ok:
    type: wait
    after: events.agent_ended
    with:
      event: custom.all_clear
      where: incoming.data.ok == true
      timeout: 1h
  notify_owner:
    type: notify
    after: actions.wait_for_ok
    with: { message: "clear: ${actions.wait_for_ok.event.emitted_by}" }
`))
	e.terminate(e.agent("one"))
	e.until("a waiting run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunWaiting })
	e.s.Workflows.Fire(workflow.FireRequest{WorkspaceID: ws, Name: "all_clear", Data: `{"ok":false}`})
	time.Sleep(150 * time.Millisecond)
	if r := e.runs(); r[0].Status != workflow.RunWaiting {
		t.Fatalf("the wrong payload woke it: %+v", r[0])
	}
	e.s.Workflows.Fire(workflow.FireRequest{WorkspaceID: ws, Name: "all_clear", Data: `{"ok":true}`})
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
	if n := e.notices(); len(n) != 1 || n[0] != "clear: owner" {
		t.Fatalf("notices = %q", n)
	}
}

const byHand = `workflow: by-hand
name: By hand
events:
  pressed:
    type: manual.run
    where: event.data.env != 'skip'
actions:
  notify_owner:
    type: notify
    after: events.pressed
    with: { message: "run by ${event.by} for ${event.workflow}: ${event.data.env}" }
`

// The Run button starts one workflow, on its manual.run entry, and nobody else.
func TestRunButtonStartsOnlyThatWorkflow(t *testing.T) {
	e := setup(t)
	it := e.on(e.save(byHand))
	other := e.on(e.save(strings.ReplaceAll(strings.Replace(byHand, "by-hand", "by-hand-two", 1), "By hand", "By hand two")))
	res, err := e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: it.ID, Data: `{"env":"dev"}`})
	if err != nil || len(res.Runs) != 1 || res.Message != "logged, 1 run started" {
		t.Fatalf("run = %+v %v", res, err)
	}
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
	if r := e.runs()[0]; r.Slug != "by-hand" || r.Info.Cause == nil || r.Info.Cause.Kind != "manual.run" {
		t.Fatalf("run = %+v", r)
	}
	if n := e.notices(); len(n) != 1 || n[0] != "run by owner for by-hand: dev" {
		t.Fatalf("notices = %q", n)
	}
	// where filters it like any entry.
	if res, err = e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: it.ID, Data: `{"env":"skip"}`}); err != nil || len(res.Runs) != 0 {
		t.Fatalf("skipped run = %+v %v", res, err)
	}
	// An empty box is {}.
	if res, err = e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: other.ID}); err != nil || len(res.Runs) != 1 {
		t.Fatalf("other = %+v %v", res, err)
	}
	e.until("the other's run", func(r []workflow.Run) bool {
		return len(e.runOf("by-hand-two")) == 1 && e.runOf("by-hand-two")[0].Status == workflow.RunSucceeded
	})
	if got := len(e.runOf("by-hand")); got != 1 {
		t.Fatalf("by-hand ran %d times; the other's button must not start it", got)
	}
}

// A manual.run is not custom.<name>, and no emit of anything starts it.
func TestRunButtonIsNotBroadcast(t *testing.T) {
	e := setup(t)
	e.on(e.save(byHand))
	if _, err := e.s.Workflows.Fire(workflow.FireRequest{WorkspaceID: ws, Name: "manual.run"}); err == nil {
		t.Fatal("Fire took manual.run")
	}
	time.Sleep(200 * time.Millisecond)
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("runs = %+v", r)
	}
}

func TestRunButtonRefusals(t *testing.T) {
	e := setup(t)
	plain := e.on(e.save(forwardB))
	if _, err := e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: plain.ID}); err == nil || !strings.Contains(err.Error(), "no manual.run") || !errors.Is(err, apperr.Invalid) {
		t.Fatalf("no entry: %v", err)
	}
	off := e.save(byHand)
	if _, err := e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: off.ID}); err == nil || !strings.Contains(err.Error(), "switched off") {
		t.Fatalf("off: %v", err)
	}
	e.on(off)
	if _, err := e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: off.ID, Data: `{nope`}); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("bad box: %v", err)
	}
	if _, err := e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: off.ID, Data: `"` + strings.Repeat("a", workflow.MaxEmitBytes) + `"`}); err == nil || !strings.Contains(err.Error(), "16 KB") {
		t.Fatalf("big: %v", err)
	}
	if _, err := e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: 9999}); !errors.Is(err, apperr.NotFound) {
		t.Fatalf("no such workflow: %v", err)
	}
}

// A wait on manual.run hears only the Run button of its own workflow.
func TestRunButtonWaitHearsOnlyItsOwnWorkflow(t *testing.T) {
	e := setup(t)
	waiter := strings.Replace(`workflow: by-hand
name: Waiter
events:
  pressed:
    type: manual.run
actions:
  wait_for_press:
    type: wait
    after: events.pressed
    with: { event: manual.run, timeout: 1m }
  notify_owner:
    type: notify
    after: actions.wait_for_press
    with: { message: "second press heard" }
`, "by-hand", "waiter", 1)
	it := e.on(e.save(waiter))
	other := e.on(e.save(byHand))
	if _, err := e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: it.ID}); err != nil {
		t.Fatal(err)
	}
	e.until("a waiting run", func(r []workflow.Run) bool {
		return len(e.runOf("waiter")) == 1 && e.runOf("waiter")[0].Status == workflow.RunWaiting
	})
	if _, err := e.s.Workflows.Run(workflow.RunRequest{WorkspaceID: ws, ID: other.ID}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if r := e.runOf("waiter"); len(r) != 1 || r[0].Status != workflow.RunWaiting {
		t.Fatalf("the other workflow's button woke it: %+v", r)
	}
}
