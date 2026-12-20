package run_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/provider"
)

var idInText = regexp.MustCompile(`\(([0-9a-f]{32})\)`)

// After a compaction the agent still has the id of a file sent earlier, even
// when the summary does not mention it, and reads the file with it.
func TestCompactionKeepsAttachmentIDs(t *testing.T) {
	var summaries []string
	h := setup(t, func(turn llm.Turn) (llm.Result, error) {
		if strings.HasPrefix(turn.System, "You compact") {
			summaries = append(summaries, turn.Messages[0].Text)
			return llm.Result{Text: fmt.Sprintf("SUMMARY %d", len(summaries)), StopReason: "end_turn"}, nil
		}
		last := turn.Messages[len(turn.Messages)-1]
		if last.Text == "reread" {
			m := idInText.FindStringSubmatch(turn.Messages[0].Text)
			if m == nil {
				return llm.Result{Text: "no id after compaction", StopReason: "end_turn"}, nil
			}
			return llm.Result{Calls: []llm.ToolCall{tc("r", "read_attachment", map[string]any{"id": m[1]})}, StopReason: "tool_use"}, nil
		}
		if len(last.Results) > 0 {
			return llm.Result{Text: "read it", StopReason: "end_turn", InputTokens: 10}, nil
		}
		return llm.Result{Text: "re: " + last.Text, StopReason: "end_turn", InputTokens: 900}, nil
	})
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}, ContextTokens: 1000})
	brief, err := h.s.Files.Upload(attachment.UploadRequest{WorkspaceID: ws, Name: "brief.md", Type: "text/markdown", Data: []byte("THE BRIEF: build it")})
	if err != nil {
		t.Fatal(err)
	}
	pic, _ := h.s.Files.Upload(attachment.UploadRequest{WorkspaceID: ws, Name: "shot.png", Type: "image/png", Data: []byte("png")})
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "first", Provider: "f", Model: "m1", Attachments: []string{brief.ID}})
	h.waitStatus(t, a.ID, agent.StatusComplete)
	send := func(key, body string, files ...string) {
		h.mu.Lock()
		h.events = nil
		h.mu.Unlock()
		h.s.Agents.Message(agent.MessageRequest{IdempotencyKey: key, WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: body, Attachments: files})
		h.waitStatus(t, a.ID, agent.StatusComplete)
	}
	send("m2", "second", pic.ID) // compacts
	if len(summaries) != 1 || !strings.Contains(summaries[0], fmt.Sprintf("(attached brief.md, text/markdown, id %s)", brief.ID)) {
		t.Fatalf("summarizer input lacks the attachment id: %q", summaries)
	}
	h.fake.mu.Lock()
	intro := h.fake.turns[len(h.fake.turns)-1].Messages[0].Text
	h.fake.mu.Unlock()
	if !strings.Contains(intro, "SUMMARY 1") || !strings.Contains(intro, "brief.md ("+brief.ID+")") {
		t.Fatalf("model saw %q", intro)
	}
	h.fake.mu.Lock()
	told := false
	for _, turn := range h.fake.turns {
		if strings.HasPrefix(turn.System, "You compact") && strings.Contains(turn.System, "attachment's name and id") {
			told = true
		}
	}
	h.fake.mu.Unlock()
	if !told {
		t.Fatal("the summarizer was not told to keep attachment ids")
	}
	// The line is not summarized again, nor repeated, by the next compaction.
	send("m3", "third")
	if len(summaries) != 2 || strings.Contains(summaries[1], "read with read_attachment") {
		t.Fatalf("second summary input = %q", summaries[1:])
	}
	h.fake.mu.Lock()
	intro = h.fake.turns[len(h.fake.turns)-1].Messages[0].Text
	h.fake.mu.Unlock()
	readable, shown, _ := strings.Cut(intro, "Images and PDFs shown earlier")
	if strings.Count(intro, brief.ID) != 1 || strings.Count(intro, pic.ID) != 1 || strings.Contains(readable, pic.ID) || !strings.Contains(shown, pic.ID) { // images have their own note
		t.Fatalf("after the second compaction: %q", intro)
	}
	send("m4", "reread")
	if out := h.tools(t, a.ID)["r"].Output; !strings.Contains(out, "THE BRIEF: build it") {
		t.Fatalf("read_attachment by the id shown after compaction = %q", out)
	}
}
