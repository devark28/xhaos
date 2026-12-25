package workflow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

const inbox = `workflow: ci-inbox
name: CI inbox
events:
  ci_said:
    type: webhook.received
    name: ci
    where: event.body.status == 'passed'
actions:
  notify_owner:
    type: notify
    after: events.ci_said
    with: { message: "CI ${event.body.status} on ${event.body.pr} via ${event.workflow}" }
`

func (e *env) webhook(path, secret, body string) (int, map[string]any) {
	e.t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if secret != "" {
		r.Header.Set("Authorization", "Bearer "+secret)
	}
	e.s.WorkflowEngine.Webhooks().ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestWebhookStartsItsWorkflowWithItsOwnSecret(t *testing.T) {
	e := setup(t)
	it := e.on(e.save(inbox))
	other := e.on(e.save(strings.ReplaceAll(strings.Replace(inbox, "ci-inbox", "other-inbox", 1), "CI inbox", "Other inbox")))
	links, err := e.s.Workflows.Webhooks(ws, it.ID)
	if err != nil || len(links) != 1 || links[0].Name != "ci" || links[0].Made || links[0].Path != "/xhaos/webhook/"+ws+"/ci-inbox/ci" {
		t.Fatalf("links = %+v %v", links, err)
	}
	if _, err := e.s.Workflows.NewWebhookSecret(workflow.WebhookRequest{WorkspaceID: ws, ID: it.ID, Name: "not-there"}); err == nil {
		t.Fatal("a secret for an inbox the text does not have")
	}
	sec, err := e.s.Workflows.NewWebhookSecret(workflow.WebhookRequest{WorkspaceID: ws, ID: it.ID, Name: "ci"})
	if err != nil || !strings.HasPrefix(sec.Passphrase, "xhw_") || len(sec.Passphrase) < 30 {
		t.Fatalf("secret = %+v %v", sec, err)
	}
	if links, _ = e.s.Workflows.Webhooks(ws, it.ID); !links[0].Made {
		t.Fatal("the link says it has no secret")
	}
	// Only the hash is stored.
	var raw string
	e.s.DB().QueryRow(`SELECT pass_hash FROM workflow_webhooks`).Scan(&raw)
	if raw == "" || strings.Contains(raw, sec.Passphrase) {
		t.Fatalf("stored %q", raw)
	}
	// Refusals look alike.
	var bodies []string
	for _, c := range []struct{ path, secret string }{
		{sec.Path, ""}, {sec.Path, "xhw_wrong"}, {sec.Path + "x", sec.Passphrase},
		{"/xhaos/webhook/" + ws + "/other-inbox/ci", sec.Passphrase}, // the secret of another inbox
	} {
		code, out := e.webhook(c.path, c.secret, `{"status":"passed"}`)
		b, _ := json.Marshal(out)
		bodies = append(bodies, string(b))
		if code != http.StatusUnauthorized {
			t.Errorf("%s %q: %d", c.path, c.secret, code)
		}
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Errorf("answers differ: %v", bodies)
		}
	}
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("a refused webhook ran something: %+v", r)
	}
	code, out := e.webhook(sec.Path, sec.Passphrase, `{"status":"passed","pr":42}`)
	if code != http.StatusAccepted || len(out["runs"].([]any)) != 1 || out["message"] != "logged, 1 run started" {
		t.Fatalf("%d %v", code, out)
	}
	e.until("a finished run", func(r []workflow.Run) bool { return len(r) == 1 && r[0].Status == workflow.RunSucceeded })
	if n := e.notices(); len(n) != 1 || n[0] != "CI passed on 42 via ci-inbox" {
		t.Fatalf("notices = %q", n)
	}
	if len(e.runOf("other-inbox")) != 0 {
		t.Error("a webhook started a workflow that does not own the link")
	}
	// `where` keeps it away; it is still taken and logged.
	if code, out := e.webhook(sec.Path, sec.Passphrase, `{"status":"failed"}`); code != http.StatusAccepted || len(out["runs"].([]any)) != 0 {
		t.Errorf("failed: %d %v", code, out)
	}
	// Not JSON, too big, wrong method.
	if code, _ := e.webhook(sec.Path, sec.Passphrase, `nope`); code != http.StatusBadRequest {
		t.Errorf("not json: %d", code)
	}
	if code, _ := e.webhook(sec.Path, sec.Passphrase, `"`+strings.Repeat("a", workflow.MaxEmitBytes)+`"`); code != http.StatusRequestEntityTooLarge {
		t.Errorf("too big: %d", code)
	}
	w := httptest.NewRecorder()
	e.s.WorkflowEngine.Webhooks().ServeHTTP(w, httptest.NewRequest(http.MethodGet, sec.Path, nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
	// A new secret replaces the old one at once.
	sec2, _ := e.s.Workflows.NewWebhookSecret(workflow.WebhookRequest{WorkspaceID: ws, ID: it.ID, Name: "ci"})
	if code, _ := e.webhook(sec.Path, sec.Passphrase, `{}`); code != http.StatusUnauthorized {
		t.Errorf("the old secret: %d", code)
	}
	if code, _ := e.webhook(sec.Path, sec2.Passphrase, `{}`); code != http.StatusAccepted {
		t.Errorf("the new secret: %d", code)
	}
	// Dropping the link stops it too; deleting the workflow removes the secret.
	if err := e.s.Workflows.DropWebhook(workflow.WebhookRequest{WorkspaceID: ws, ID: it.ID, Name: "ci"}); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.webhook(sec.Path, sec2.Passphrase, `{}`); code != http.StatusUnauthorized {
		t.Errorf("a dropped link: %d", code)
	}
	_ = other
}

func TestWebhookWaitHearsOnlyItsOwnWorkflowsInbox(t *testing.T) {
	e := setup(t)
	wait := e.on(e.save(`workflow: wait-ci
name: Wait CI
events:
  agent_ended:
    type: agent.terminated
actions:
  wait_for_ci:
    type: wait
    after: events.agent_ended
    with:
      event: webhook.received
      name: ci
      timeout: 1h
  notify_owner:
    type: notify
    after: actions.wait_for_ci
    with: { message: "CI said ${actions.wait_for_ci.event.body.status}" }
`))
	other := e.on(e.save(strings.ReplaceAll(strings.Replace(inbox, "ci-inbox", "other-inbox", 1), "CI inbox", "Other inbox")))
	so, _ := e.s.Workflows.NewWebhookSecret(workflow.WebhookRequest{WorkspaceID: ws, ID: other.ID, Name: "ci"})
	sw, err := e.s.Workflows.NewWebhookSecret(workflow.WebhookRequest{WorkspaceID: ws, ID: wait.ID, Name: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	e.terminate(e.agent("one"))
	e.until("a waiting run", func(r []workflow.Run) bool {
		return len(e.runOf("wait-ci")) == 1 && e.runOf("wait-ci")[0].Status == workflow.RunWaiting
	})
	e.webhook(so.Path, so.Passphrase, `{"status":"passed"}`)
	time.Sleep(200 * time.Millisecond)
	if r := e.runOf("wait-ci")[0]; r.Status != workflow.RunWaiting {
		t.Fatalf("another workflow's inbox woke the wait: %+v", r)
	}
	e.webhook(sw.Path, sw.Passphrase, `{"status":"green"}`)
	e.until("a finished wait", func(r []workflow.Run) bool { return e.runOf("wait-ci")[0].Status == workflow.RunSucceeded })
}
