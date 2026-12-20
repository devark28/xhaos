package run

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/imagefile"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/tool"
)

// An agent reads an image with read_file. The picture goes to the model the
// way an owner's attached image does: stored as an attachment (the log keeps
// its id, never its bytes) and sent as a file of the user message that carries
// the tool results, which every provider kind already takes (see
// userMessage). The tool result itself is a line of text about the image.

// readImage handles a read_file call that names an image. handled is false
// when the file is not an image: the call is an ordinary text read. When the
// model does not take images (see imagesOf), the image is still kept as an
// attachment, and the result says so and names it; no image is sent.
func (r *Runner) readImage(ws string, a agent.Agent, root string, call tool.Call) (out string, ref *attachment.Ref, handled bool, err error) {
	if r.Files == nil {
		return "", nil, false, nil // the text read refuses an image by name
	}
	img, ok, err := tool.ReadImage(root, call)
	if err != nil || !ok {
		return "", nil, ok, err
	}
	saved, err := r.Files.Save(ws, img.Name, img.Type, img.Data)
	if err != nil {
		return "", nil, true, fmt.Errorf("cannot keep %s for the model: %v", img.Name, err)
	}
	if why := r.imagesOf(ws, a).Why(); why != "" {
		return fmt.Sprintf("%s is an image (%s, %d×%d px), but this model can't see images (%s); the image is attachment %s. Do not guess what it shows: use another way to check it (for example read the text it came from), or ask the owner to look.",
			call.Summary, img.Type, img.FromWidth, img.FromHeight, why, saved.ID), nil, true, nil
	}
	return describe(img), &saved, true, nil
}

// imagesOf is the image setting of an agent's model; a model that has none
// (or a store that cannot be read) is on auto, which sends images.
func (r *Runner) imagesOf(ws string, a agent.Agent) provider.ModelImages {
	if r.providers == nil {
		return provider.ModelImages{Setting: provider.ImagesAuto}
	}
	m, err := r.providers.Images(ws, a.Provider, a.Model)
	if err != nil {
		slog.Warn("run: image setting unreadable", "agent", a.ID, "err", err)
	}
	return m
}

// learnNoImages records that the provider refused an image for the agent's
// model, and returns the reason the retry's notes give. On auto the refusal is
// remembered, so later images are not sent. An owner who set the model to yes
// is believed: nothing is recorded, and the images are left out of this turn
// only.
func (r *Runner) learnNoImages(ws string, a agent.Agent, m provider.ModelImages, refusal error) string {
	why := "this model does not take images (the provider refused one)"
	if m.Setting == provider.ImagesYes {
		slog.Warn("run: provider refused an image for a model set to accept them", "agent", a.ID, "provider", a.Provider, "model", a.Model, "err", refusal)
		return "the provider refused the image even though the model is set to accept images"
	}
	if err := r.providers.LearnNoImages(ws, a.Provider, a.Model); err != nil {
		slog.Error("run: cannot record that a model takes no images", "agent", a.ID, "err", err)
	}
	slog.Info("run: model takes no images", "agent", a.ID, "provider", a.Provider, "model", a.Model, "err", refusal)
	return why
}

// hasImages reports whether any message carries an image.
func hasImages(msgs []llm.Message) bool {
	for _, m := range msgs {
		for _, f := range m.Files {
			if strings.HasPrefix(f.Type, "image/") {
				return true
			}
		}
	}
	return false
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
// results, then the images the round's calls read. why is empty when images
// may be sent; otherwise (the model takes none) the images are left out and a
// note names each one's attachment.
func (r *Runner) toolMessage(ws, why string, m agent.MessageData) llm.Message {
	msg := llm.Message{Role: "user", Results: m.Results}
	if len(m.Attachments) == 0 {
		return msg
	}
	var notes []string
	for _, ref := range m.Attachments {
		if why != "" {
			notes = append(notes, skipped(ref.Name, ref.ID, why))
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

// skipped is the note that stands where an image is left out.
func skipped(name, id, why string) string {
	return fmt.Sprintf("(Image %s is not shown: this model can't see images (%s); the image is attachment %s.)", name, why, id)
}
