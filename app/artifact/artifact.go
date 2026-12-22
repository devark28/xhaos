// Package artifact is each agent's output tray: files the owner should
// download or keep (a report, an export, a generated image, a zip). An agent
// puts a file in with artifact_write and can never change or remove it; a
// new version of a file is a new entry. The owner reads, downloads and
// deletes entries (on the page, and read-only through the MCP tools).
//
// The tray is not the workspace: it works for read-only agents, it has its
// own size caps, and it is not storage for an agent's own working files.
// Entries stay when the agent terminates. The bytes live as files in a
// directory beside the database (one per entry, named by a random key); SQLite
// keeps the metadata, and refuses any UPDATE of a row.
package artifact

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/imagefile"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// Events on the workspace's stream. They carry the entry's metadata (never
// its bytes) and name the agent in their data, not as the event's agent, so
// the agent's transcript stays what it was.
const (
	EventCreated = "artifact.created"
	EventDeleted = "artifact.deleted"
)

// Default caps; the server's flags change them (Limits).
const (
	DefaultMaxFile  int64 = 25 << 20  // one file
	DefaultMaxAgent int64 = 250 << 20 // all of one agent's entries together
	// DefaultMaxPreview is the largest image the page shows inline; a bigger
	// one is downloaded.
	DefaultMaxPreview int64 = 20 << 20
)

// MaxName is the longest entry name, in bytes.
const MaxName = 200

// Reading by pages (Page): the default and largest page, in bytes of the
// file. A page of text is a little shorter when its end would split a
// character.
const (
	PageDefault = 40_000
	PageMax     = 100_000
)

// maxList bounds one listing (newest first); the page asks per agent.
const maxList = 1000

// Limits are the size caps. A zero field takes its default.
type Limits struct {
	MaxFile  int64 `json:"maxFile"`  // bytes in one file
	MaxAgent int64 `json:"maxAgent"` // bytes in all of one agent's entries
	// MaxPreview is the largest image served inline for the page to show
	// (thumbnails and the large view); a bigger one says "too large to
	// preview" and is downloaded.
	MaxPreview int64 `json:"maxPreview"`
}

func (l Limits) filled() Limits {
	if l.MaxFile <= 0 {
		l.MaxFile = DefaultMaxFile
	}
	if l.MaxAgent <= 0 {
		l.MaxAgent = DefaultMaxAgent
	}
	if l.MaxPreview <= 0 {
		l.MaxPreview = DefaultMaxPreview
	}
	return l
}

// Artifact is one entry's metadata.
type Artifact struct {
	ID          int64  `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	AgentID     int64  `json:"agentId"`
	Name        string `json:"name"`
	Version     int    `json:"version"` // 1 for the first file of this name; each later one adds 1
	Type        string `json:"type"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	Text        bool   `json:"text"` // valid UTF-8 without NUL bytes: previewable, read as text
	// Image is the type of a PNG, JPEG, GIF or WebP picture, found by the
	// file's first bytes and never by its name; empty for anything else. An
	// image is previewable as a picture, and Text is false for it. SVG is not
	// an image here: it is text, and shown as text (it can carry script).
	Image string `json:"image"`
	// TooLarge is a picture over the preview cap (Limits.MaxPreview): the page
	// does not ask for it, says "too large to preview" and offers the download.
	TooLarge   bool      `json:"tooLarge"`
	CreatedAt  time.Time `json:"createdAt"`
	file       string
	imageKnown bool // false for an entry saved before images were told apart: Store.fill sniffs it
}

// DownloadName is the file name a download is saved under: the entry's name,
// with -vN before the extension for a later version.
func (a Artifact) DownloadName() string {
	if a.Version <= 1 {
		return a.Name
	}
	ext := filepath.Ext(a.Name)
	return fmt.Sprintf("%s-v%d%s", strings.TrimSuffix(a.Name, ext), a.Version, ext)
}

