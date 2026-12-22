package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/artifact"
	"github.com/devark28/xhaos/app/imagefile"
)

// The agents' artifact trays (package artifact), read-only here: an agent
// fills its tray, the owner (and a token with the read scope) reads it, and
// only the owner's page deletes.

type artifactView struct {
	ID        int64     `json:"id"`
	Agent     int64     `json:"agent"`
	Name      string    `json:"name"`
	Version   int       `json:"version"`
	Type      string    `json:"type"`
	Size      int64     `json:"size"`
	Text      bool      `json:"text"`  // read_artifact returns text as text; other files as base64
	Image     string    `json:"image"` // PNG, JPEG, GIF or WebP: read_artifact returns it as an image; empty for any other file
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

func viewArtifact(a artifact.Artifact) artifactView {
	return artifactView{ID: a.ID, Agent: a.AgentID, Name: a.Name, Version: a.Version, Type: a.Type, Size: a.Size, Text: a.Text, Image: a.Image, SHA256: a.SHA256, CreatedAt: a.CreatedAt}
}

type listArtifactsIn struct {
	Agent int64 `json:"agent" jsonschema:"the agent's number (#N)"`
}

func (s *Server) listArtifacts(_ context.Context, id identity, in listArtifactsIn) (any, error) {
	a, err := s.agent(id.Workspace, in.Agent)
	if err != nil {
		return nil, err
	}
	l, err := s.d.Artifacts.List(id.Workspace, a.ID)
	if err != nil {
		return nil, err
	}
	out := make([]artifactView, 0, len(l.Artifacts))
	for _, e := range l.Artifacts {
		out = append(out, viewArtifact(e))
	}
	return map[string]any{"agent": a.ID, "artifacts": out, "used_bytes": l.Used, "max_file_bytes": l.Limits.MaxFile, "max_agent_bytes": l.Limits.MaxAgent, "more": l.More}, nil
}

type readArtifactIn struct {
	Agent  int64 `json:"agent" jsonschema:"the agent's number (#N)"`
	ID     int64 `json:"id" jsonschema:"the artifact's id (from list_artifacts)"`
	Offset int64 `json:"offset,omitempty" jsonschema:"byte offset to start at (default 0): pass the previous page's next_offset"`
	Limit  int64 `json:"limit,omitempty" jsonschema:"bytes in this page (default 40000, at most 100000)"`
	Raw    bool  `json:"raw,omitempty" jsonschema:"for a picture: page its bytes as base64, like any other file, instead of getting it as an image"`
}

// withImage is a result that carries a picture besides its JSON: the MCP
// endpoint sends the picture as an image block (the text is the JSON); a
// caller that only has text (the supervisor chat) gets the JSON alone.
type withImage struct {
	value any
	image imagefile.Image
	plain any // what a caller without images gets instead of value
}

func (w *withImage) MarshalJSON() ([]byte, error) { return json.Marshal(w.value) }

// maxImageRead is the largest picture read_artifact sends as an image,
// the same as read_file takes (imagefile.MaxFileBytes).
const maxImageRead = imagefile.MaxFileBytes

func (s *Server) readArtifact(_ context.Context, id identity, in readArtifactIn) (any, error) {
	a, err := s.agent(id.Workspace, in.Agent)
	if err != nil {
		return nil, err
	}
	e, err := s.d.Artifacts.Get(id.Workspace, in.ID)
	if err != nil {
		return nil, err
	}
	if e.AgentID != a.ID {
		return nil, fmt.Errorf("%w: artifact #%d of agent #%d", apperr.NotFound, in.ID, a.ID)
	}
	var why string
	if e.Image != "" && !in.Raw && in.Offset == 0 && in.Limit == 0 {
		// A picture comes back as a picture, shrunk as read_file shrinks one
		// (imagefile.Limits); only when that is not possible does it page.
		shown, err := s.imageOf(id.Workspace, e)
		if err == nil {
			return shown, nil
		}
		why = "could not be returned as an image (" + err.Error() + "), so it is paged as base64 instead"
	}
	p, err := s.d.Artifacts.ReadPage(id.Workspace, a.ID, in.ID, in.Offset, in.Limit)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"artifact": viewArtifact(p.Artifact), "encoding": p.Encoding, "offset": p.Offset, "length": p.Length,
		"next_offset": p.NextOffset, "more": p.More, "content": p.Content,
	}
	if why != "" {
		out["note"] = e.Name + " " + why
	}
	return out, nil
}

// imageOf reads a picture entry whole and prepares it for a model.
func (s *Server) imageOf(ws string, e artifact.Artifact) (*withImage, error) {
	if e.Size > maxImageRead {
		return nil, fmt.Errorf("%s is %.1f MB; the most an image can be is %d MB", e.Name, float64(e.Size)/(1<<20), maxImageRead>>20)
	}
	_, f, err := s.d.Artifacts.Open(ws, e.ID)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxImageRead+1))
	if err != nil {
		return nil, err
	}
	img, err := imagefile.Prepare(e.Name, data)
	if err != nil {
		return nil, err
	}
	note := "The picture is attached as an image."
	if img.Changed {
		note = "The picture is attached as an image, shrunk from " + fmt.Sprintf("%d×%d px to %d×%d px", img.FromWidth, img.FromHeight, img.Width, img.Height) + "; pass raw to page the original bytes."
	}
	plain := map[string]any{"artifact": viewArtifact(e), "more": false,
		"note": e.Name + " is a picture and this caller cannot be shown pictures; pass raw to page its bytes as base64"}
	return &withImage{image: img, plain: plain, value: map[string]any{
		"artifact": viewArtifact(e), "encoding": "image", "width": img.Width, "height": img.Height, "bytes_sent": len(img.Data), "more": false, "note": note,
	}}, nil
}
