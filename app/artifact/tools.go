package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/tool"
)

// WriteTool is the agent's one tray tool. There is no tool to list, edit or
// delete: what an agent saves is final.
const WriteTool = "artifact_write"

// Tools is the agent-side toolset (a function builds it, not a method, so
// binding Service to the page does not expose it).
type Tools struct {
	s *Store
	// Root is the calling agent's project folder; a file given by path is
	// read from it or from the agent's $TMPDIR (sandbox.TempDir of it).
	// Nil: only content can be saved.
	Root func(a agent.Agent) (string, error)
}

// NewTools makes the toolset over a store.
func NewTools(s *Store, root func(a agent.Agent) (string, error)) *Tools {
	return &Tools{s: s, Root: root}
}

func (t *Tools) Owns(name string) bool { return name == WriteTool }

// Catalog describes the tool for the Tools panel.
func (t *Tools) Catalog() []tool.Info {
	var out []tool.Info
	for _, spec := range t.Specs("") {
		out = append(out, tool.Info{Name: spec.Name, Description: spec.Description, Effect: tool.Artifact, Source: "artifacts", Audience: tool.Internal})
	}
	return out
}

func (t *Tools) Specs(string) []llm.Tool {
	str := map[string]any{"type": "string"}
	l := t.s.Limits()
	return []llm.Tool{{
		Name: WriteTool,
		Description: "Save a file into your artifact tray: an output the owner should download or keep (a report, an export, a generated image, a zip). " +
			"Give content (text) or path (a file in your project or your $TMPDIR, for binary files such as images and zips), not both; name defaults to the file's name when you give path. " +
			"What you save is final: you can never edit or delete an entry, and saving the same name again adds a new version beside the old one. " +
			"It works for read-only agents too, because the tray is not the workspace. It is NOT storage for your own working files, notes or scratch data: use your project, your $TMPDIR or memory_save for those, and save here only what the owner should receive, once it is done. " +
			fmt.Sprintf("Limits: %s per file, %s for all of your entries together; the owner can delete entries and raises the limits.", human(l.MaxFile), human(l.MaxAgent)),
		Schema: llm.ToolSchema{Properties: map[string]any{
			"name":    map[string]any{"type": "string", "description": "the file's name, such as report.md (a name, not a path)"},
			"content": map[string]any{"type": "string", "description": "the file's text"},
			"path":    str,
		}},
	}}
}

type input struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	Path    string `json:"path"`
}

func (t *Tools) Prepare(_ string, _ agent.Agent, c llm.ToolCall) (tool.Call, error) {
	call := tool.Call{ID: c.ID, Name: c.Name, Effect: tool.Artifact, Args: c.Input}
	var in input
	dec := json.NewDecoder(strings.NewReader(string(c.Input)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return call, fmt.Errorf("invalid input for %s: %v", c.Name, err)
	}
	if (in.Content == "") == (strings.TrimSpace(in.Path) == "") {
		return call, errors.New("artifact_write needs content or path (exactly one)")
	}
	name := in.Name
	if strings.TrimSpace(name) == "" && in.Path != "" {
		name = filepath.Base(in.Path)
	}
	name, err := CleanName(name)
	if err != nil {
		return call, err
	}
	if int64(len(in.Content)) > t.s.limits.MaxFile {
		return call, fmt.Errorf("%s is %s; the tray takes at most %s per file", name, human(int64(len(in.Content))), human(t.s.limits.MaxFile))
	}
	call.Summary = name
	return call, nil
}

func (t *Tools) Execute(_ context.Context, ws string, a agent.Agent, call tool.Call) (string, error) {
	var in input
	_ = json.Unmarshal(call.Args, &in)
	name := in.Name
	if strings.TrimSpace(name) == "" && in.Path != "" {
		name = filepath.Base(in.Path)
	}
	data := []byte(in.Content)
	if in.Path != "" {
		var err error
		if data, err = t.readFile(a, in.Path); err != nil {
			return "", err
		}
	}
	e, err := t.s.Write(ws, a.ID, name, data)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Saved artifact #%d %q (version %d, %s, %s) in your tray. It is final: you cannot change or delete it; save under the same name for a new version. The owner can download it.", e.ID, e.Name, e.Version, human(e.Size), e.Type), nil
}

// readFile reads the file path names: relative to the project or absolute,
// and inside the project or the agent's $TMPDIR after symlinks.
func (t *Tools) readFile(a agent.Agent, path string) ([]byte, error) {
	if t.Root == nil {
		return nil, errors.New("files cannot be read on this server; give content")
	}
	root, err := t.Root(a)
	if err != nil {
		return nil, fmt.Errorf("agent #%d has no project to read %s from; give content", a.ID, path)
	}
	tmp, err := sandbox.TempDir(root)
	if err != nil {
		return nil, err
	}
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, full)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(full))
	if err != nil {
		return nil, fmt.Errorf("cannot find %s", path)
	}
	inside := false
	for _, dir := range []string{root, tmp} {
		if d, err := filepath.EvalSymlinks(dir); err == nil && (real == d || strings.HasPrefix(real, d+string(filepath.Separator))) {
			inside = true
		}
	}
	if !inside {
		return nil, fmt.Errorf("%s is outside your project and your $TMPDIR (%s); copy the file into one of them", path, tmp)
	}
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %v", path, errors.Unwrap(err))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", path)
	}
	max := t.s.limits.MaxFile
	if info.Size() > max {
		return nil, fmt.Errorf("%s is %s; the tray takes at most %s per file", path, human(info.Size()), human(max))
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s is over %s; the tray takes at most that per file", path, human(max))
	}
	return data, nil
}