const schema = `
CREATE TABLE IF NOT EXISTS artifacts (
	id           INTEGER PRIMARY KEY AUTOINCREMENT, -- never reused after a delete
	workspace_id TEXT NOT NULL REFERENCES workspaces(id),
	agent_id     INTEGER NOT NULL,
	name         TEXT NOT NULL,
	version      INTEGER NOT NULL,
	type         TEXT NOT NULL,
	size         INTEGER NOT NULL,
	sha256       TEXT NOT NULL,
	is_text      INTEGER NOT NULL,
	image_type   TEXT, -- NULL: saved before images were told apart (found by sniffing the file)
	file         TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	UNIQUE (agent_id, name, version)
);
CREATE INDEX IF NOT EXISTS artifacts_by_agent ON artifacts (workspace_id, agent_id, id);
-- Entries are immutable: nothing updates a row. (Only the owner's Delete removes one.)
CREATE TRIGGER IF NOT EXISTS artifacts_immutable BEFORE UPDATE ON artifacts
BEGIN SELECT RAISE(ABORT, 'artifacts are immutable'); END;`

// Migrate creates the table. It does not refer to agents, so it can run
// before them.
func Migrate(db *sql.DB) error {
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	// A tray made before images were told apart lacks the column. Adding one
	// is not an UPDATE of a row, so the immutability trigger allows it.
	var have int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('artifacts') WHERE name = 'image_type'`).Scan(&have); err != nil {
		return err
	}
	if have == 0 {
		_, err := db.Exec(`ALTER TABLE artifacts ADD COLUMN image_type TEXT`)
		return err
	}
	return nil
}

// Store keeps the entries in dir.
type Store struct {
	db      *sql.DB
	dir     string
	limits  Limits
	publish eventlog.Publisher
	now     func() time.Time
	mu      sync.Mutex // the cap check and the insert are one step
	sniffed sync.Map   // entry id -> image type found in an older entry's file (entries never change)
}

// NewStore opens the tray in dir (made if missing). publish, when set,
// receives committed events.
func NewStore(db *sql.DB, dir string, limits Limits, publish eventlog.Publisher) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if publish == nil {
		publish = func(eventlog.Event) {}
	}
	return &Store{db: db, dir: dir, limits: limits.filled(), publish: publish, now: time.Now}, nil
}

// Limits are the caps in force.
func (s *Store) Limits() Limits { return s.limits }

func (s *Store) path(a Artifact) string { return filepath.Join(s.dir, a.file) }

func newKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// CleanName checks an entry's name: a plain file name, not a path.
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", fmt.Errorf("%w: an artifact needs a name", apperr.Invalid)
	case len(name) > MaxName:
		return "", fmt.Errorf("%w: an artifact's name is at most %d bytes", apperr.Invalid, MaxName)
	case name == "." || name == "..":
		return "", fmt.Errorf("%w: %q is not a file name", apperr.Invalid, name)
	case !utf8.ValidString(name):
		return "", fmt.Errorf("%w: an artifact's name must be valid UTF-8", apperr.Invalid)
	case strings.ContainsAny(name, `/\`):
		return "", fmt.Errorf("%w: %q is a path; give a file name such as report.md", apperr.Invalid, name)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: an artifact's name cannot hold control characters", apperr.Invalid)
		}
	}
	return name, nil
}

func isText(data []byte) bool { return utf8.Valid(data) && !strings.ContainsRune(string(data), 0) }

// rasterTypes are the picture types told apart by their bytes.
var rasterTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// imageOf is the picture type of data (PNG, JPEG, GIF or WebP), found by its
// first bytes; "" for anything else, and for valid text, which no real
// picture is (a picture's header always holds bytes that are not UTF-8 or
// is NUL), so a text file that starts like one stays text.
func imageOf(data []byte, text bool) string {
	if text {
		return ""
	}
	return imagefile.Sniff(data[:min(len(data), 512)])
}

// typeOf is the media type shown with an entry: what the bytes say for a
// picture, else the extension's, else what the bytes are. A name that claims
// a picture the bytes are not (x.png holding HTML) does not keep the claim.
func typeOf(name string, data []byte, text bool, image string) string {
	if image != "" {
		return image
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".md", ".markdown":
		return "text/markdown"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		if i := strings.IndexByte(t, ';'); i >= 0 {
			t = t[:i]
		}
		if !rasterTypes[t] {
			return t
		}
	}
	if text {
		return "text/plain"
	}
	t := http.DetectContentType(data)
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = t[:i]
	}
	return t
}

// Write puts a new entry in the agent's tray. There is no way to change or
// remove an entry from here: saving a name again adds the next version.
func (s *Store) Write(ws string, agentID int64, name string, data []byte) (Artifact, error) {
	name, err := CleanName(name)
	if err != nil {
		return Artifact{}, err
	}
	size := int64(len(data))
	if size == 0 {
		return Artifact{}, fmt.Errorf("%w: %s is empty", apperr.Invalid, name)
	}
	if size > s.limits.MaxFile {
		return Artifact{}, fmt.Errorf("%w: %s is %s; the tray takes at most %s per file", apperr.Invalid, name, human(size), human(s.limits.MaxFile))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var used int64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(size), 0) FROM artifacts WHERE workspace_id = ? AND agent_id = ?`, ws, agentID).Scan(&used); err != nil {
		return Artifact{}, err
	}
	if used+size > s.limits.MaxAgent {
		return Artifact{}, fmt.Errorf("%w: the tray is full: %s used of %s, and %s is %s. Only the owner can free space", apperr.Invalid, human(used), human(s.limits.MaxAgent), name, human(size))
	}
	sum := sha256.Sum256(data)
	text := isText(data)
	image := imageOf(data, text)
	a := Artifact{WorkspaceID: ws, AgentID: agentID, Name: name, Size: size, SHA256: hex.EncodeToString(sum[:]), Text: text, Image: image, imageKnown: true, Type: typeOf(name, data, text, image), CreatedAt: s.now(), file: newKey()}
	a.TooLarge = image != "" && size > s.limits.MaxPreview
	// The file first: a row never points at missing bytes. Read-only for
	// everyone, the server included.
	tmp := s.path(a) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o400); err != nil {
		return Artifact{}, err
	}
	if err := os.Rename(tmp, s.path(a)); err != nil {
		os.Remove(tmp)
		return Artifact{}, err
	}
	ev, err := s.insert(&a)
	if err != nil {
		os.Remove(s.path(a))
		return Artifact{}, err
	}
	s.publish(ev)
	return a, nil
}

