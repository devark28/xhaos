package imagefile

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

// shot is a picture with a red left half and a blue right half, like a
// screenshot with two big regions, w×h px.
func shot(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x < w/2 {
				img.SetNRGBA(x, y, color.NRGBA{R: 255, A: 255})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{B: 255, A: 255})
			}
		}
	}
	return img
}

func pngOf(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSniffGoesByBytesNotName(t *testing.T) {
	var j, g bytes.Buffer
	jpeg.Encode(&j, shot(8, 8), nil)
	gif.Encode(&g, shot(8, 8), nil)
	webp := append([]byte("RIFF\x1a\x00\x00\x00WEBPVP8 "), make([]byte, 20)...)
	for _, c := range []struct {
		name string
		data []byte
		want string
	}{
		{"png", pngOf(t, shot(8, 8)), "image/png"},
		{"jpeg", j.Bytes(), "image/jpeg"},
		{"gif", g.Bytes(), "image/gif"},
		{"webp", webp, "image/webp"},
		{"text named .png", []byte("just words, not a picture"), ""},
		{"pdf", []byte("%PDF-1.7\n"), ""},
		{"svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), ""},
		{"empty", nil, ""},
	} {
		if got := Sniff(c.data); got != c.want {
			t.Errorf("%s: Sniff = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSmallImageIsSentUnchanged(t *testing.T) {
	data := pngOf(t, shot(300, 200))
	img, err := Prepare("a.png", data)
	if err != nil || img.Changed || !bytes.Equal(img.Data, data) || img.Width != 300 || img.Height != 200 || img.Type != "image/png" {
		t.Fatalf("img = %+v, %v", img, err)
	}
}

func TestLargeImageIsShrunkToTheLongSide(t *testing.T) {
	for _, c := range []struct{ w, h, wantW, wantH int }{
		{3136, 2000, 1568, 1000}, // landscape
		{1000, 4704, 333, 1568},  // portrait
		{1569, 1569, 1568, 1568},
	} {
		img, err := Prepare("big.png", pngOf(t, shot(c.w, c.h)))
		if err != nil {
			t.Fatal(err)
		}
		if !img.Changed || img.Width != c.wantW || img.Height != c.wantH || img.FromWidth != c.w || img.FromHeight != c.h {
			t.Errorf("%dx%d: img = %dx%d changed=%v from %dx%d", c.w, c.h, img.Width, img.Height, img.Changed, img.FromWidth, img.FromHeight)
		}
		got, err := png.Decode(bytes.NewReader(img.Data))
		if err != nil || got.Bounds().Dx() != c.wantW || got.Bounds().Dy() != c.wantH {
			t.Fatalf("shrunk bytes do not decode to %dx%d: %v", c.wantW, c.wantH, err)
		}
		// The halves keep their colours (a box filter, not a pick of one pixel).
		l, r := color.NRGBAModel.Convert(got.At(5, 5)).(color.NRGBA), color.NRGBAModel.Convert(got.At(c.wantW-5, c.wantH-5)).(color.NRGBA)
		if l.R < 250 || l.B > 5 || r.B < 250 || r.R > 5 {
			t.Errorf("%dx%d: colours changed: left %v right %v", c.w, c.h, l, r)
		}
	}
}

func TestJPEGStaysJPEGAndGIFBecomesPNG(t *testing.T) {
	var j bytes.Buffer
	jpeg.Encode(&j, shot(2400, 1200), nil)
	img, err := Prepare("p.jpg", j.Bytes())
	if err != nil || img.Type != "image/jpeg" || img.Width != 1568 || img.Height != 784 {
		t.Fatalf("jpeg: %+v, %v", img, err)
	}
	pal := image.NewPaletted(image.Rect(0, 0, 2000, 500), color.Palette{color.White, color.Black})
	var g bytes.Buffer
	gif.Encode(&g, pal, nil)
	img, err = Prepare("a.gif", g.Bytes())
	if err != nil || img.Type != "image/png" || img.Width != 1568 || img.Height != 392 {
		t.Fatalf("gif: %+v, %v", img, err)
	}
}

func TestHugeFileOverTheByteCapIsRefused(t *testing.T) {
	data := append(pngOf(t, shot(10, 10)), make([]byte, MaxFileBytes)...) // a PNG with trailing junk
	_, err := Prepare("huge.png", data)
	if err == nil || !strings.Contains(err.Error(), "20 MB") {
		t.Fatalf("err = %v", err)
	}
}

func TestPixelBombIsRefusedBeforeDecoding(t *testing.T) {
	// A header that claims 20000×20000 px: it must be refused from the header,
	// without allocating the picture.
	small := pngOf(t, shot(4, 4))
	bomb := append([]byte(nil), small...)
	bomb[16], bomb[17], bomb[18], bomb[19] = 0, 0, 0x4e, 0x20                // width 20000
	bomb[20], bomb[21], bomb[22], bomb[23] = 0, 0, 0x4e, 0x20                // height 20000
	binary.BigEndian.PutUint32(bomb[29:33], crc32.ChecksumIEEE(bomb[12:29])) // the header's checksum
	_, err := Prepare("bomb.png", bomb)
	if err == nil || !strings.Contains(err.Error(), "million pixels") {
		t.Fatalf("err = %v", err)
	}
}

func TestWebPWithinTheLimitsPassesAndALargeOneIsExplained(t *testing.T) {
	webp := func(w, h int) []byte {
		b := append([]byte("RIFF\x1a\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x00\x00\x00\x00"), make([]byte, 6)...)
		for i, v := range []int{w - 1, h - 1} {
			b[24+3*i], b[25+3*i], b[26+3*i] = byte(v), byte(v>>8), byte(v>>16)
		}
		return b
	}
	img, err := Prepare("a.webp", webp(800, 600))
	if err != nil || img.Type != "image/webp" || img.Width != 800 || img.Changed {
		t.Fatalf("small webp: %+v, %v", img, err)
	}
	_, err = Prepare("b.webp", webp(3000, 2000))
	if err == nil || !strings.Contains(err.Error(), "convert it to PNG") {
		t.Fatalf("large webp err = %v", err)
	}
}

func TestNotAnImageAndDamagedImage(t *testing.T) {
	if _, err := Prepare("x.png", []byte("hello")); err != ErrNotImage {
		t.Fatalf("err = %v", err)
	}
	cut := pngOf(t, shot(50, 50))[:20] // a PNG signature and a cut header
	if _, err := Prepare("cut.png", cut); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("err = %v", err)
	}
}

func TestLimitsSentenceNamesTheCaps(t *testing.T) {
	l := Limits()
	for _, want := range []string{"20 MB", "1568 px", "4 MB", "40 million"} {
		if !strings.Contains(l, want) {
			t.Errorf("Limits() = %q lacks %q", l, want)
		}
	}
}
