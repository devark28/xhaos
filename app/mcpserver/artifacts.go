package mcpserver

import (
	"context"
	"time"

	"github.com/devark28/xhaos/app/artifact"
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
	Text      bool      `json:"text"` // read_artifact returns text as text; other files as base64
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
}

func viewArtifact(a artifact.Artifact) artifactView {
	return artifactView{ID: a.ID, Agent: a.AgentID, Name: a.Name, Version: a.Version, Type: a.Type, Size: a.Size, Text: a.Text, SHA256: a.SHA256, CreatedAt: a.CreatedAt}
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
}

func (s *Server) readArtifact(_ context.Context, id identity, in readArtifactIn) (any, error) {
	a, err := s.agent(id.Workspace, in.Agent)
	if err != nil {
		return nil, err
	}
	p, err := s.d.Artifacts.ReadPage(id.Workspace, a.ID, in.ID, in.Offset, in.Limit)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"artifact": viewArtifact(p.Artifact), "encoding": p.Encoding, "offset": p.Offset, "length": p.Length,
		"next_offset": p.NextOffset, "more": p.More, "content": p.Content,
	}, nil
}