func (s *Store) insert(a *Artifact) (eventlog.Event, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return eventlog.Event{}, err
	}
	defer tx.Rollback()
	var last sql.NullInt64
	if err := tx.QueryRow(`SELECT MAX(version) FROM artifacts WHERE agent_id = ? AND name = ?`, a.AgentID, a.Name).Scan(&last); err != nil {
		return eventlog.Event{}, err
	}
	a.Version = int(last.Int64) + 1
	res, err := tx.Exec(`INSERT INTO artifacts (workspace_id, agent_id, name, version, type, size, sha256, is_text, image_type, file, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.WorkspaceID, a.AgentID, a.Name, a.Version, a.Type, a.Size, a.SHA256, a.Text, a.Image, a.file, sqlitedb.Stamp(a.CreatedAt))
	if err != nil {
		return eventlog.Event{}, err
	}
	a.ID, _ = res.LastInsertId()
	ev, err := eventlog.Append(tx, a.WorkspaceID, 0, EventCreated, a, a.CreatedAt)
	if err != nil {
		return eventlog.Event{}, err
	}
	return ev, tx.Commit()
}

const columns = `id, workspace_id, agent_id, name, version, type, size, sha256, is_text, image_type, file, created_at`

func scan(row interface{ Scan(...any) error }) (Artifact, error) {
	var a Artifact
	var at string
	var image sql.NullString
	if err := row.Scan(&a.ID, &a.WorkspaceID, &a.AgentID, &a.Name, &a.Version, &a.Type, &a.Size, &a.SHA256, &a.Text, &image, &a.file, &at); err != nil {
		return Artifact{}, err
	}
	a.Image, a.imageKnown = image.String, image.Valid
	a.CreatedAt = sqlitedb.ParseStamp(at)
	return a, nil
}

// Get is one entry's metadata.
func (s *Store) Get(ws string, id int64) (Artifact, error) {
	a, err := scan(s.db.QueryRow(`SELECT `+columns+` FROM artifacts WHERE workspace_id = ? AND id = ?`, ws, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, fmt.Errorf("%w: artifact #%d", apperr.NotFound, id)
	}
	s.fill(&a)
	return a, err
}

// fill tells an entry saved before images were told apart (image_type NULL)
// whether it is a picture, from its file's first bytes. An entry never
// changes, so the answer is kept for the life of the server.
func (s *Store) fill(a *Artifact) {
	defer func() { a.TooLarge = a.Image != "" && a.Size > s.limits.MaxPreview }()
	if a.imageKnown || a.ID == 0 {
		return
	}
	a.imageKnown = true
	if a.Text {
		return
	}
	if v, ok := s.sniffed.Load(a.ID); ok {
		a.Image = v.(string)
		return
	}
	f, err := os.Open(s.path(*a))
	if err != nil {
		return // missing bytes: not cached, so a later listing looks again
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	a.Image = imageOf(head[:n], false)
	s.sniffed.Store(a.ID, a.Image)
}

// Listing is a workspace's entries (or one agent's), newest first, with the
// space in use.
type Listing struct {
	Artifacts []Artifact `json:"artifacts"`
	Used      int64      `json:"used"` // bytes, of this agent or (agent 0) of all
	Limits    Limits     `json:"limits"`
	// More says the list stopped at its limit; older entries exist.
	More bool `json:"more"`
}

// List returns the entries of one agent, or of every agent (agentID 0).
func (s *Store) List(ws string, agentID int64) (Listing, error) {
	q, args := `SELECT `+columns+` FROM artifacts WHERE workspace_id = ?`, []any{ws}
	uq, uargs := `SELECT COALESCE(SUM(size), 0) FROM artifacts WHERE workspace_id = ?`, []any{ws}
	if agentID != 0 {
		q, uq = q+` AND agent_id = ?`, uq+` AND agent_id = ?`
		args, uargs = append(args, agentID), append(uargs, agentID)
	}
	out := Listing{Artifacts: []Artifact{}, Limits: s.limits}
	if err := s.db.QueryRow(uq, uargs...).Scan(&out.Used); err != nil {
		return out, err
	}
	rows, err := s.db.Query(q+` ORDER BY id DESC LIMIT ?`, append(args, maxList+1)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scan(rows)
		if err != nil {
			return out, err
		}
		out.Artifacts = append(out.Artifacts, a)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Artifacts) > maxList {
		out.Artifacts, out.More = out.Artifacts[:maxList], true
	}
	for i := range out.Artifacts {
		s.fill(&out.Artifacts[i]) // after the rows are read: the file reads do not hold the query open
	}
	return out, nil
}

// Count is how many entries an agent has.
func (s *Store) Count(ws string, agentID int64) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM artifacts WHERE workspace_id = ? AND agent_id = ?`, ws, agentID).Scan(&n)
	return n, err
}

