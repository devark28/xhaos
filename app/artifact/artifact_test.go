package artifact

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/tool"
	"github.com/devark28/xhaos/app/workspace"
)

const ws = workspace.DefaultID

type fixture struct {
	s      *Store
	dir    string
	events []eventlog.Event
	mu     sync.Mutex
}

func newFixture(t *testing.T, l Limits) *fixture {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "x.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, m := range []func(*sql.DB) error{workspace.Migrate, eventlog.Migrate, Migrate} {
		if err := m(db); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{dir: filepath.Join(t.TempDir(), "artifacts")}
	f.s, err = NewStore(db, f.dir, l, func(e eventlog.Event) { f.mu.Lock(); f.events = append(f.events, e); f.mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestWriteListGet(t *testing.T) {
	f := newFixture(t, Limits{})
	a, err := f.s.Write(ws, 3, "report.md", []byte("# Done\n"))
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == 0 || a.Version != 1 || a.Type != "text/markdown" || !a.Text || a.Size != 7 || len(a.SHA256) != 64 {
		t.Errorf("entry: %+v", a)
	}
	if _, err := f.s.Write(ws, 3, "image.png", []byte("\x89PNG\r\n\x1a\n\x00\x00")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Write(ws, 4, "other.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	l, err := f.s.List(ws, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Artifacts) != 2 || l.Artifacts[0].Name != "image.png" || l.Artifacts[0].Text || l.Artifacts[0].Type != "image/png" || l.Used != 17 {
		t.Errorf("list: %+v", l)
	}
	if all, _ := f.s.List(ws, 0); len(all.Artifacts) != 3 {
		t.Errorf("all agents: %d", len(all.Artifacts))
	}
	if other, _ := f.s.List("elsewhere", 3); len(other.Artifacts) != 0 {
		t.Error("another workspace sees the entries")
	}
	if _, err := f.s.Get("elsewhere", a.ID); !errors.Is(err, apperr.NotFound) {
		t.Errorf("another workspace's get: %v", err)
	}
	// Each write is announced with its metadata, never its bytes.
	if len(f.events) != 3 || f.events[0].Kind != EventCreated || strings.Contains(string(f.events[0].Data), "Done") {
		t.Errorf("events: %+v", f.events)
	}
}

func TestSizeCaps(t *testing.T) {
	f := newFixture(t, Limits{MaxFile: 100, MaxAgent: 150})
	if _, err := f.s.Write(ws, 1, "big", bytes.Repeat([]byte("a"), 101)); !errors.Is(err, apperr.Invalid) || !strings.Contains(err.Error(), "per file") {
		t.Errorf("over the file cap: %v", err)
	}
	if _, err := f.s.Write(ws, 1, "empty", nil); !errors.Is(err, apperr.Invalid) {
		t.Errorf("empty: %v", err)
	}
	if _, err := f.s.Write(ws, 1, "a", bytes.Repeat([]byte("a"), 100)); err != nil {
		t.Fatal(err)
	}
	// The agent total counts every version; the second would reach 200 of 150.
	if _, err := f.s.Write(ws, 1, "a", bytes.Repeat([]byte("b"), 100)); !errors.Is(err, apperr.Invalid) || !strings.Contains(err.Error(), "full") {
		t.Errorf("over the agent cap: %v", err)
	}
	// Another agent has its own allowance.
	if _, err := f.s.Write(ws, 2, "a", bytes.Repeat([]byte("b"), 100)); err != nil {
		t.Errorf("a second agent: %v", err)
	}
	// Nothing of the refused writes is left on disk or listed.
	if l, _ := f.s.List(ws, 1); len(l.Artifacts) != 1 {
		t.Errorf("listed: %d", len(l.Artifacts))
	}
	if files, _ := os.ReadDir(f.dir); len(files) != 2 {
		t.Errorf("%d files on disk", len(files))
	}
	// Only the owner's delete frees space.
	l, _ := f.s.List(ws, 1)
	if err := f.s.Delete(ws, l.Artifacts[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Write(ws, 1, "c", bytes.Repeat([]byte("c"), 100)); err != nil {
		t.Errorf("after the owner freed space: %v", err)
	}
	if got := (Limits{}).filled(); got.MaxFile != DefaultMaxFile || got.MaxAgent != DefaultMaxAgent {
		t.Errorf("defaults: %+v", got)
	}
}

func TestImmutable(t *testing.T) {
	f := newFixture(t, Limits{})
	a, err := f.s.Write(ws, 1, "notes.txt", []byte("first"))
	if err != nil {
		t.Fatal(err)
	}
	// Saving the same name again is a new entry; the old one is untouched.
	b, err := f.s.Write(ws, 1, "notes.txt", []byte("second"))
	if err != nil {
		t.Fatal(err)
	}
	if b.ID == a.ID || b.Version != 2 || b.DownloadName() != "notes-v2.txt" || a.DownloadName() != "notes.txt" {
		t.Errorf("versions: %+v %+v", a, b)
	}
	p, err := f.s.ReadPage(ws, 1, a.ID, 0, 0)
	if err != nil || p.Content != "first" {
		t.Errorf("first version: %v %q", err, p.Content)
	}
	// The database refuses any change of a row, and the bytes are read-only.
	if _, err := f.s.db.Exec(`UPDATE artifacts SET name = 'x' WHERE id = ?`, a.ID); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("an UPDATE went through: %v", err)
	}
	if fi, err := os.Stat(f.s.path(a)); err != nil || fi.Mode().Perm() != 0o400 {
		t.Errorf("bytes mode: %v %v", fi, err)
	}
	// The agent's toolset has one tool, which only adds.
	tools := NewTools(f.s, nil)
	if specs := tools.Specs(ws); len(specs) != 1 || specs[0].Name != WriteTool {
		t.Errorf("agent tools: %+v", specs)
	}
	for _, name := range []string{"artifact_delete", "artifact_edit", "artifact_update", "artifact_list"} {
		if tools.Owns(name) {
			t.Errorf("agent owns %s", name)
		}
	}
	// A deleted id is never handed out again.
	if err := f.s.Delete(ws, b.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := f.s.Write(ws, 1, "after.txt", []byte("x"))
	if c.ID <= b.ID {
		t.Errorf("id %d reused after %d", c.ID, b.ID)
	}
	if last := f.events[len(f.events)-2]; last.Kind != EventDeleted {
		t.Errorf("delete not announced: %+v", last)
	}
	if err := f.s.Delete("elsewhere", a.ID); !errors.Is(err, apperr.NotFound) {
		t.Errorf("another workspace's delete: %v", err)
	}
}

func TestNames(t *testing.T) {
	f := newFixture(t, Limits{})
	for _, bad := range []string{"", "  ", "..", ".", "a/b.txt", `a\b`, "../x", "/etc/passwd", "bad\x00name", "tab\tname", strings.Repeat("x", MaxName+1), "\xff\xfe"} {
		if _, err := f.s.Write(ws, 1, bad, []byte("x")); !errors.Is(err, apperr.Invalid) {
			t.Errorf("name %q: %v", bad, err)
		}
	}
	if a, err := f.s.Write(ws, 1, " ünï cödé (1).txt ", []byte("x")); err != nil || a.Name != "ünï cödé (1).txt" {
		t.Errorf("unicode name: %v %q", err, a.Name)
	}
	if files, _ := os.ReadDir(f.dir); len(files) != 1 {
		t.Errorf("%d files in the tray folder", len(files))
	}
}

func TestReadPages(t *testing.T) {
	f := newFixture(t, Limits{})
	text := strings.Repeat("aé€😀", 5000) // 1-, 2-, 3- and 4-byte characters
	a, _ := f.s.Write(ws, 1, "t.txt", []byte(text))
	var got strings.Builder
	var offset int64
	for i := 0; ; i++ {
		p, err := f.s.ReadPage(ws, 1, a.ID, offset, 777)
		if err != nil {
			t.Fatal(err)
		}
		if p.Length == 0 || p.Length > 777 || p.NextOffset != offset+p.Length {
			t.Fatalf("page %d: %+v", i, p)
		}
		got.WriteString(p.Content)
		offset = p.NextOffset
		if !p.More {
			break
		}
	}
	if got.String() != text || offset != a.Size {
		t.Errorf("read %d of %d bytes", got.Len(), len(text))
	}
	if p, err := f.s.ReadPage(ws, 1, a.ID, 1, 10); err != nil || !strings.HasPrefix(p.Content, "é") { // offset 1 starts é
		t.Errorf("offset on a character: %v %q", err, p.Content)
	}
	if _, err := f.s.ReadPage(ws, 1, a.ID, 2, 10); !errors.Is(err, apperr.Invalid) { // inside é
		t.Errorf("offset inside a character: %v", err)
	}
	if _, err := f.s.ReadPage(ws, 2, a.ID, 0, 0); !errors.Is(err, apperr.NotFound) {
		t.Errorf("another agent's page: %v", err)
	}
	if _, err := f.s.ReadPage(ws, 1, a.ID, a.Size+1, 0); !errors.Is(err, apperr.Invalid) {
		t.Errorf("past the end: %v", err)
	}
	// A page larger than the maximum is cut to it, and says there is more.
	big, _ := f.s.Write(ws, 1, "big.bin", bytes.Repeat([]byte{0xff}, PageMax*2+5))
	p, err := f.s.ReadPage(ws, 1, big.ID, 0, PageMax*10)
	if err != nil || p.Length != PageMax || !p.More || p.Encoding != "base64" {
		t.Errorf("max page: %+v %v", p.Length, err)
	}
}

func TestHandler(t *testing.T) {
	f := newFixture(t, Limits{})
	html, _ := f.s.Write(ws, 1, "page.html", []byte("<script>alert(1)</script>"))
	bin, _ := f.s.Write(ws, 1, "x.zip", []byte{0, 1, 2})
	h := f.s.Handler(func(*http.Request) string { return ws })
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	w := get(Path + itoa(html.ID))
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/octet-stream" || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Body.String() != "<script>alert(1)</script>" {
		t.Errorf("download: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	w = get(Path + itoa(html.ID) + "?preview=1")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("preview: %d %v", w.Code, w.Header())
	}
	long, _ := f.s.Write(ws, 1, "long.txt", []byte(strings.Repeat("é", PreviewMax)))
	w = get(Path + itoa(long.ID) + "?preview=1")
	if w.Header().Get("X-Artifact-Truncated") != "1" || w.Body.Len() > PreviewMax || !utf8.Valid(w.Body.Bytes()) || w.Header().Get("Content-Length") != itoa(int64(w.Body.Len())) {
		t.Errorf("long preview: %d bytes, %v", w.Body.Len(), w.Header())
	}
	if w = get(Path + itoa(long.ID)); w.Body.Len() != 2*PreviewMax || w.Header().Get("X-Artifact-Truncated") != "" {
		t.Errorf("download of a long entry is cut: %d", w.Body.Len())
	}
	if w = get(Path + itoa(bin.ID) + "?preview=1"); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("preview of binary: %d", w.Code)
	}
	for _, p := range []string{Path + "999", Path + "abc", Path + "0", Path + "-1", Path} {
		if w = get(p); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	other := f.s.Handler(func(*http.Request) string { return "elsewhere" })
	w = httptest.NewRecorder()
	other.ServeHTTP(w, httptest.NewRequest(http.MethodGet, Path+itoa(html.ID), nil))
	if w.Code != 404 {
		t.Errorf("another workspace's download: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, Path+itoa(html.ID), nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d", w.Code)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// ---- the agent's tool ---------------------------------------------------------

type toolFixture struct {
	*fixture
	tools *Tools
	root  string
	agent agent.Agent
}

func newToolFixture(t *testing.T, l Limits) *toolFixture {
	t.Helper()
	f := newFixture(t, l)
	root := t.TempDir()
	return &toolFixture{fixture: f, root: root, agent: agent.Agent{ID: 7, WorkspaceID: ws, ProjectID: 1}, tools: NewTools(f.s, func(agent.Agent) (string, error) { return root, nil })}
}

func (tf *toolFixture) run(t *testing.T, in any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(in)
	call, err := tf.tools.Prepare(ws, tf.agent, llm.ToolCall{ID: "c1", Name: WriteTool, Input: raw})
	if err != nil {
		return "", err
	}
	if call.Effect != tool.Artifact {
		t.Errorf("effect %q", call.Effect)
	}
	return tf.tools.Execute(context.Background(), ws, tf.agent, call)
}

func TestToolWritesContentAndFiles(t *testing.T) {
	tf := newToolFixture(t, Limits{MaxFile: 1000})
	out, err := tf.run(t, map[string]any{"name": "report.md", "content": "# hi"})
	if err != nil || !strings.Contains(out, "final") || !strings.Contains(out, "report.md") {
		t.Fatalf("content: %q %v", out, err)
	}
	// By path, from the project, named after the file.
	if err := os.WriteFile(filepath.Join(tf.root, "out.zip"), []byte{0, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tf.run(t, map[string]any{"path": "out.zip"}); err != nil {
		t.Fatal(err)
	}
	// By absolute path in the agent's $TMPDIR.
	tmp, _ := sandbox.TempDir(tf.root)
	tmpFile := filepath.Join(tmp, "xhaos-artifact-test.png")
	if err := os.WriteFile(tmpFile, []byte("\x89PNG....."), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(tmpFile) })
	if _, err := tf.run(t, map[string]any{"path": tmpFile, "name": "shot.png"}); err != nil {
		t.Fatal(err)
	}
	l, _ := tf.s.List(ws, 7)
	if len(l.Artifacts) != 3 || l.Artifacts[0].Name != "shot.png" || l.Artifacts[1].Name != "out.zip" {
		t.Errorf("tray: %+v", l.Artifacts)
	}
	p, _ := tf.s.ReadPage(ws, 7, l.Artifacts[1].ID, 0, 0)
	if p.Encoding != "base64" || p.Size != 4 {
		t.Errorf("zip: %+v", p)
	}
	if l.Artifacts[0].AgentID != 7 {
		t.Error("entry is not the caller's")
	}
}

func TestToolRefusals(t *testing.T) {
	tf := newToolFixture(t, Limits{MaxFile: 50})
	outside := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(outside, []byte("secret"), 0o644)
	os.Symlink(outside, filepath.Join(tf.root, "link.txt"))
	os.Mkdir(filepath.Join(tf.root, "dir"), 0o755)
	os.WriteFile(filepath.Join(tf.root, "big.bin"), bytes.Repeat([]byte("x"), 51), 0o644)
	cases := map[string]map[string]any{
		"neither":          {"name": "a.txt"},
		"both":             {"name": "a.txt", "content": "x", "path": "big.bin"},
		"no name":          {"content": "x"},
		"a path as a name": {"name": "../a.txt", "content": "x"},
		"unknown field":    {"name": "a", "content": "x", "agent": 9},
		"too big content":  {"name": "a", "content": strings.Repeat("x", 51)},
		"too big file":     {"path": "big.bin"},
		"outside the root": {"path": outside},
		"parent traversal": {"path": "../" + filepath.Base(filepath.Dir(outside)) + "/secret.txt"},
		"symlink out":      {"path": "link.txt"},
		"a folder":         {"path": "dir"},
		"missing":          {"path": "nope.txt"},
		"system file":      {"path": "/etc/passwd"},
		"a device":         {"path": "/dev/zero", "name": "z"},
		"proc":             {"path": "/proc/self/environ", "name": "env"},
	}
	for name, in := range cases {
		if out, err := tf.run(t, in); err == nil {
			t.Errorf("%s: saved: %q", name, out)
		}
	}
	if l, _ := tf.s.List(ws, 7); len(l.Artifacts) != 0 {
		t.Errorf("refused calls left %d entries", len(l.Artifacts))
	}
	// Without a project there is no path to read from, but content works.
	bare := NewTools(tf.s, nil)
	raw, _ := json.Marshal(map[string]any{"path": "x"})
	call, _ := bare.Prepare(ws, tf.agent, llm.ToolCall{ID: "c", Name: WriteTool, Input: raw})
	if _, err := bare.Execute(context.Background(), ws, tf.agent, call); err == nil {
		t.Error("read a file with no root")
	}
}

func TestToolDescriptionSaysItIsNotStorage(t *testing.T) {
	tf := newToolFixture(t, Limits{})
	d := tf.tools.Specs(ws)[0].Description
	for _, want := range []string{"NOT storage", "working files", "final", "read-only"} {
		if !strings.Contains(d, want) {
			t.Errorf("description lacks %q: %s", want, d)
		}
	}
	if info := tf.tools.Catalog(); len(info) != 1 || info[0].Effect != tool.Artifact {
		t.Errorf("catalog: %+v", info)
	}
}
