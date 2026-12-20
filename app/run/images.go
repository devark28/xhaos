package run

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/imagefile"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/tool"
)

// An agent reads an image with read_file. The picture goes to the model the
// way an owner's attached image does: stored as an attachment (the log keeps
// its id, never its bytes) and sent as a file of the user message that carries
// the tool results, which every provider kind already takes (see
// userMessage). The tool result itself is a line of text about the image.

// readImage handles a read_file call that names an image. handled is false
// when the file is not an image: the call is an ordinary text read. A model
// that cannot take images is told so in the result, and gets no image.
func (r *Runner) readImage(ws string, a agent.Agent, root string, call tool.Call) (out string, ref *attachment.Ref, handled bool, err error) {
	if r.Files == nil {
		return "", nil, false, nil // the text read refuses an image by name
	}
	img, ok, err := tool.ReadImage(root, call)
	if err != nil || !ok {
		return "", nil, ok, err
	}
	p, _, err := r.providers.Credentials(ws, a.Provider)
	if err != nil {
		return "", nil, true, fmt.Errorf("cannot tell whether %s takes images: %v", a.Model, err)
	}
	if ok, why := llm.ImageSupport(p.Kind, a.Model); !ok {
		return fmt.Sprintf("%s is an image (%s, %d×%d px), but %s, so it cannot be shown to you. Do not guess what it shows: use another way to check it (for example read the text it came from), or ask the owner to look.",
			call.Summary, img.Type, img.FromWidth, img.FromHeight, why), nil, true, nil
	}
	saved, err := r.Files.Save(ws, img.Name, img.Type, img.Data)
	if err != nil {
		return "", nil, true, fmt.Errorf("cannot keep %s for the model: %v", img.Name, err)
	}
	return describe(img), &saved, true, nil
}

// describe is the result text of an image that was sent: what it is, and
// what was done to it.
func describe(img imagefile.Image) string {
	kind := strings.ToUpper(strings.TrimPrefix(img.Type, "image/"))
	s := fmt.Sprintf("Image %s (%s, %d×%d px, %s) is attached to this message, after the tool results.", img.Name, kind, img.Width, img.Height, kb(len(img.Data)))
	if img.Changed {
		s += fmt.Sprintf(" It was shrunk to fit the limits (%s) from %d×%d px, %s.", imagefile.Limits(), img.FromWidth, img.FromHeight, kb(img.FromBytes))
	}
	return s
}

func kb(n int) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KB", max(1, n>>10))
}

// toolMessage is the user message that carries a round's tool results: the
// results, then the images the round's calls read. kind and model say what
// the next model takes; if it takes no images (the owner switched models), the
// images are left out and a note says so.
func (r *Runner) toolMessage(ws, kind, model string, m agent.MessageData) llm.Message {
	msg := llm.Message{Role: "user", Results: m.Results}
	if len(m.Attachments) == 0 {
		return msg
	}
	var notes []string
	for _, ref := range m.Attachments {
		if ok, why := llm.ImageSupport(kind, model); !ok {
			notes = append(notes, fmt.Sprintf("(Image %s from read_file is not shown: %s.)", ref.Name, why))
			continue
		}
		var f attachment.File
		var err error
		if r.Files != nil {
			f, err = r.Files.Load(ws, ref.ID)
		}
		if r.Files == nil || err != nil {
			slog.Warn("run: tool image unreadable", "attachment", ref.ID, "err", err)
			notes = append(notes, fmt.Sprintf("(Image %s from read_file could not be read any more.)", ref.Name))
			continue
		}
		msg.Files = append(msg.Files, llm.File{Name: f.Name, Type: f.Type, Data: f.Data})
	}
	msg.Text = strings.Join(notes, "\n")
	return msg
}
