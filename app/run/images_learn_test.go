package run_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/openai"
	"github.com/devark28/xhaos/app/provider"
)

// A provider does not say which models take images: the first image is sent,
// and a refusal is learned.

const deepseekRefusal = "Failed to deserialize the JSON body into the target type: messages[2]: unknown variant `image_url`, expected `text` at line 1 column 747937"

// imageModel is a scripted model that reads page.png on every prompt and
// answers; it refuses any request carrying an image while refuses is set.
type imageModel struct {
	mu      sync.Mutex
	refuses bool
	reason  string // the refusal's words
	sent    int    // requests that carried an image
	refused int    // of those, the refused ones
}

func (m *imageModel) reply(turn llm.Turn) (llm.Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	last := turn.Messages[len(turn.Messages)-1]
	if len(last.Files) > 0 {
		m.sent++
		if m.refuses {
			m.refused++
			return llm.Result{}, fmt.Errorf("400 Bad Request: %s", m.reason)
		}
	}
	if len(last.Results) > 0 {
		return llm.Result{Text: "looked", StopReason: "end_turn"}, nil
	}
	return llm.Result{Calls: []llm.ToolCall{tc(fmt.Sprintf("r%d", len(turn.Messages)), "read_file", map[string]any{"path": "page.png"})}, StopReason: "tool_use"}, nil
}

func (m *imageModel) counts() (sent, refused int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sent, m.refused
}

// imagesOf is the model's image state as the Settings page reads it.
func imagesOf(t *testing.T, h *harness) provider.ModelImages {
	t.Helper()
	ps, err := h.s.Providers.Providers(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.ID == "f" {
			if m, ok := p.Images["m1"]; ok {
				return m
			}
		}
	}
	return provider.ModelImages{Setting: provider.ImagesAuto}
}

func imageAgent(t *testing.T, refuses bool) (*harness, *imageModel, agent.Agent) {
	t.Helper()
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "page.png"), pngBytes(t, 64, 64), 0o644)
	m := &imageModel{refuses: refuses, reason: deepseekRefusal}
	h := setupIn(t, root, m.reply)
	return h, m, fakeAgent(t, h)
}

// askAgain gives a finished agent another prompt and waits for its answer.
func askAgain(t *testing.T, h *harness, a agent.Agent, key string, wantTurns int) {
	t.Helper()
	if _, err := h.s.Agents.Message(agent.MessageRequest{IdempotencyKey: key, WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: "again"}); err != nil {
		t.Fatal(err)
	}
	waitTurns(t, h, wantTurns)
	h.waitStatus(t, a.ID, agent.StatusComplete)
}

// The refusal is learned once, the same turn is asked again without the
// image, and later images to that model are not tried.
func TestRefusalIsLearnedOnceAndTheTurnRetriedWithoutTheImage(t *testing.T) {
	h, m, a := imageAgent(t, true)
	h.waitStatus(t, a.ID, agent.StatusComplete) // it answered: it was not stuck

	// read_file, the refused request with the image, then the same turn again.
	h.fake.mu.Lock()
	if len(h.fake.turns) != 3 {
		t.Fatalf("model calls = %d, want 3", len(h.fake.turns))
	}
	refused, retried := h.fake.turns[1], h.fake.turns[2]
	h.fake.mu.Unlock()
	if got := refused.Messages[len(refused.Messages)-1]; len(got.Files) != 1 {
		t.Fatalf("the second call did not carry the image: %+v", got)
	}
	last := retried.Messages[len(retried.Messages)-1]
	if len(last.Files) != 0 || len(last.Results) != 1 {
		t.Fatalf("the retry still carries an image, or lost the result: %+v", last)
	}
	if !strings.Contains(last.Text, "can't see images") || !strings.Contains(last.Text, "is attachment ") || strings.Contains(last.Text, "base64") {
		t.Fatalf("the retry's note = %q", last.Text)
	}
	got := imagesOf(t, h)
	if got.Learned != "no" || got.Setting != provider.ImagesAuto || got.LearnedAt.IsZero() {
		t.Fatalf("learned = %+v", got)
	}
	if h.lastReply(t) != "looked" {
		t.Fatalf("reply = %q", h.lastReply(t))
	}

	// A later image read goes straight to the note: no request carries an image.
	askAgain(t, h, a, "m1", 5)
	if sent, refusedN := m.counts(); sent != 1 || refusedN != 1 {
		t.Fatalf("images sent = %d, refused = %d; the refusal was not remembered", sent, refusedN)
	}
	var note string
	for id, tl := range h.tools(t, a.ID) {
		if id != "r1" && strings.Contains(tl.Output, "can't see images") {
			note = tl.Output
		}
	}
	if !strings.Contains(note, "the image is attachment ") {
		t.Fatalf("the second read's result is not the note: %v", h.tools(t, a.ID))
	}
	// The picture is kept, so the id in the note is real.
	var id string
	if _, err := fmt.Sscanf(note[strings.Index(note, "attachment ")+len("attachment "):], "%s", &id); err != nil || id == "" {
		t.Fatalf("no id in %q", note)
	}
}

