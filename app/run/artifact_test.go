package run_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/provider"
)

// A read-only agent under manual review cannot write to the project, but it
// can hand the owner a report: the artifact tray is outside the workspace,
// so the call runs without waiting, and what it saved is there for the owner.
func TestReadOnlyAgentSavesAnArtifact(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "out.bin"), []byte{0, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	h := setupIn(t, root, toolModel([]llm.ToolCall{
		tc("w", "write_file", map[string]any{"path": "b.txt", "content": "x"}),
		tc("r", "artifact_write", map[string]any{"name": "report.md", "content": "# Findings\n"}),
		tc("f", "artifact_write", map[string]any{"path": "out.bin"}),
		tc("esc", "artifact_write", map[string]any{"path": "../../etc/passwd"}),
	}))
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}})
	ro := policy.Policy{Access: "ro", Review: "manual", Commit: "blocked"}
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "write the report", Provider: "f", Model: "m1", Policy: &ro})
	h.waitStatus(t, a.ID, agent.StatusComplete)
	calls := h.tools(t, a.ID)
	if calls["w"].State != agent.ToolDenied {
		t.Errorf("a project write by a read-only agent: %+v", calls["w"])
	}
	if calls["r"].State != agent.ToolDone || calls["f"].State != agent.ToolDone || calls["r"].By == "owner" {
		t.Errorf("artifact calls: %+v %+v", calls["r"], calls["f"])
	}
	if calls["esc"].State != agent.ToolFailed {
		t.Errorf("a file outside the project: %+v", calls["esc"])
	}
	if _, err := os.Stat(filepath.Join(root, "b.txt")); err == nil {
		t.Error("the project was written")
	}
	l, err := h.s.ArtifactFiles.List(ws, a.ID)
	if err != nil || len(l.Artifacts) != 2 {
		t.Fatalf("tray: %+v %v", l, err)
	}
	p, err := h.s.ArtifactFiles.ReadPage(ws, a.ID, l.Artifacts[1].ID, 0, 0)
	if err != nil || p.Content != "# Findings\n" {
		t.Errorf("report: %q %v", p.Content, err)
	}
	if got := h.lastReply(t); !strings.Contains(got, "Saved artifact") || !strings.Contains(got, "cannot find") {
		t.Errorf("model saw %q", got)
	}
}
