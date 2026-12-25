package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/mcpserver"
	"github.com/devark28/xhaos/app/workflow"
)

const draftText = `workflow: draft-one
name: Draft one
events:
  agent_ended:
    type: agent.terminated
    concurrency: { key: "${event.agent.id}" }
actions:
  notify_owner:
    type: notify
    after: events.agent_ended
    with:
      message: "${event.agent.title} is gone."
`

// A model reads, checks and drafts workflows. It cannot switch one on.
func TestWorkflowToolsDraftButNeverEnable(t *testing.T) {
	e := setup(t, false, false)
	out, err := local(t, e, "workflow_check", map[string]any{"text": strings.Replace(draftText, "type: notify", "type: nope", 1)})
	if err != nil || out["ok"] != false {
		t.Fatalf("check of a bad text: %v %v", out, err)
	}
	if out, err = local(t, e, "workflow_check", map[string]any{"text": draftText}); err != nil || out["ok"] != true {
		t.Fatalf("check: %v %v", out, err)
	}
	if _, err := local(t, e, "workflow_save", map[string]any{"text": "workflow: x"}); err == nil {
		t.Fatal("saved a text the checker refuses")
	}
	if out, err = local(t, e, "workflow_save", map[string]any{"text": draftText}); err != nil || out["id"] != "draft-one" || out["enabled"] != false {
		t.Fatalf("save: %v %v", out, err)
	}
	// The owner switches it on on the page.
	items, _ := e.s.Workflows.Workflows(ws)
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	if _, err := e.s.Workflows.SetEnabled(workflow.EnableRequest{WorkspaceID: ws, ID: items[0].ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// A model saving the same id again replaces the text and switches it off.
	if out, err = local(t, e, "workflow_save", map[string]any{"text": strings.Replace(draftText, "Draft one", "Draft two", 1)}); err != nil || out["enabled"] != false {
		t.Fatalf("resave: %v %v", out, err)
	}
	got, err := local(t, e, "workflow_get", map[string]any{"id": "draft-one"})
	if err != nil || got["name"] != "Draft two" || got["enabled"] != false {
		t.Fatalf("get: %v %v", got, err)
	}
	if l, err := local(t, e, "workflow_list", map[string]any{}); err != nil || len(l["workflows"].([]any)) != 1 {
		t.Fatalf("list: %v %v", l, err)
	}
	if _, err := local(t, e, "workflow_get", map[string]any{"id": "nope"}); err == nil {
		t.Fatal("got a workflow that does not exist")
	}
	// Only the page's tools enable: nothing of that name is offered.
	for _, n := range e.s.MCPEndpoint.Local().Names() {
		if strings.HasPrefix(n, "workflow_") && n != "workflow_list" && n != "workflow_get" && n != "workflow_check" && n != "workflow_save" {
			t.Errorf("unexpected tool %s", n)
		}
	}
}

const onDeploy = `workflow: on-deploy
name: On deploy
events:
  deployed:
    type: custom.deploy_done
    where: event.data.env == 'prod'
actions:
  notify_owner:
    type: notify
    after: events.deployed
    with:
      message: "deployed ${event.data.env} by ${event.emitted_by}"
`

// event_emit starts the workflows listening for the name: a token's emit is
// `mcp`, the supervisor chat's is `agent` with its number.
func TestEventEmitToolStartsRuns(t *testing.T) {
	e := setup(t, true, false)
	it, err := e.s.Workflows.Save(workflow.SaveRequest{WorkspaceID: ws, Text: onDeploy})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Workflows.SetEnabled(workflow.EnableRequest{WorkspaceID: ws, ID: it.ID, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	cs := e.connect(t, e.token(t, "ci-bot", mcpserver.Scopes...))
	out := ok(t, cs, "event_emit", map[string]any{"name": "deploy_done", "data": map[string]any{"env": "prod"}})
	if runs, _ := out["runs"].([]any); len(runs) != 1 || out["eventId"] == "" || out["message"] != "logged, 1 run started" {
		t.Fatalf("emit: %v", out)
	}
	out = ok(t, cs, "event_emit", map[string]any{"name": "custom.deploy_done", "data": map[string]any{"env": "dev"}})
	if out["message"] != "logged, 0 runs started" {
		t.Fatalf("where: %v", out)
	}
	if text, isErr := call(t, cs, "event_emit", map[string]any{"name": "Bad Name"}); !isErr {
		t.Fatalf("a bad name: %s", text)
	}
	raw, _ := json.Marshal(map[string]any{"name": "deploy_done", "data": map[string]any{"env": "prod"}})
	if _, err := e.s.MCPEndpoint.Local().CallFor(context.Background(), ws, 7, "event_emit", raw); err != nil {
		t.Fatal(err)
	}
	var msgs []string
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end) && len(msgs) < 2; time.Sleep(20 * time.Millisecond) {
		runs, _ := e.s.Workflows.Runs(workflow.RunsRequest{WorkspaceID: ws})
		msgs = msgs[:0]
		for _, r := range runs {
			if r.Status == workflow.RunSucceeded {
				if v := r.Info.Cause.View; v["emitted_by"] != nil {
					msgs = append(msgs, v["emitted_by"].(string)+"/"+fmt.Sprint(v["emitter"]))
				}
			}
		}
	}
	sort.Strings(msgs)
	if len(msgs) != 2 || msgs[0] != "agent/map[agent:7]" || msgs[1] != "mcp/map[token:ci-bot]" {
		t.Fatalf("emitted_by = %v", msgs)
	}
	// Reading is not enough to emit.
	read := e.connect(t, e.token(t, "reader", mcpserver.ScopeRead))
	for _, n := range toolNames(t, read) {
		if n == "event_emit" {
			t.Error("the read scope has event_emit")
		}
	}
}
