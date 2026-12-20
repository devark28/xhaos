package run_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/openai"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/sandbox"
)

// pngBytes is a w×h screenshot-like PNG: red left half, blue right half.
func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA{R: 255, A: 255}
			if x >= w/2 {
				c = color.NRGBA{B: 255, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// readsThenAnswers reads path with read_file, then answers.
func readsThenAnswers(path string) func(llm.Turn) (llm.Result, error) {
	return func(turn llm.Turn) (llm.Result, error) {
		if len(turn.Messages[len(turn.Messages)-1].Results) > 0 {
			return llm.Result{Text: "looked", StopReason: "end_turn"}, nil
		}
		return llm.Result{Calls: []llm.ToolCall{tc("r", "read_file", map[string]any{"path": path})}, StopReason: "tool_use"}, nil
	}
}

func fakeAgent(t *testing.T, h *harness) agent.Agent {
	t.Helper()
	if _, err := h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}}); err != nil {
		t.Fatal(err)
	}
	a, err := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "check the screenshot", Provider: "f", Model: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// A screenshot in the project reaches the next model call as an image of the
// tool-result message, shrunk, and its bytes stay out of the log.
func TestReadFileShowsAnImageToTheModel(t *testing.T) {
	root := t.TempDir()
	big := pngBytes(t, 3200, 1800)
	os.WriteFile(filepath.Join(root, "page.png"), big, 0o644)
	h := setupIn(t, root, readsThenAnswers("page.png"))
	a := fakeAgent(t, h)
	h.waitStatus(t, a.ID, agent.StatusComplete)

	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	if len(h.fake.turns) != 2 {
		t.Fatalf("model calls = %d", len(h.fake.turns))
	}
	last := h.fake.turns[1].Messages[len(h.fake.turns[1].Messages)-1]
	if len(last.Results) != 1 || last.Results[0].IsError || !strings.Contains(last.Results[0].Content, "page.png") || !strings.Contains(last.Results[0].Content, "1568×882") ||
		!strings.Contains(last.Results[0].Content, "shrunk") || !strings.Contains(last.Results[0].Content, "from 3200×1800") {
		t.Fatalf("result = %+v", last.Results)
	}
	if len(last.Files) != 1 || last.Files[0].Type != "image/png" || last.Files[0].Name != "page.png" {
		t.Fatalf("files = %+v", last.Files)
	}
	got, err := png.Decode(bytes.NewReader(last.Files[0].Data))
	if err != nil || got.Bounds().Dx() != 1568 || got.Bounds().Dy() != 882 {
		t.Fatalf("the model's image is not the shrunk PNG: %v", err)
	}
	if len(last.Files[0].Data) >= len(big) {
		t.Errorf("image was not made smaller: %d >= %d", len(last.Files[0].Data), len(big))
	}
	// The log keeps a reference, never the picture.
	history, _ := agent.NewStore(h.s.DB(), nil).Messages(ws, a.ID)
	for _, m := range history {
		raw, _ := json.Marshal(m)
		if strings.Contains(string(raw), base64.StdEncoding.EncodeToString(last.Files[0].Data)[:60]) {
			t.Fatalf("image bytes in the log: %s", raw[:200])
		}
		if m.From == agent.FromTool && (len(m.Attachments) != 1 || m.Attachments[0].Type != "image/png") {
			t.Fatalf("tool message attachments = %+v", m.Attachments)
		}
	}
	if tools := h.tools(t, a.ID); tools["r"].State != agent.ToolDone || !strings.Contains(tools["r"].Output, "page.png") {
		t.Fatalf("tool = %+v", tools["r"])
	}
}

// Screenshots live in $TMPDIR; the folder is read through its absolute path
// or $TMPDIR, and nothing else outside the project is.
func TestReadFileImageFromTmpAndOutside(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	root := t.TempDir()
	realRoot, _ := filepath.EvalSymlinks(root)
	tmp, err := sandbox.TempDir(realRoot)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(tmp, "shot.png"), pngBytes(t, 200, 100), 0o644)
	os.WriteFile(filepath.Join(tmp, "log.txt"), []byte("not an image"), 0o644)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "o.png"), pngBytes(t, 20, 10), 0o644)

	h := setupIn(t, root, func(turn llm.Turn) (llm.Result, error) {
		if len(turn.Messages[len(turn.Messages)-1].Results) > 0 {
			return llm.Result{Text: "done", StopReason: "end_turn"}, nil
		}
		return llm.Result{Calls: []llm.ToolCall{
			tc("abs", "read_file", map[string]any{"path": filepath.Join(tmp, "shot.png")}),
			tc("env", "read_file", map[string]any{"path": "$TMPDIR/shot.png"}),
			tc("txt", "read_file", map[string]any{"path": filepath.Join(tmp, "log.txt")}),
			tc("out", "read_file", map[string]any{"path": filepath.Join(outside, "o.png")}),
		}, StopReason: "tool_use"}, nil
	})
	a := fakeAgent(t, h)
	h.waitStatus(t, a.ID, agent.StatusComplete)
	tools := h.tools(t, a.ID)
	for _, id := range []string{"abs", "env"} {
		if tools[id].State != agent.ToolDone || !strings.Contains(tools[id].Output, "200×100") {
			t.Errorf("%s = %+v", id, tools[id])
		}
	}
	for _, id := range []string{"txt", "out"} {
		if tools[id].State != agent.ToolFailed || !strings.Contains(tools[id].Output, "outside") {
			t.Errorf("%s was not refused: %+v", id, tools[id])
		}
	}
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	last := h.fake.turns[1].Messages[len(h.fake.turns[1].Messages)-1]
	if len(last.Results) != 4 || len(last.Files) != 2 {
		t.Fatalf("results = %d, files = %d", len(last.Results), len(last.Files))
	}
}

