package run

import (
	"fmt"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
)

func fileRefs(from, to int) []attachment.Ref {
	var refs []attachment.Ref
	for i := from; i < to; i++ {
		refs = append(refs, attachment.Ref{ID: fmt.Sprintf("id%03d", i), Name: fmt.Sprintf("f%03d.md", i), Type: "text/markdown"})
	}
	return refs
}

// Sixty files: the newest fifty are named, oldest first, then the count of
// the others.
func TestAttachmentLineNamesTheNewestFifty(t *testing.T) {
	var msgs []agent.MessageData
	for _, r := range fileRefs(0, 60) {
		msgs = append(msgs, agent.MessageData{From: agent.FromOwner, Attachments: []attachment.Ref{r}})
	}
	line := attachmentLine(msgs)
	if n := strings.Count(line, "(id"); n != 50 {
		t.Fatalf("%d files named, want 50: %s", n, line)
	}
	if strings.Contains(line, "(id009)") || !strings.Contains(line, "(id010)") || !strings.Contains(line, "(id059)") {
		t.Fatalf("not the newest fifty: %s", line)
	}
	if strings.Index(line, "(id010)") > strings.Index(line, "(id059)") {
		t.Fatalf("not oldest first: %s", line)
	}
	if !strings.HasSuffix(line, "; … and 10 older: ask the owner") {
		t.Fatalf("no count of the older files: %s", line)
	}
	if strings.Contains(attachmentLine(msgs[10:]), "older") {
		t.Fatal("exactly fifty files got an older-files note")
	}
}

// A file sent again counts once, as its newest send; images and PDFs get
// their own short note and no tool-reading claim.
func TestAttachmentLineCountsEachFileOnce(t *testing.T) {
	a, b := fileRefs(0, 1)[0], fileRefs(1, 2)[0]
	pic := attachment.Ref{ID: "pic", Name: "shot\n.png", Type: "image/png"}
	pdf := attachment.Ref{ID: "pdf", Name: "spec.pdf", Type: "application/pdf"}
	msgs := []agent.MessageData{
		{From: agent.FromOwner, Attachments: []attachment.Ref{a, pic}},
		{From: agent.FromOwner, Attachments: []attachment.Ref{b, a, pic, pdf}},
	}
	line := attachmentLine(msgs)
	if strings.Count(line, "(id000)") != 1 || strings.Count(line, "(id001)") != 1 || strings.Count(line, "(pic)") != 1 {
		t.Fatalf("a file was listed twice: %s", line)
	}
	read, shown, ok := strings.Cut(line, shownMark)
	if !ok || strings.Contains(read, "pic") || strings.Contains(read, "pdf") || !strings.Contains(shown, "shot .png (pic)") || !strings.Contains(shown, "spec.pdf (pdf)") {
		t.Fatalf("images and PDFs not in their own note: %s", line)
	}
	if attachmentLine(nil) != "" || attachmentLine([]agent.MessageData{{From: agent.FromOwner, Attachments: []attachment.Ref{{Name: "no id"}}}}) != "" {
		t.Fatal("a line was made with no files")
	}
}

// Each compaction drops the previous line and writes it again from the log,
// so the summary does not grow while the files stay the same, and an older
// line is never counted as a file.
func TestAttachmentLineDoesNotGrowAcrossCompactions(t *testing.T) {
	files := fileRefs(0, 60)
	pic := attachment.Ref{ID: "pic", Name: "shot.png", Type: "image/png"}
	msgs := []agent.MessageData{{From: agent.FromOwner, Attachments: append(files, pic)}}
	summary := ""
	var sizes []int
	for i := 0; i < 4; i++ {
		// The summarizer is given the previous summary without its lines
		// and returns its own words, with no ids.
		text := "Work goes on."
		if summary != "" && stripAttachmentLine(summary) != text {
			t.Fatalf("the summarizer would see %q", stripAttachmentLine(summary))
		}
		summary = text + attachmentLine(msgs)
		sizes = append(sizes, len(summary))
		msgs = append(msgs, agent.MessageData{From: agent.FromOwner, Body: "more"})
	}
	for _, n := range sizes {
		if n != sizes[0] {
			t.Fatalf("the summary grew: %v", sizes)
		}
	}
	if strings.Count(summary, "older: ask the owner") != 1 || strings.Count(summary, shownMark) != 1 {
		t.Fatalf("lines repeated: %s", summary)
	}
	// Fed back in, both lines come off and nothing else does.
	if got := stripAttachmentLine(summary); got != "Work goes on." {
		t.Fatalf("strip left %q", got)
	}
}
