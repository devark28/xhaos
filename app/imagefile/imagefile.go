// Package imagefile gets an image ready for a model: it recognizes PNG, JPEG,
// GIF and WebP by their bytes, refuses what is too big, and shrinks what is
// larger than a model needs, so one screenshot costs a few thousand tokens and
// a few hundred kilobytes, not a whole 4K capture.
package imagefile

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
)

// The limits, in the words the model is told (see Limits).
const (
	MaxFileBytes = 20 << 20   // a larger file is refused unread
	MaxPixels    = 40_000_000 // a larger picture is refused: decoding it would need over 150 MB
	MaxSide      = 1568       // the longest side sent; a larger image is shrunk to it
	MaxSentBytes = 4 << 20    // the most one image sends, after shrinking (providers take 5 MB)
)

// Limits is the limits as one sentence, for tool descriptions and refusals.
func Limits() string {
	return fmt.Sprintf("files over %d MB are refused, pictures over %d million pixels are refused, and images are shrunk to at most %d px on the long side and %d MB",
		MaxFileBytes>>20, MaxPixels/1_000_000, MaxSide, MaxSentBytes>>20)
}

// Image is an image as it goes to the model.
type Image struct {
	Name          string
	Type          string // image/png, image/jpeg, image/gif or image/webp
	Data          []byte
	Width, Height int
	// From is how the file was before shrinking; Changed says it differs.
	FromWidth, FromHeight, FromBytes int
	Changed                          bool
}

// ErrNotImage means the bytes are not a PNG, JPEG, GIF or WebP image.
var ErrNotImage = errors.New("not an image")

var types = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// Sniff names an image's type from its first bytes (the extension is never
// consulted), or "" when it is not a PNG, JPEG, GIF or WebP image.
func Sniff(head []byte) string {
	if t := http.DetectContentType(head); types[t] {
		return t
	}
	return ""
}

// Prepare checks an image and, when it is larger than the limits, shrinks it.
// An image within the limits is returned byte for byte. Any other bytes give
// ErrNotImage.
func Prepare(name string, data []byte) (Image, error) {
	mime := Sniff(data)
	if mime == "" {
		return Image{}, ErrNotImage
	}
	if len(data) > MaxFileBytes {
		return Image{}, fmt.Errorf("%s is %.1f MB; the most an image can be is %d MB", name, float64(len(data))/(1<<20), MaxFileBytes>>20)
	}
	w, h, err := size(mime, data)
	if err != nil || w <= 0 || h <= 0 {
		return Image{}, fmt.Errorf("%s looks like %s but its size cannot be read; it may be damaged", name, mime)
	}
	img := Image{Name: name, Type: mime, Data: data, Width: w, Height: h, FromWidth: w, FromHeight: h, FromBytes: len(data)}
	if max(w, h) <= MaxSide && len(data) <= MaxSentBytes {
		return img, nil
	}
	if mime == "image/webp" {
		return Image{}, fmt.Errorf("%s is a %d×%d px WebP of %.1f MB, over what is sent (%d px, %d MB); Xhaos cannot shrink a WebP, so convert it to PNG first (for example with ImageMagick or dwebp in bash)",
			name, w, h, float64(len(data))/(1<<20), MaxSide, MaxSentBytes>>20)
	}
	if w*h > MaxPixels {
		return Image{}, fmt.Errorf("%s is %d×%d px (%d million pixels); the most that can be shrunk is %d million", name, w, h, w*h/1_000_000, MaxPixels/1_000_000)
	}
	pic, _, err := image.Decode(bytes.NewReader(data)) // a GIF gives its first frame
	if err != nil {
		return Image{}, fmt.Errorf("%s looks like %s but cannot be decoded: %v", name, mime, err)
	}
	pic = resize(pic, MaxSide)
	out, outType, err := encode(pic, mime)
	if err != nil {
		return Image{}, fmt.Errorf("%s: %v", name, err)
	}
	b := pic.Bounds()
	img.Type, img.Data, img.Width, img.Height, img.Changed = outType, out, b.Dx(), b.Dy(), true
	return img, nil
}