// Open returns an entry and its file, for streaming a download. The caller
// closes the file.
func (s *Store) Open(ws string, id int64) (Artifact, *os.File, error) {
	a, err := s.Get(ws, id)
	if err != nil {
		return Artifact{}, nil, err
	}
	f, err := os.Open(s.path(a))
	if err != nil {
		return Artifact{}, nil, fmt.Errorf("artifact #%d (%s): %w", id, a.Name, err)
	}
	return a, f, nil
}

// Page is one piece of an entry's content. A reader that wants the whole
// file asks again at NextOffset until More is false; nothing is cut off
// without saying so.
type Page struct {
	Artifact
	Offset     int64  `json:"offset"`
	Length     int64  `json:"length"`     // bytes of the file in this page
	NextOffset int64  `json:"nextOffset"` // where the next page starts (the file's size when More is false)
	More       bool   `json:"more"`
	Encoding   string `json:"encoding"` // "utf-8" for text, "base64" for anything else
	Content    string `json:"content"`
}

// ReadPage reads length bytes of the entry from offset (limit 0: PageDefault;
// at most PageMax). Text is returned as text and a page ends on a character
// boundary; other files are returned as base64. agentID, when not 0, must be
// the entry's agent.
func (s *Store) ReadPage(ws string, agentID, id, offset, limit int64) (Page, error) {
	a, err := s.Get(ws, id)
	if err != nil {
		return Page{}, err
	}
	if agentID != 0 && a.AgentID != agentID {
		return Page{}, fmt.Errorf("%w: artifact #%d of agent #%d", apperr.NotFound, id, agentID)
	}
	if limit <= 0 {
		limit = PageDefault
	}
	limit = min(limit, PageMax)
	if offset < 0 || offset > a.Size {
		return Page{}, fmt.Errorf("%w: offset %d is outside the file (%d bytes)", apperr.Invalid, offset, a.Size)
	}
	f, err := os.Open(s.path(a))
	if err != nil {
		return Page{}, fmt.Errorf("artifact #%d (%s): %w", id, a.Name, err)
	}
	defer f.Close()
	// Text reads up to 3 bytes more, to find where the last character ends.
	want := min(limit+3, a.Size-offset)
	buf := make([]byte, want)
	if _, err := f.ReadAt(buf, offset); err != nil && !errors.Is(err, io.EOF) {
		return Page{}, err
	}
	p := Page{Artifact: a, Offset: offset}
	end := min(limit, want)
	if a.Text {
		p.Encoding = "utf-8"
		if offset < a.Size && !utf8.RuneStart(buf[0]) {
			return Page{}, fmt.Errorf("%w: offset %d is inside a character; start at 0 or at a previous page's next_offset", apperr.Invalid, offset)
		}
		if offset+end < a.Size {
			for end > 0 && !utf8.RuneStart(buf[end]) {
				end--
			}
			if end == 0 { // a limit smaller than one character: take that character
				end = 1
				for end < int64(len(buf)) && !utf8.RuneStart(buf[end]) {
					end++
				}
			}
		}
		p.Content = string(buf[:end])
	} else {
		p.Encoding = "base64"
		p.Content = base64.StdEncoding.EncodeToString(buf[:end])
	}
	p.Length, p.NextOffset = end, offset+end
	p.More = p.NextOffset < a.Size
	return p, nil
}

