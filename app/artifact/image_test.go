package artifact

import (
	"bytes"
	"database/sql"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/workspace"
)

func pic(t *testing.T, kind string) []byte {
	t.Helper()
	im := image.NewPaletted(image.Rect(0, 0, 4, 3), color.Palette{color.White, color.Black})
	var b bytes.Buffer
	var err error
	switch kind {
	case "png":
		err = png.Encode(&b, im)
	case "jpeg":
		err = jpeg.Encode(&b, im, nil)
	case "gif":
		err = gif.Encode(&b, im, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestImagesAreFoundByTheirBytes(t *testing.T) {
	f := newFixture(t, Limits{})
	cases := []struct {
		name string
		data []byte
		want string // the image type, "" for not an image
		typ  string
	}{
		{"shot.png", pic(t, "png"), "image/png", "image/png"},
		{"photo.jpg", pic(t, "jpeg"), "image/jpeg", "image/jpeg"},
		{"anim.gif", pic(t, "gif"), "image/gif", "image/gif"},
		{"webp.webp", append([]byte("RIFF\x1a\x00\x00\x00WEBPVP8 "), make([]byte, 20)...), "image/webp", "image/webp"},
		{"noext", pic(t, "png"), "image/png", "image/png"},                     // no name to go by
		{"lies.txt", pic(t, "png"), "image/png", "image/png"},                  // the bytes win over the name
		{"fake.png", []byte("<script>alert(1)</script>"), "", "text/plain"},    // the name does not make a picture
		{"fake.jpg", []byte{0, 1, 2, 3, 4, 5}, "", "application/octet-stream"}, // nor does it for binary
		{"logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "", "image/svg+xml"},
		{"notes.txt", []byte("GIF89a is a format"), "", "text/plain"}, // text that starts like a picture stays text
	}
	for _, c := range cases {
		a, err := f.s.Write(ws, 1, c.name, c.data)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, err := f.s.Get(ws, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Image != c.want || a.Image != c.want || got.Type != c.typ {
			t.Errorf("%s: image %q (written %q), type %q; want %q, %q", c.name, got.Image, a.Image, got.Type, c.want, c.typ)
		}
		if c.want != "" && got.Text {
			t.Errorf("%s: a picture is not text", c.name)
		}
	}
}

func TestOlderEntriesAreSniffed(t *testing.T) {
	// A tray made before images were told apart: no image_type column.
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, m := range []func(*sql.DB) error{workspace.Migrate, eventlog.Migrate} {
		if err := m(db); err != nil {
			t.Fatal(err)
		}
	}
	old := strings.Replace(schema, "\timage_type   TEXT, -- NULL: saved before images were told apart (found by sniffing the file)\n", "", 1)
	if old == schema {
		t.Fatal("test cannot find the image_type column")
	}
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "artifacts")
	s, err := NewStore(db, dir, Limits{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	data := pic(t, "png")
	// Migrating adds it; an entry already there has image_type NULL.
	if _, err := db.Exec(`INSERT INTO artifacts (workspace_id, agent_id, name, version, type, size, sha256, is_text, file, created_at) VALUES (?, 1, 'old.png', 1, 'image/png', ?, 'x', 0, 'k1', '2026-01-01T00:00:00Z')`, ws, len(data)); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil { // and again: nothing to add
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "k1"), data, 0o400); err != nil {
		t.Fatal(err)
	}
	l, err := s.List(ws, 1)
	if err != nil || len(l.Artifacts) != 1 || l.Artifacts[0].Image != "image/png" {
		t.Fatalf("older entry: %+v %v", l, err)
	}
}

func TestImagePreview(t *testing.T) {
	f := newFixture(t, Limits{MaxPreview: 4 << 10})
	h := f.s.Handler(func(*http.Request) string { return ws })
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	data := pic(t, "png")
	img, _ := f.s.Write(ws, 1, "lies.html", data) // named like a page, bytes of a picture
	w := get(Path + itoa(img.ID) + "?preview=1")
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatalf("preview: %d %v", w.Code, w.Header())
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("preview headers: %v", w.Header())
	}
	if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline") {
		t.Errorf("a preview is inline: %q", w.Header().Get("Content-Disposition"))
	}
	// The download of the same entry stays an attachment of no type a browser would show.
	w = get(Path + itoa(img.ID))
	if w.Header().Get("Content-Type") != "application/octet-stream" || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") || !bytes.Equal(w.Body.Bytes(), data) {
		t.Errorf("download: %v", w.Header())
	}
	// SVG can carry script: it is text, previewed as plain text, never as an image.
	svg, _ := f.s.Write(ws, 1, "logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`))
	w = get(Path + itoa(svg.ID) + "?preview=1")
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || strings.Contains(w.Header().Get("Content-Type"), "svg") {
		t.Errorf("svg preview: %v", w.Header())
	}
	// A picture over the preview cap is not sent: the page says so and offers the download.
	big := append(pic(t, "png"), make([]byte, 5<<10)...)
	bigA, _ := f.s.Write(ws, 1, "big.png", big)
	w = get(Path + itoa(bigA.ID) + "?preview=1")
	if got, _ := f.s.Get(ws, bigA.ID); !got.TooLarge || !bigA.TooLarge || img.TooLarge {
		t.Errorf("too large: listed %v, written %v; small one %v", got.TooLarge, bigA.TooLarge, img.TooLarge)
	}
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), "too large to preview") || strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
		t.Errorf("too large: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if w = get(Path + itoa(bigA.ID)); w.Code != 200 || w.Body.Len() != len(big) {
		t.Errorf("the download of a large picture: %d, %d bytes", w.Code, w.Body.Len())
	}
	// HEAD answers with the headers only.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodHead, Path+itoa(img.ID)+"?preview=1", nil))
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != itoa(int64(len(data))) {
		t.Errorf("HEAD: %d %v", w.Code, w.Header())
	}
}
