package workflow

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/auth"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// webhook.received (docs 4.4, 13.5): an outside program (CI, a deploy tool)
// POSTs JSON to a workflow's inbox link. The link is public, so it is the one
// way in that has no session; what keeps it safe is the same design as a
// published channel (package channel):
//
//   - one link and one secret per workflow and inbox name:
//     /xhaos/webhook/<workspace>/<workflow id>/<name>, with the secret in an
//     `Authorization: Bearer` header (never in the address, which is logged);
//   - the secret is random (192 bits), shown once, and only its SHA-256 is
//     kept; asking for a new one replaces it at once;
//   - a wrong or missing secret, an unknown link, and a link nobody made are
//     refused with the same answer, and counted per address and slowed down
//     like sign-in attempts;
//   - the body is JSON, at most MaxEmitBytes, and is untrusted data (it is
//     read as event.body, never run); at most MaxEmitsPerMinute a minute per
//     link;
//   - it starts runs of that one workflow only, and only while it is on.

// WebhookPrefix is where inbox links take requests (see auth.WebhookPrefix).
const WebhookPrefix = auth.WebhookPrefix

const webhookSchema = `
CREATE TABLE IF NOT EXISTS workflow_webhooks (
	workspace_id TEXT NOT NULL,
	slug         TEXT NOT NULL,
	name         TEXT NOT NULL,
	pass_hash    TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	PRIMARY KEY (workspace_id, slug, name)
);`

const secretPrefix = "xhw_"

// WebhookNamePattern is what an inbox name looks like.
var WebhookNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

func hashSecret(p string) string { s := sha256.Sum256([]byte(p)); return hex.EncodeToString(s[:]) }

// WebhookPath is the link of one inbox.
func WebhookPath(ws, slug, name string) string {
	return WebhookPrefix + ws + "/" + slug + "/" + name
}

// WebhookLink is one inbox of a workflow, as the page shows it.
type WebhookLink struct {
	// Name is the entry's `name`.
	Name string `json:"name"`
	// Path is the link; Made says whether it has a secret yet (shown once, so not here).
	Path string `json:"path"`
	Made bool   `json:"made"`
	// CreatedAt is when the secret was made.
	CreatedAt time.Time `json:"createdAt,omitempty"`
}

// WebhookSecret is what a new secret returns: this once.
type WebhookSecret struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Passphrase string `json:"passphrase"`
}

// WebhookRequest names one inbox of one workflow.
type WebhookRequest struct {
	WorkspaceID string `json:"workspaceId"`
	ID          int64  `json:"id"`
	Name        string `json:"name"`
}

// webhookNames are the inbox names a workflow's text listens at (its
// webhook.received entries and its waits for one).
func webhookNames(w *Workflow) []string {
	var out []string
	seen := map[string]bool{}
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, c := range w.Parts {
		switch {
		case c.Kind == "event" && c.Type == WebhookReceived:
			add(strString(c.Data["name"]))
		case c.Kind == "action" && c.Type == "wait" && strString(plainWith(c)["event"]) == WebhookReceived:
			add(strString(plainWith(c)["name"]))
		}
	}
	return out
}

// Webhooks lists the inboxes of a workflow.
func (s *Service) Webhooks(ws string, id int64) ([]WebhookLink, error) {
	r, err := getRow(s.db, ws, id)
	if err != nil {
		return nil, err
	}
	w := Parse(r.Text).Workflow
	out := []WebhookLink{}
	if w == nil {
		return out, nil
	}
	for _, n := range webhookNames(w) {
		l := WebhookLink{Name: n, Path: WebhookPath(ws, r.Slug, n)}
		var at string
		if s.db.QueryRow(`SELECT created_at FROM workflow_webhooks WHERE workspace_id = ? AND slug = ? AND name = ?`, ws, r.Slug, n).Scan(&at) == nil {
			l.Made, l.CreatedAt = true, sqlitedb.ParseStamp(at)
		}
		out = append(out, l)
	}
	return out, nil
}

// NewWebhookSecret makes the secret of an inbox (or replaces it: the old one
// stops working at once) and returns it, this once.
func (s *Service) NewWebhookSecret(req WebhookRequest) (WebhookSecret, error) {
	r, err := getRow(s.db, req.WorkspaceID, req.ID)
	if err != nil {
		return WebhookSecret{}, err
	}
	name := strings.TrimSpace(req.Name)
	w := Parse(r.Text).Workflow
	if w == nil || !contains(webhookNames(w), name) {
		return WebhookSecret{}, fmt.Errorf("%w: %q is not the name of a webhook.received entry of %s", apperr.Invalid, name, r.Slug)
	}
	if !WebhookNamePattern.MatchString(name) {
		return WebhookSecret{}, fmt.Errorf("%w: an inbox name is lowercase letters, digits, - and _ (at most 40 characters)", apperr.Invalid)
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return WebhookSecret{}, err
	}
	pass := secretPrefix + base64.RawURLEncoding.EncodeToString(raw)
	if _, err := s.db.Exec(`INSERT INTO workflow_webhooks (workspace_id, slug, name, pass_hash, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, slug, name) DO UPDATE SET pass_hash = excluded.pass_hash, created_at = excluded.created_at`,
		req.WorkspaceID, r.Slug, name, hashSecret(pass), sqlitedb.Stamp(s.now())); err != nil {
		return WebhookSecret{}, err
	}
	return WebhookSecret{Name: name, Path: WebhookPath(req.WorkspaceID, r.Slug, name), Passphrase: pass}, nil
}