// encode writes pic as the same kind of file it came from (a GIF becomes a
// PNG), or as a JPEG when that is still too large.
func encode(pic image.Image, mime string) ([]byte, string, error) {
	var b bytes.Buffer
	if mime != "image/jpeg" {
		if err := png.Encode(&b, pic); err != nil {
			return nil, "", err
		}
		if b.Len() <= MaxSentBytes {
			return b.Bytes(), "image/png", nil
		}
	}
	// JPEG has no transparency: flatten onto white first.
	flat := image.NewRGBA(pic.Bounds())
	draw.Draw(flat, flat.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), pic, pic.Bounds().Min, draw.Over)
	for _, q := range []int{85, 70, 50} {
		b.Reset()
		if err := jpeg.Encode(&b, flat, &jpeg.Options{Quality: q}); err != nil {
			return nil, "", err
		}
		if b.Len() <= MaxSentBytes {
			return b.Bytes(), "image/jpeg", nil
		}
	}
	return nil, "", fmt.Errorf("still over %d MB after shrinking to %d px", MaxSentBytes>>20, MaxSide)
}

// resize scales pic down so its long side is at most side, averaging the
// source pixels under each new one (a box filter, which keeps text and thin
// lines readable). A smaller picture is returned as it is.
func resize(pic image.Image, side int) image.Image {
	b := pic.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if max(sw, sh) <= side {
		return pic
	}
	dw, dh := side, max(1, sh*side/sw)
	if sh > sw {
		dw, dh = max(1, sw*side/sh), side
	}
	src := image.NewRGBA(image.Rect(0, 0, sw, sh)) // premultiplied, so averages are right at soft edges
	draw.Draw(src, src.Bounds(), pic, b.Min, draw.Src)
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0, y1 := y*sh/dh, max((y+1)*sh/dh, y*sh/dh+1)
		for x := 0; x < dw; x++ {
			x0, x1 := x*sw/dw, max((x+1)*sw/dw, x*sw/dw+1)
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				row := src.Pix[sy*src.Stride+x0*4 : sy*src.Stride+x1*4]
				for i := 0; i < len(row); i += 4 {
					r, g, bl, a, n = r+uint64(row[i]), g+uint64(row[i+1]), bl+uint64(row[i+2]), a+uint64(row[i+3]), n+1
				}
			}
			o := out.PixOffset(x, y)
			out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = uint8(r/n), uint8(g/n), uint8(bl/n), uint8(a/n)
		}
	}
	return out
}

// size reads a picture's pixel size from its header.
func size(mime string, data []byte) (int, int, error) {
	if mime == "image/webp" {
		return webpSize(data)
	}
	var c image.Config
	var err error
	switch mime {
	case "image/png":
		c, err = png.DecodeConfig(bytes.NewReader(data))
	case "image/jpeg":
		c, err = jpeg.DecodeConfig(bytes.NewReader(data))
	default:
		c, err = gif.DecodeConfig(bytes.NewReader(data))
	}
	return c.Width, c.Height, err
}

// webpSize reads a WebP's size from its first chunk (lossy VP8, lossless
// VP8L, or extended VP8X); the standard library has no WebP decoder.
func webpSize(b []byte) (int, int, error) {
	bad := errors.New("not a WebP header")
	if len(b) < 30 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return 0, 0, bad
	}
	le24 := func(p []byte) int { return int(p[0]) | int(p[1])<<8 | int(p[2])<<16 }
	switch string(b[12:16]) {
	case "VP8 ":
		if b[23] != 0x9d || b[24] != 0x01 || b[25] != 0x2a {
			return 0, 0, bad
		}
		return int(binary.LittleEndian.Uint16(b[26:28]) & 0x3fff), int(binary.LittleEndian.Uint16(b[28:30]) & 0x3fff), nil
	case "VP8L":
		if b[20] != 0x2f {
			return 0, 0, bad
		}
		bits := binary.LittleEndian.Uint32(b[21:25])
		return int(bits&0x3fff) + 1, int(bits>>14&0x3fff) + 1, nil
	case "VP8X":
		return le24(b[24:27]) + 1, le24(b[27:30]) + 1, nil
	}
	return 0, 0, bad
}