// The wordings other providers use are learned the same way.
func TestOtherRefusalWordingsAreLearned(t *testing.T) {
	for _, reason := range []string{
		"404 Not Found: No endpoints found that support image input",
		`Invalid content type. image_url is only supported by certain models.`,
	} {
		h, m, a := imageAgent(t, true)
		m.reason = reason
		h.waitStatus(t, a.ID, agent.StatusComplete)
		if imagesOf(t, h).Learned != "no" {
			t.Errorf("%q was not learned", reason)
		}
	}
}

// An error about the picture, not the model, is no refusal: nothing is
// learned and the failure is shown.
func TestAnErrorAboutThePictureIsNotLearned(t *testing.T) {
	h, m, a := imageAgent(t, true)
	m.reason = "Could not process image"
	h.waitStatus(t, a.ID, agent.StatusAttention)
	if got := imagesOf(t, h); got.Learned != "" {
		t.Fatalf("learned from an unrelated error: %+v", got)
	}
	if sent, refused := m.counts(); sent != 1 || refused != 1 {
		t.Fatalf("sent = %d, refused = %d: the call was retried", sent, refused)
	}
}

// "no" never sends an image, and never tries.
func TestSettingNoNeverSendsAnImage(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "page.png"), pngBytes(t, 64, 64), 0o644)
	m := &imageModel{}
	h := setupIn(t, root, m.reply)
	if _, err := h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Providers.SetImages(ws, "f", "m1", provider.ImagesNo); err != nil {
		t.Fatal(err)
	}
	a := fakeAgent(t, h)
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if sent, _ := m.counts(); sent != 0 {
		t.Fatalf("%d requests carried an image", sent)
	}
	if got := imagesOf(t, h); got.Learned != "" {
		t.Fatalf("learned = %+v", got)
	}
	var out string
	for _, tl := range h.tools(t, a.ID) {
		out = tl.Output
	}
	if !strings.Contains(out, "the owner set this model to not take images") || !strings.Contains(out, "attachment ") {
		t.Fatalf("result = %q", out)
	}
}

// "yes" wins over what was learned: the image is sent again.
func TestSettingYesOverridesWhatWasLearned(t *testing.T) {
	h, m, a := imageAgent(t, true)
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if imagesOf(t, h).Learned != "no" {
		t.Fatal("not learned")
	}
	if _, err := h.s.Providers.SetImages(ws, "f", "m1", provider.ImagesYes); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.refuses = false // the provider takes images now
	m.mu.Unlock()
	askAgain(t, h, a, "m1", 5)
	if sent, _ := m.counts(); sent != 2 {
		t.Fatalf("images sent = %d, want 2 (the second read sent one again)", sent)
	}
	if got := imagesOf(t, h); got.Setting != provider.ImagesYes || got.Learned != "no" {
		t.Fatalf("state = %+v (the memory is kept, the setting wins)", got)
	}
}

// "yes" is believed even when the provider refuses: the turn goes on without
// the image, and nothing is learned.
func TestSettingYesIsNotOverwrittenByARefusal(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "page.png"), pngBytes(t, 64, 64), 0o644)
	m := &imageModel{refuses: true, reason: deepseekRefusal}
	h := setupIn(t, root, m.reply)
	if _, err := h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Providers.SetImages(ws, "f", "m1", provider.ImagesYes); err != nil {
		t.Fatal(err)
	}
	a := fakeAgent(t, h)
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if got := imagesOf(t, h); got.Setting != provider.ImagesYes || got.Learned != "" {
		t.Fatalf("state = %+v", got)
	}
}