// A text file is read as before.
func TestReadFileTextIsUnchanged(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("one\ntwo\n"), 0o644)
	h := setupIn(t, root, readsThenAnswers("a.txt"))
	a := fakeAgent(t, h)
	h.waitStatus(t, a.ID, agent.StatusComplete)
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	last := h.fake.turns[1].Messages[len(h.fake.turns[1].Messages)-1]
	if len(last.Files) != 0 || !strings.Contains(last.Results[0].Content, "2\ttwo") {
		t.Fatalf("last = %+v", last)
	}
}

// Later turns keep sending the image: it is part of the history.
func TestToolImageSurvivesLaterTurns(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "p.png"), pngBytes(t, 64, 64), 0o644)
	h := setupIn(t, root, func(turn llm.Turn) (llm.Result, error) {
		if len(turn.Messages[len(turn.Messages)-1].Results) == 0 && turn.Messages[len(turn.Messages)-1].Text == "check the screenshot" {
			return llm.Result{Calls: []llm.ToolCall{tc("r", "read_file", map[string]any{"path": "p.png"})}, StopReason: "tool_use"}, nil
		}
		return llm.Result{Text: "ok", StopReason: "end_turn"}, nil
	})
	a := fakeAgent(t, h)
	h.waitStatus(t, a.ID, agent.StatusComplete)
	if _, err := h.s.Agents.Message(agent.MessageRequest{IdempotencyKey: "m", WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: "and now?"}); err != nil {
		t.Fatal(err)
	}
	waitTurns(t, h, 3)
	h.fake.mu.Lock()
	third := h.fake.turns[2].Messages
	h.fake.mu.Unlock()
	var files int
	for _, m := range third {
		files += len(m.Files)
	}
	if files != 1 {
		t.Fatalf("the image was not replayed: %d files in %d messages", files, len(third))
	}
}

func waitTurns(t *testing.T, h *harness, n int) {
	t.Helper()
	for i := 0; i < 500; i++ {
		h.fake.mu.Lock()
		got := len(h.fake.turns)
		h.fake.mu.Unlock()
		if got >= n {
			return
		}
		sleepMs(10)
	}
	t.Fatalf("fewer than %d model calls", n)
}

// openaiRun runs an agent on an OpenAI-compatible endpoint (a fake server)
// that reads page.png and then answers; it returns the second request.
func openaiRun(t *testing.T, model string, png []byte) map[string]any {
	t.Helper()
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "page.png"), png, 0o644)
	var mu sync.Mutex
	var requests []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		if msgs, _ := body["messages"].([]any); len(msgs) > 0 && strings.Contains(fmt.Sprint(msgs[0]), "You name tasks") {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Check a screenshot\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		mu.Lock()
		requests = append(requests, body)
		n := len(requests)
		mu.Unlock()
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
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "local", Kind: "openai", BaseURL: srv.URL, Models: []string{model}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "check the screenshot", Provider: "local", Model: model}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		mu.Lock()
		n := len(requests)
		mu.Unlock()
		if n >= 2 {
			break
		}
		sleepMs(10)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) < 2 {
		t.Fatalf("model calls = %d", len(requests))
	}
	return requests[1]
}

// Through an OpenAI-compatible endpoint, a real PNG arrives as an image part
// that decodes to the shrunk picture.
func TestOpenAICompatibleGetsTheImage(t *testing.T) {
	req := openaiRun(t, "gpt-5", pngBytes(t, 2400, 1200))
	msgs := req["messages"].([]any)
	tool, user := msgs[len(msgs)-2].(map[string]any), msgs[len(msgs)-1].(map[string]any)
	if tool["role"] != "tool" || !strings.Contains(tool["content"].(string), "page.png") {
		t.Fatalf("tool message = %v", tool)
	}
	parts := user["content"].([]any)
	url := parts[len(parts)-1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(url, "data:image/png;base64,"))
	if err != nil {
		t.Fatalf("url = %.80s: %v", url, err)
	}
	got, err := png.Decode(bytes.NewReader(raw))
	if err != nil || got.Bounds().Dx() != 1568 || got.Bounds().Dy() != 784 {
		t.Fatalf("image on the wire: %v", err)
	}
}

// A model that cannot take images is told so in plain text; no image part and
// no bytes are sent.
func TestTextOnlyModelGetsAClearNoteNotBytes(t *testing.T) {
	req := openaiRun(t, "deepseek-chat", pngBytes(t, 100, 100))
	raw, _ := json.Marshal(req["messages"])
	s := string(raw)
	if strings.Contains(s, "image_url") || strings.Contains(s, "base64") || strings.Contains(s, "PNG") {
		t.Fatalf("an image or raw bytes were sent: %.300s", s)
	}
	if !strings.Contains(s, "deepseek-chat is a text-only model") || !strings.Contains(s, "cannot be shown to you") {
		t.Fatalf("no clear note: %.600s", s)
	}
}

func sleepMs(n int) { time.Sleep(time.Duration(n) * time.Millisecond) }