// Delete removes an entry and its bytes. Only the owner does this (the page
// binds it; no agent tool reaches it).
func (s *Store) Delete(ws string, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.Get(ws, id)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM artifacts WHERE workspace_id = ? AND id = ?`, ws, id); err != nil {
		return err
	}
	ev, err := eventlog.Append(tx, ws, 0, EventDeleted, map[string]int64{"id": id, "agentId": a.AgentID}, s.now())
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	os.Remove(s.path(a))
	s.publish(ev)
	return nil
}

// human writes a size for an error message.
func human(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

// ---- the page's service ------------------------------------------------------

// Service is what the page calls: the owner's view of the trays. The page
// downloads and previews through the HTTP handler (Handler), which streams.
type Service struct{ s *Store }

// NewService binds a store for the page.
func NewService(s *Store) *Service { return &Service{s: s} }

// ListRequest names a workspace and, optionally, one agent.
type ListRequest struct {
	WorkspaceID string `json:"workspaceId"`
	AgentID     int64  `json:"agentId"` // 0: every agent
}

// List returns the entries, newest first.
func (v *Service) List(req ListRequest) (Listing, error) {
	return v.s.List(req.WorkspaceID, req.AgentID)
}

// Delete removes an entry for good. The page asks first.
func (v *Service) Delete(workspaceID string, id int64) error { return v.s.Delete(workspaceID, id) }