// DropWebhook takes an inbox off its link: its secret stops working.
func (s *Service) DropWebhook(req WebhookRequest) error {
	r, err := getRow(s.db, req.WorkspaceID, req.ID)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM workflow_webhooks WHERE workspace_id = ? AND slug = ? AND name = ?`, req.WorkspaceID, r.Slug, strings.TrimSpace(req.Name))
	return err
}

var errSecret = errors.New("wrong or missing secret, or no such inbox")

// checkSecret says whether pass is the secret of the inbox.
func checkSecret(db *sql.DB, ws, slug, name, pass string) error {
	var stored string
	err := db.QueryRow(`SELECT pass_hash FROM workflow_webhooks WHERE workspace_id = ? AND slug = ? AND name = ?`, ws, slug, name).Scan(&stored)
	if err != nil {
		stored = hashSecret("no such inbox") // the same work and the same answer
	}
	if subtle.ConstantTimeCompare([]byte(stored), []byte(hashSecret(pass))) != 1 || err != nil {
		return errSecret
	}
	return nil
}

// Receive takes a webhook that passed its secret: it logs it and starts the
// runs of its workflow.
func (e *Engine) Receive(ws, slug, name string, body any) (EmitResult, error) {
	data, err := payload(body)
	if err != nil {
		return EmitResult{}, err
	}
	if !e.emitAllowed(ws, WebhookReceived+"/"+slug+"/"+name) {
		return EmitResult{}, fmt.Errorf("%w: %d webhooks a minute is the most one inbox takes", ErrTooMany, MaxEmitsPerMinute)
	}
	ev := hook.Event{ID: newEventID(), Kind: WebhookReceived, WorkspaceID: ws, At: e.Now(), Data: map[string]any{"name": name, "body": data, "workflow": slug}}
	if e.hooks != nil {
		ev = e.hooks.RecordAlways(ev)
	}
	row, err := getRowBySlug(e.db, ws, slug)
	if err != nil {
		return EmitResult{}, err
	}
	started := e.dispatchEvent(ev, func(r Row, _ *Part) bool { return r.ID == row.ID })
	res := EmitResult{EventID: ev.ID, Name: name, Runs: started.Runs, Refused: started.Refused}
	if res.Runs == nil {
		res.Runs = []int64{}
	}
	res.Message = fmt.Sprintf("logged, %d runs started", len(res.Runs))
	return res, nil
}

// Webhooks serves the inbox links:
//
//	POST /xhaos/webhook/<workspace>/<workflow id>/<name>   with the JSON as the body
//
// and "Authorization: Bearer <secret>".
func (e *Engine) Webhooks() http.Handler {
	var limits auth.Limiter
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, WebhookPrefix), "/")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			replyJSON(w, http.StatusNotFound, map[string]string{"error": "use " + WebhookPrefix + "<workspace>/<workflow id>/<name>"})
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			replyJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST the JSON"})
			return
		}
		addr := auth.ClientAddr(r)
		if d := limits.Wait(addr, time.Now()); d > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(d.Seconds())+1))
			replyJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many wrong secrets; wait and try again", "retryAfter": int(d.Seconds()) + 1})
			return
		}
		pass, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if err := checkSecret(e.db, parts[0], parts[1], parts[2], strings.TrimSpace(pass)); err != nil {
			limits.Fail(addr, time.Now())
			replyJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
			return
		}
		limits.Clear(addr)
		raw, err := io.ReadAll(io.LimitReader(r.Body, MaxEmitBytes+1))
		if err != nil || len(raw) > MaxEmitBytes {
			replyJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": fmt.Sprintf("a webhook body is at most %d KB", MaxEmitBytes>>10)})
			return
		}
		var body any
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				replyJSON(w, http.StatusBadRequest, map[string]string{"error": "the body must be JSON"})
				return
			}
		}
		res, err := e.Receive(parts[0], parts[1], parts[2], body)
		if err != nil {
			replyJSON(w, statusOf(err), map[string]string{"error": err.Error()})
			return
		}
		replyJSON(w, http.StatusAccepted, res)
	})
}
