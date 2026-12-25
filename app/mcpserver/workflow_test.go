package mcpserver_test

import (
	"strings"
	"testing"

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
