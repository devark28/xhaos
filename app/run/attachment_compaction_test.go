package run

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/btw"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/workspace"
)

type attachmentSummarizer struct{ turns []llm.Turn }

func (*attachmentSummarizer) Kind() string { return "fake" }
func (*attachmentSummarizer) Models(context.Context, llm.Credentials) ([]string, error) {
	return []string{"fake"}, nil
}
func (s *attachmentSummarizer) Stream(_ context.Context, _ llm.Credentials, turn llm.Turn, _ func(string)) (llm.Result, error) {
	s.turns = append(s.turns, turn)
	// Deliberately drop every id. Preservation must not depend on the model.
	return llm.Result{Text: "Continue the original task.", StopReason: "end_turn"}, nil
}

func TestAttachmentIDsSurviveRepeatedCompaction(t *testing.T) {
	const ws = workspace.DefaultID
	const listPrefix = "Attachments you can still read with read_attachment: "
	r, agents, _ := attachmentTestRunner(t)
	var refs []attachment.Ref
	var ids []string
	for _, file := range []struct{ name, typ, data string }{
		{"brief.txt", "text/plain", "1. Keep the brief.\n19. Ship the result."},
		{"shot.png", "image/png", "fake image"},
		{"spec.pdf", "application/pdf", "fake pdf"},
	} {
		ref, err := r.Files.Save(ws, file.name, file.typ, []byte(file.data))
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
		ids = append(ids, ref.ID)
	}
	a, err := agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "Follow this brief", Attachments: ids})
	if err != nil {
		t.Fatal(err)
	}
	adapter := &attachmentSummarizer{}
	for _, body := range []string{"second", "third"} {
		if err := r.agents.Append(ws, a.ID, agent.MessageData{From: agent.FromOwner, Body: body}); err != nil {
			t.Fatal(err)
		}
		history, err := r.agents.Messages(ws, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.compact(context.Background(), ws, a, adapter, llm.Credentials{}, "fake", 10000, Conversation(history), latestCompaction(history)); err != nil {
			t.Fatal(err)
		}
		history, err = r.agents.Messages(ws, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		text := latestCompaction(history).Body
		_, list, ok := strings.Cut(text, listPrefix)
		if !ok {
			t.Fatalf("summary has no attachment list: %s", text)
		}
		_, after, _ := strings.Cut(list, ", id ")
		id, _, _ := strings.Cut(after, ")")
		if id != refs[0].ID {
			t.Fatalf("list id = %q, want %q", id, refs[0].ID)
		}
		input, err := json.Marshal(attachInput{ID: id})
		if err != nil {
			t.Fatal(err)
		}
		tool := attachTools{r: r}
		call, err := tool.Prepare(ws, a, llm.ToolCall{ID: body, Name: readAttachment, Input: input})
		if err != nil {
			t.Fatal(err)
		}
		if out, err := tool.Execute(context.Background(), ws, a, call); err != nil || !strings.Contains(out, "19. Ship the result.") {
			t.Fatalf("read from %s summary = %q, %v", body, out, err)
		}
		for _, ref := range refs[1:] {
			want := fmt.Sprintf("%s (%s, id %s) [shown earlier; no longer visible; read_attachment cannot read this format]", ref.Name, ref.Type, ref.ID)
			if !strings.Contains(text, want) {
				t.Errorf("lost visual attachment warning: %s", text)
			}
		}
	}
	if len(adapter.turns) != 2 {
		t.Fatalf("got %d summary requests, want 2", len(adapter.turns))
	}
	if !strings.Contains(adapter.turns[0].System, "Keep attachment ids verbatim") {
		t.Fatal("summarizer was not told to keep ids")
	}
	for _, ref := range refs {
		want := fmt.Sprintf("(attached %s, %s, id %s)", ref.Name, ref.Type, ref.ID)
		if !strings.Contains(adapter.turns[0].Messages[0].Text, want) {
			t.Errorf("first summarizer input lacks %s", want)
		}
	}
	if !strings.Contains(adapter.turns[1].Messages[0].Text, listPrefix) {
		t.Fatal("the next compaction did not receive the attachment list")
	}
}

func TestBtwPreservesAttachmentIDsAfterLongAndEmptyBodies(t *testing.T) {
	snap := agent.Snapshot{Agents: []agent.Agent{{ID: 1, Title: "Task"}}}
	for i, body := range []string{strings.Repeat("long ", 200), ""} {
		data, err := json.Marshal(agent.MessageData{From: agent.FromOwner, Body: body, Attachments: []attachment.Ref{{ID: fmt.Sprintf("file-%d", i), Name: "brief.txt", Type: "text/plain"}}})
		if err != nil {
			t.Fatal(err)
		}
		snap.Transcript = append(snap.Transcript, eventlog.Event{AgentID: 1, Kind: agent.EventMessage, Data: data})
	}
	digest := btw.Digest(snap)
	for i := 0; i < 2; i++ {
		if !strings.Contains(digest, fmt.Sprintf("[attached brief.txt, text/plain, id file-%d]", i)) {
			t.Fatalf("digest lost attachment id: %s", digest)
		}
	}
}
