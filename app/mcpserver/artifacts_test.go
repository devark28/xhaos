package mcpserver_test

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/mcpserver"
)

func TestArtifactsListAndReadInPages(t *testing.T) {
	e := setup(t, false, false)
	a, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "art", WorkspaceID: ws, Title: "Writer"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "art2", WorkspaceID: ws, Title: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("héllo wörld\n", 20_000) // 260 KB: several pages, with multi-byte characters
	md, err := e.s.ArtifactFiles.Write(ws, a.ID, "report.md", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	bin := bytes.Repeat([]byte{0, 1, 2, 255, 254}, 50_000) // 250 KB of binary
	zip, err := e.s.ArtifactFiles.Write(ws, a.ID, "data.zip", bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.ArtifactFiles.Write(ws, other.ID, "other.txt", []byte("not yours")); err != nil {
		t.Fatal(err)
	}
	cs := e.connect(t, e.token(t, "reader", mcpserver.ScopeRead))

	list := ok(t, cs, "list_artifacts", map[string]any{"agent": a.ID})
	items := list["artifacts"].([]any)
	if len(items) != 2 {
		t.Fatalf("list: %v", list)
	}
	first := items[0].(map[string]any) // newest first
	if first["name"] != "data.zip" || first["text"] != false || int64(first["size"].(float64)) != int64(len(bin)) {
		t.Errorf("newest entry: %v", first)
	}

	// Text read page by page comes back whole, with no cut character.
	var got strings.Builder
	var offset float64
	pages := 0
	for {
		p := ok(t, cs, "read_artifact", map[string]any{"agent": a.ID, "id": md.ID, "offset": offset, "limit": 100_000})
		if p["encoding"] != "utf-8" {
			t.Fatalf("encoding: %v", p["encoding"])
		}
		got.WriteString(p["content"].(string))
		pages++
		if p["more"] != true {
			break
		}
		offset = p["next_offset"].(float64)
	}
	if got.String() != text || pages < 3 {
		t.Errorf("text read in %d pages: %d of %d bytes, equal %v", pages, got.Len(), len(text), got.String() == text)
	}

	// A binary file is base64, and paged the same way.
	var raw []byte
	offset = 0
	for {
		p := ok(t, cs, "read_artifact", map[string]any{"agent": a.ID, "id": zip.ID, "offset": offset})
		chunk, err := base64.StdEncoding.DecodeString(p["content"].(string))
		if err != nil || p["encoding"] != "base64" {
			t.Fatalf("binary page: %v %v", err, p["encoding"])
		}
		raw = append(raw, chunk...)
		if p["more"] != true {
			break
		}
		offset = p["next_offset"].(float64)
	}
	if !bytes.Equal(raw, bin) {
		t.Errorf("binary read back %d of %d bytes", len(raw), len(bin))
	}

	// An entry is only readable through its own agent; a bad offset is an error, not a short read.
	if _, isErr := call(t, cs, "read_artifact", map[string]any{"agent": other.ID, "id": md.ID}); !isErr {
		t.Error("read another agent's artifact")
	}
	if _, isErr := call(t, cs, "read_artifact", map[string]any{"agent": a.ID, "id": md.ID, "offset": 1 << 40}); !isErr {
		t.Error("read past the end")
	}
	// The MCP tools only read: there is no tool to write or delete.
	for _, n := range toolNames(t, e.connect(t, e.token(t, "all", mcpserver.Scopes...))) {
		if strings.Contains(n, "artifact") && n != "list_artifacts" && n != "read_artifact" {
			t.Errorf("unexpected artifact tool %s", n)
		}
	}
}
