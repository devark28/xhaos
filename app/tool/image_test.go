package tool

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/sandbox"
)

// writePNG saves a w×h PNG (red left half, blue right half) at path.
func writePNG(t *testing.T, path string, w, h int) {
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
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A real PNG goes in through read_file and comes out as image bytes, shrunk.
func TestReadFileReturnsAnImageShrunk(t *testing.T) {
	root := t.TempDir()
	writePNG(t, filepath.Join(root, "shots", "page.png"), 3200, 1800)
	c, err := Prepare(root, call("read_file", map[string]any{"path": "shots/page.png"}))
	if err != nil || c.Effect != Read {
		t.Fatalf("prepare = %+v, %v", c, err)
	}
	img, ok, err := ReadImage(root, c)
	if err != nil || !ok {
		t.Fatalf("ReadImage ok=%v err=%v", ok, err)
	}
	if img.Type != "image/png" || img.Name != "page.png" || img.Width != 1568 || img.Height != 882 || img.FromWidth != 3200 || !img.Changed {
		t.Fatalf("img = %dx%d %s from %dx%d changed=%v", img.Width, img.Height, img.Type, img.FromWidth, img.FromHeight, img.Changed)
	}
	got, err := png.Decode(bytes.NewReader(img.Data))
	if err != nil || got.Bounds().Dx() != 1568 || got.Bounds().Dy() != 882 {
		t.Fatalf("the bytes are not the shrunk PNG: %v", err)
	}
	if r, _, b, _ := got.At(10, 10).RGBA(); r>>8 < 250 || b>>8 > 5 {
		t.Errorf("left side lost its colour: r=%d b=%d", r>>8, b>>8)
	}
}

// The image is found by its bytes: a PNG named .txt is an image, and text named .png is text.
func TestImageIsDetectedByContentNotName(t *testing.T) {
	root := t.TempDir()
	writePNG(t, filepath.Join(root, "shot.txt"), 40, 30)
	os.WriteFile(filepath.Join(root, "notes.png"), []byte("one\ntwo\n"), 0o644)
	c, _ := Prepare(root, call("read_file", map[string]any{"path": "shot.txt"}))
	if img, ok, err := ReadImage(root, c); err != nil || !ok || img.Type != "image/png" || img.Changed {
		t.Fatalf("shot.txt: %+v ok=%v err=%v", img, ok, err)
	}
	c, _ = Prepare(root, call("read_file", map[string]any{"path": "notes.png"}))
	if _, ok, err := ReadImage(root, c); ok || err != nil {
		t.Fatalf("notes.png: ok=%v err=%v", ok, err)
	}
	if out, err := Execute(context.Background(), root, c); err != nil || !strings.Contains(out, "1\tone") {
		t.Fatalf("notes.png as text = %q, %v", out, err)
	}
}

// Without the runner there is no model to show an image to: the text read
// names it instead of printing its bytes.
func TestTextReadNeverReturnsImageOrPDFBytes(t *testing.T) {
	root := t.TempDir()
	writePNG(t, filepath.Join(root, "a.png"), 20, 20)
	os.WriteFile(filepath.Join(root, "doc.pdf"), []byte("%PDF-1.7\nplain ascii body\n%%EOF\n"), 0o644)
	out, err := run(t, root, "read_file", map[string]any{"path": "a.png"})
	if err == nil || !strings.Contains(err.Error(), "image/png") || out != "" {
		t.Fatalf("png: out=%q err=%v", out, err)
	}
	out, err = run(t, root, "read_file", map[string]any{"path": "doc.pdf"})
	if err == nil || !strings.Contains(err.Error(), "PDF") || strings.Contains(out, "plain ascii") {
		t.Fatalf("pdf: out=%q err=%v", out, err)
	}
}

func TestImagePathsFollowTheWorkspaceAndTmpRules(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir()) // sandbox.TempRoot follows TMPDIR: keep the test's folders apart
	root := t.TempDir()
	tmp, err := sandbox.TempDir(root)
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir() // a folder that is neither the workspace nor its $TMPDIR
	writePNG(t, filepath.Join(root, "in.png"), 10, 10)
	writePNG(t, filepath.Join(tmp, "shot.png"), 10, 10)
	writePNG(t, filepath.Join(other, "no.png"), 10, 10)
	os.WriteFile(filepath.Join(tmp, "log.txt"), []byte("secret log"), 0o644)
	os.Symlink(filepath.Join(other, "no.png"), filepath.Join(tmp, "link.png"))
	os.Symlink(filepath.Join(other, "no.png"), filepath.Join(root, "link.png"))
	os.Symlink(filepath.Join(root, "in.png"), filepath.Join(tmp, "inroot.png"))

	read := func(path string) error {
		c, err := Prepare(root, call("read_file", map[string]any{"path": path}))
		if err != nil {
			return err
		}
		_, ok, err := ReadImage(root, c)
		if err == nil && !ok {
			return os.ErrNotExist
		}
		return err
	}
	for _, ok := range []string{"in.png", filepath.Join(root, "in.png"), filepath.Join(tmp, "shot.png"), "$TMPDIR/shot.png", "${TMPDIR}/shot.png", filepath.Join(tmp, "inroot.png")} {
		if err := read(ok); err != nil {
			t.Errorf("read_file %q: %v", ok, err)
		}
	}
	for _, bad := range []string{filepath.Join(other, "no.png"), "../" + filepath.Base(other) + "/no.png", "link.png", filepath.Join(tmp, "link.png"), "$TMPDIR/link.png", "$TMPDIR/../x.png", filepath.Join(tmp, "log.txt"), "$TMPDIR/log.txt"} {
		if err := read(bad); err == nil || err == os.ErrNotExist {
			t.Errorf("read_file %q was allowed (err %v)", bad, err)
		}
	}
	// Non-images in $TMPDIR stay out of read_file's reach, with a way forward.
	_, err = Prepare(root, call("read_file", map[string]any{"path": "$TMPDIR/log.txt"}))
	if err == nil || !strings.Contains(err.Error(), "only images") {
		t.Fatalf("text in $TMPDIR: %v", err)
	}
	// Writes keep the old rule: only the workspace.
	if _, err := Prepare(root, call("write_file", map[string]any{"path": filepath.Join(tmp, "x.png"), "content": "x"})); err == nil {
		t.Fatal("write_file reached $TMPDIR")
	}
}

func TestImageOverTheByteCapIsRefusedUnread(t *testing.T) {
	root := t.TempDir()
	f, _ := os.Create(filepath.Join(root, "big.png"))
	var b bytes.Buffer
	png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 4, 4)))
	f.Write(b.Bytes())
	f.Truncate(21 << 20) // sparse: 21 MB, no disk used
	f.Close()
	c, _ := Prepare(root, call("read_file", map[string]any{"path": "big.png"}))
	_, ok, err := ReadImage(root, c)
	if !ok || err == nil || !strings.Contains(err.Error(), "20 MB") {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestReadFileDescriptionStatesTheLimits(t *testing.T) {
	for _, s := range Specs() {
		if s.Name != "read_file" {
			continue
		}
		for _, want := range []string{"PNG, JPEG, GIF or WebP", "1568 px", "20 MB", "$TMPDIR"} {
			if !strings.Contains(s.Description, want) {
				t.Errorf("read_file description lacks %q: %s", want, s.Description)
			}
		}
	}
}
