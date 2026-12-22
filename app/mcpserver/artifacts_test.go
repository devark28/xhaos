package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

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

func TestReadArtifactReturnsAPictureAsAnImage(t *testing.T) {
	e := setup(t, false, false)
	a, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "pic", WorkspaceID: ws, Title: "Shooter"})
	if err != nil {
		t.Fatal(err)
	}
	var small bytes.Buffer
	if err := png.Encode(&small, image.NewRGBA(image.Rect(0, 0, 8, 6))); err != nil {
		t.Fatal(err)
	}
	var wide bytes.Buffer // wider than a model is sent: shrunk
	if err := png.Encode(&wide, image.NewRGBA(image.Rect(0, 0, 3000, 100))); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"small.dat": small.Bytes(), "wide.png": wide.Bytes()} { // the name does not matter
		if _, err := e.s.ArtifactFiles.Write(ws, a.ID, name, data); err != nil {
			t.Fatal(err)
		}
	}
	cs := e.connect(t, e.token(t, "reader", mcpserver.ScopeRead))
	list := ok(t, cs, "list_artifacts", map[string]any{"agent": a.ID})
	ids := map[string]float64{}
	for _, it := range list["artifacts"].([]any) {
		m := it.(map[string]any)
		if m["image"] != "image/png" {
			t.Errorf("list: %v", m)
		}
		ids[m["name"].(string)] = m["id"].(float64)
	}
	read := func(args map[string]any) (*sdk.CallToolResult, map[string]any) {
		res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "read_artifact", Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("read_artifact %v: %v %+v", args, err, res)
		}
		var meta map[string]any
		for _, c := range res.Content {
			if tc, ok := c.(*sdk.TextContent); ok {
				if err := json.Unmarshal([]byte(tc.Text), &meta); err != nil {
					t.Fatal(err)
				}
			}
		}
		return res, meta
	}
	images := func(res *sdk.CallToolResult) (out []*sdk.ImageContent) {
		for _, c := range res.Content {
			if ic, ok := c.(*sdk.ImageContent); ok {
				out = append(out, ic)
			}
		}
		return out
	}

	res, meta := read(map[string]any{"agent": a.ID, "id": ids["small.dat"]})
	got := images(res)
	if len(got) != 1 || got[0].MIMEType != "image/png" || !bytes.Equal(got[0].Data, small.Bytes()) || meta["encoding"] != "image" || meta["width"] != 8.0 {
		t.Errorf("small picture: %d images, %v", len(got), meta)
	}
	res, meta = read(map[string]any{"agent": a.ID, "id": ids["wide.png"]})
	got = images(res)
	if len(got) != 1 {
		t.Fatalf("wide picture: %d images, %v", len(got), meta)
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(got[0].Data)); err != nil || cfg.Width > 1568 || meta["width"].(float64) > 1568 {
		t.Errorf("wide picture not shrunk: %v %v", cfg, meta)
	}
	// raw pages the original bytes as base64, with no image.
	res, meta = read(map[string]any{"agent": a.ID, "id": ids["small.dat"], "raw": true})
	chunk, err := base64.StdEncoding.DecodeString(meta["content"].(string))
	if len(images(res)) != 0 || err != nil || !bytes.Equal(chunk, small.Bytes()) || meta["encoding"] != "base64" {
		t.Errorf("raw: %d images, %v, %v", len(images(res)), err, meta["encoding"])
	}
}