// Reset forgets the lesson: the next image is tried again.
func TestResetTriesImagesAgain(t *testing.T) {
	h, m, a := imageAgent(t, true)
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if _, err := h.s.Providers.ResetImages(ws, "f", "m1"); err != nil {
		t.Fatal(err)
	}
	if got := imagesOf(t, h); got.Learned != "" || got.Setting != provider.ImagesAuto {
		t.Fatalf("after reset = %+v", got)
	}
	m.mu.Lock()
	m.refuses = false
	m.mu.Unlock()
	askAgain(t, h, a, "m1", 5)
	if sent, _ := m.counts(); sent != 2 {
		t.Fatalf("images sent = %d, want 2: the image was not tried again", sent)
	}
	if got := imagesOf(t, h); got.Learned != "" {
		t.Fatalf("learned again from a success: %+v", got)
	}
}

// An image the owner attaches is held to the same lesson.
func TestOwnerAttachmentGetsTheNoteForAModelThatTakesNoImages(t *testing.T) {
	root := t.TempDir()
	var mu sync.Mutex
	var seen []llm.Message
	h := setupIn(t, root, func(turn llm.Turn) (llm.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, turn.Messages...)
		return llm.Result{Text: "ok", StopReason: "end_turn"}, nil
	})
	if _, err := h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Providers.SetImages(ws, "f", "m1", provider.ImagesNo); err != nil {
		t.Fatal(err)
	}
	ref, err := h.s.Files.Upload(attachment.UploadRequest{WorkspaceID: ws, Name: "shot.png", Type: "image/png", Data: pngBytes(t, 32, 32)})
	if err != nil {
		t.Fatal(err)
	}
	a, err := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "look", Provider: "f", Model: "m1", Attachments: []string{ref.ID}})
	if err != nil {
		t.Fatal(err)
	}
	h.waitStatus(t, a.ID, agent.StatusComplete)
	mu.Lock()
	defer mu.Unlock()
	for _, m := range seen {
		if len(m.Files) > 0 {
			t.Fatalf("an image was sent: %+v", m)
		}
	}
	if len(seen) == 0 || !strings.Contains(seen[0].Text, "attachment "+ref.ID) {
		t.Fatalf("no note naming the attachment: %+v", seen)
	}
}

// Over a real OpenAI-compatible HTTP endpoint that answers like DeepSeek: the
// 400 passes through the adapter, is recognised, and the turn is retried.
func TestDeepSeekStyle400OverHTTPIsLearned(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "page.png"), pngBytes(t, 40, 40), 0o644)
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(strings.Builder)
		b := make([]byte, 1<<16)
		for {
			n, err := r.Body.Read(b)
			buf.Write(b[:n])
			if err != nil {
				break
			}
		}
		body := buf.String()
		if strings.Contains(body, "You name tasks") {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Check a screenshot\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		mu.Lock()
		bodies = append(bodies, body)
		n := len(bodies)
		mu.Unlock()
		if strings.Contains(body, "image_url") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"Failed to deserialize the JSON body into the target type: messages[2]: unknown variant `+"`image_url`"+`, expected `+"`text`"+` at line 1 column 747937","type":"invalid_request_error","param":null,"code":"invalid_request_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"page.png\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"looked\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	s, err := backend.Open(filepath.Join(t.TempDir(), "x.db"), backend.Options{Root: root, Adapters: []llm.Adapter{openai.Adapter{}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "ds", Kind: "openai", BaseURL: srv.URL, Models: []string{"deepseek-chat"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "check the screenshot", Provider: "ds", Model: "deepseek-chat"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 800; i++ {
		mu.Lock()
		n := len(bodies)
		mu.Unlock()
		ps, _ := s.Providers.Providers(ws)
		if n >= 3 && len(ps) == 1 && ps[0].Images["deepseek-chat"].Learned == "no" {
			break
		}
		sleepMs(10)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 3 {
		t.Fatalf("requests = %d, want 3 (read, refused, retried)", len(bodies))
	}
	if !strings.Contains(bodies[1], "image_url") || strings.Contains(bodies[2], "image_url") || strings.Contains(bodies[2], "base64") {
		t.Fatal("the retry still carries the image, or the refused one had none")
	}
	if !strings.Contains(bodies[2], "can't see images") {
		t.Fatalf("no note in the retry: %.400s", bodies[2])
	}
	ps, _ := s.Providers.Providers(ws)
	if ps[0].Images["deepseek-chat"].Learned != "no" {
		t.Fatalf("not learned: %+v", ps[0].Images)
	}
}
