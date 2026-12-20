package provider

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/sqlitedb"
)

// Whether a model takes images is not something a provider reports, so it is
// a per-model setting with a memory. The owner may say yes or no; on auto
// (the default) images are sent, and when the provider refuses one because
// the model cannot take images, that is recorded (learned) and later images
// to that model are replaced by a note without being tried.

// Image settings of a model.
const (
	ImagesAuto = "auto" // try, and learn from a refusal
	ImagesYes  = "yes"  // always send, whatever was learned
	ImagesNo   = "no"   // never send
)

// ModelImages is one model's image setting and what was learned about it.
type ModelImages struct {
	Setting string `json:"setting"` // ImagesAuto, ImagesYes or ImagesNo
	// Learned is "no" once the provider refused an image for this model; empty
	// until then. It matters only on auto.
	Learned   string    `json:"learned,omitempty"`
	LearnedAt time.Time `json:"learnedAt,omitzero"`
}

// Sends reports whether images should be sent to the model.
func (m ModelImages) Sends() bool {
	switch m.Setting {
	case ImagesYes:
		return true
	case ImagesNo:
		return false
	}
	return m.Learned != "no"
}

// Why says in a few words why an image is not sent, for the note the model
// reads; empty when it is sent.
func (m ModelImages) Why() string {
	switch {
	case m.Sends():
		return ""
	case m.Setting == ImagesNo:
		return "the owner set this model to not take images"
	}
	return "this model does not take images (the provider refused one)"
}

const imagesSchema = `
CREATE TABLE IF NOT EXISTS model_images (
	workspace_id TEXT NOT NULL,
	provider_id  TEXT NOT NULL,
	model        TEXT NOT NULL,
	setting      TEXT NOT NULL DEFAULT 'auto',
	learned      TEXT NOT NULL DEFAULT '',
	learned_at   TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (workspace_id, provider_id, model)
);`

// Images is a model's image setting; a model with none is on auto and has
// learned nothing.
func (st *Store) Images(ws, providerID, model string) (ModelImages, error) {
	m := ModelImages{Setting: ImagesAuto}
	var at string
	err := st.db.QueryRow(`SELECT setting, learned, learned_at FROM model_images WHERE workspace_id = ? AND provider_id = ? AND model = ?`,
		ws, providerID, model).Scan(&m.Setting, &m.Learned, &at)
	if err != nil && !isNoRows(err) {
		return ModelImages{Setting: ImagesAuto}, err
	}
	m.LearnedAt = sqlitedb.ParseStamp(at)
	return m, nil
}

// imagesOf lists the models of a provider that have a setting or learned something.
func (st *Store) imagesOf(ws, providerID string) (map[string]ModelImages, error) {
	rows, err := st.db.Query(`SELECT model, setting, learned, learned_at FROM model_images WHERE workspace_id = ? AND provider_id = ?`, ws, providerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[string]ModelImages
	for rows.Next() {
		var model, at string
		var m ModelImages
		if err := rows.Scan(&model, &m.Setting, &m.Learned, &at); err != nil {
			return nil, err
		}
		m.LearnedAt = sqlitedb.ParseStamp(at)
		if out == nil {
			out = map[string]ModelImages{}
		}
		out[model] = m
	}
	return out, rows.Err()
}

// LearnNoImages records that the provider refused an image for the model. The
// owner's setting is kept; the first refusal's date is kept too.
func (st *Store) LearnNoImages(ws, providerID, model string) error {
	_, err := st.db.Exec(`INSERT INTO model_images (workspace_id, provider_id, model, setting, learned, learned_at) VALUES (?, ?, ?, 'auto', 'no', ?)
		ON CONFLICT(workspace_id, provider_id, model) DO UPDATE SET learned = 'no',
			learned_at = CASE WHEN model_images.learned = 'no' THEN model_images.learned_at ELSE excluded.learned_at END`,
		ws, providerID, model, sqlitedb.Stamp(time.Now()))
	return err
}

// tidy drops a model's row once it says nothing (auto, nothing learned).
func (st *Store) tidy(ws, providerID, model string) {
	st.db.Exec(`DELETE FROM model_images WHERE workspace_id = ? AND provider_id = ? AND model = ? AND setting = 'auto' AND learned = ''`, ws, providerID, model)
}

// SetImages sets whether a model takes images: "auto", "yes" or "no". What
// was learned is kept (see ResetImages).
func (s *Service) SetImages(workspaceID, providerID, model, setting string) (Provider, error) {
	if setting != ImagesAuto && setting != ImagesYes && setting != ImagesNo {
		return Provider{}, fmt.Errorf("%w: accepts images is auto, yes or no", apperr.Invalid)
	}
	if err := s.modelOf(workspaceID, providerID, &model); err != nil {
		return Provider{}, err
	}
	if _, err := s.st.db.Exec(`INSERT INTO model_images (workspace_id, provider_id, model, setting) VALUES (?, ?, ?, ?)
		ON CONFLICT(workspace_id, provider_id, model) DO UPDATE SET setting = excluded.setting`, workspaceID, providerID, model, setting); err != nil {
		return Provider{}, err
	}
	s.st.tidy(workspaceID, providerID, model)
	return s.one(workspaceID, providerID)
}

// ResetImages forgets what was learned about a model's images: the next image
// is tried again. The setting stays.
func (s *Service) ResetImages(workspaceID, providerID, model string) (Provider, error) {
	if err := s.modelOf(workspaceID, providerID, &model); err != nil {
		return Provider{}, err
	}
	if _, err := s.st.db.Exec(`UPDATE model_images SET learned = '', learned_at = '' WHERE workspace_id = ? AND provider_id = ? AND model = ?`,
		workspaceID, providerID, model); err != nil {
		return Provider{}, err
	}
	s.st.tidy(workspaceID, providerID, model)
	return s.one(workspaceID, providerID)
}

// modelOf checks the provider exists and the model is a name.
func (s *Service) modelOf(ws, providerID string, model *string) error {
	if *model = strings.TrimSpace(*model); *model == "" {
		return fmt.Errorf("%w: name a model", apperr.Invalid)
	}
	if _, _, err := scan(s.st.db.QueryRow(selectProvider+` WHERE workspace_id = ? AND id = ?`, ws, providerID)); err != nil {
		if isNoRows(err) {
			return fmt.Errorf("%w: provider %q", apperr.NotFound, providerID)
		}
		return err
	}
	return nil
}

// one is a provider as clients see it, with its image settings.
func (s *Service) one(ws, id string) (Provider, error) {
	p, _, err := scan(s.st.db.QueryRow(selectProvider+` WHERE workspace_id = ? AND id = ?`, ws, id))
	if err != nil {
		return p, err
	}
	p.Images, err = s.st.imagesOf(ws, id)
	return p, err
}

func isNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }
