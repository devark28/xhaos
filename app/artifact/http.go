package artifact

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/devark28/xhaos/app/apperr"
)

// Path is where the page downloads and previews entries: GET Path+<id> saves
// the file (Content-Disposition: attachment); GET Path+<id>?preview=1 sends a
// text entry as plain text, or a picture (PNG, JPEG, GIF, WebP, found by its
// bytes) as itself, for the page to show.
const Path = "/xhaos/artifact/"

// PreviewMax is how much of a text entry a preview sends; the page says so
// when the entry is longer (X-Artifact-Truncated), and the download has it all.
const PreviewMax = 256 << 10

// downloadTime is how long one download may take to write, past the server's
// usual write timeout (an entry can be tens of megabytes).
const downloadTime = 10 * time.Minute

// Handler serves the entries to the page. workspace names the caller's
// workspace (the session's); an entry of another workspace is not found. The
// bytes are never sent as something a browser would run: downloads are
// attachments of type application/octet-stream; a preview is plain text or a
// raster picture of the type its bytes have (never what its name says, and
// never SVG, which can carry script: SVG is text here); every response has
// nosniff and a sandboxing policy.
func (s *Store) Handler(workspace func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, Path), 10, 64)
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		a, f, err := s.Open(workspace(r), id)
		if err != nil {
			if errors.Is(err, apperr.NotFound) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "could not open the artifact", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("Cache-Control", "private, no-store")
		if r.URL.Query().Get("preview") != "" && a.Image != "" {
			if a.Size > s.limits.MaxPreview {
				http.Error(w, fmt.Sprintf("%s is %s: too large to preview (over %s); download it", a.Name, human(a.Size), human(s.limits.MaxPreview)), http.StatusRequestEntityTooLarge)
				return
			}
			h.Set("Content-Type", a.Image)
			h.Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": a.DownloadName()}))
			// An entry never changes and its id is never reused, so the
			// browser may keep a picture for a while (a tray of thumbnails
			// opens at once the second time); it stays private to this browser.
			h.Set("Cache-Control", "private, max-age=600")
			h.Set("Vary", "Cookie")
			h.Set("Content-Length", strconv.FormatInt(a.Size, 10))
			if r.Method != http.MethodHead {
				_, _ = io.Copy(w, f)
			}
			return
		}
		if r.URL.Query().Get("preview") != "" {
			if !a.Text {
				http.Error(w, "this artifact has no preview (not text or a PNG, JPEG, GIF or WebP picture)", http.StatusUnsupportedMediaType)
				return
			}
			h.Set("Content-Type", "text/plain; charset=utf-8")
			buf := make([]byte, min(a.Size, PreviewMax+3))
			n, _ := io.ReadFull(f, buf)
			buf = buf[:n]
			if a.Size > PreviewMax {
				end := PreviewMax
				for end > 0 && !utf8.RuneStart(buf[end]) { // do not cut a character
					end--
				}
				buf = buf[:end]
				h.Set("X-Artifact-Truncated", "1")
			}
			h.Set("Content-Length", strconv.Itoa(len(buf)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(buf)
			}
			return
		} else {
			h.Set("Content-Type", "application/octet-stream")
			h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": a.DownloadName()}))
		}
		h.Set("Content-Length", strconv.FormatInt(a.Size, 10))
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(downloadTime))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.Copy(w, f)
	})
}
