// Package tool defines the tools agents can call and runs them inside a
// workspace root. It does not decide whether a call may run: run asks the
// policy gate first, and only an allowed call reaches Execute.
package tool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/devark28/xhaos/app/imagefile"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/sandbox"
)

// Effects, from least to most dangerous.
const (
	Read  = policy.EffectRead  // reads inside the root
	Write = policy.EffectWrite // changes files inside the root
	Exec  = policy.EffectExec  // runs a shell command (can do anything the server user can)
	// Contact opens a channel to agents outside the caller's family.
	Contact = policy.EffectContact
	// Model is an agent switching its own provider and model: always asks.
	Model = policy.EffectModel
	// Net reaches the web (package web).
	Net = policy.EffectNet
	// Delete removes an element of the owner's own drawing from a board.
	Delete = policy.EffectDelete
	// Artifact puts a file in the agent's artifact tray (outside the project).
	Artifact = policy.EffectArtifact
)

const (
	maxOutput    = 30_000 // bytes of tool output returned to the model
	maxReadLines = 2000
	maxMatches   = 200
	bashTimeout  = 2 * time.Minute
)

// Call is a validated tool call, ready for the gate and for Execute.
type Call struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Effect  string `json:"effect"`
	Summary string `json:"summary"`           // path or command, for the owner
	Preview string `json:"preview,omitempty"` // diff of a write, shown before approval
	Commit  bool   `json:"commit,omitempty"`  // a git commit or push
	// Secrets a bash call asks for (names; package secret gives the values).
	Secrets []string `json:"secrets,omitempty"`
	// Skills a bash call asks for: their folders, read-only ($SKILL_<NAME>).
	Skills []string `json:"skills,omitempty"`
	// Args is the raw input of a call handled outside this package (MCP).
	Args  json.RawMessage `json:"-"`
	input input
}

type input struct {
	Path      string   `json:"path"`
	Offset    int      `json:"offset"`
	Limit     int      `json:"limit"`
	Pattern   string   `json:"pattern"`
	Content   *string  `json:"content"`
	OldString string   `json:"old_string"`
	NewString string   `json:"new_string"`
	Command   string   `json:"command"`
	Secrets   []string `json:"secrets"`
	Skills    []string `json:"skills"`
}

var str = map[string]any{"type": "string"}

// Specs lists the tools, in a fixed order so the prompt prefix stays stable.
func Specs() []llm.Tool {
	return []llm.Tool{
		{Name: "list_dir", Description: "List a directory inside the workspace (one level; directories end with /). Path is relative to the workspace root; empty means the root.",
			Schema: llm.ToolSchema{Properties: map[string]any{"path": str}}},
		{Name: "read_file", Description: "Read a file inside the workspace. A text file returns numbered lines: offset is the first line (1-based), limit the number of lines (default 2000). A PNG, JPEG, GIF or WebP image (found by its bytes, not its name) is shown to you as an image, so you can check a screenshot yourself; it may also be in your $TMPDIR (give its absolute path or $TMPDIR/name). For images: " + imagefile.Limits() + ". If your model cannot take images, you are told so in the result.",
			Schema: llm.ToolSchema{Properties: map[string]any{"path": str, "offset": map[string]any{"type": "integer"}, "limit": map[string]any{"type": "integer"}}, Required: []string{"path"}}},
		{Name: "search", Description: "Search file contents inside the workspace with a Go regular expression. Returns path:line: text for each match (at most 200). Skips .git and node_modules. path narrows the search to a directory or file.",
			Schema: llm.ToolSchema{Properties: map[string]any{"pattern": str, "path": str}, Required: []string{"pattern"}}},
		{Name: "write_file", Description: "Create or overwrite a file inside the workspace with content. Parent directories are created. The user may review it first.",
			Schema: llm.ToolSchema{Properties: map[string]any{"path": str, "content": str}, Required: []string{"path", "content"}}},
		{Name: "edit_file", Description: "Replace old_string with new_string in a file inside the workspace. old_string must occur exactly once; include enough surrounding lines to make it unique. The user may review it first.",
			Schema: llm.ToolSchema{Properties: map[string]any{"path": str, "old_string": str, "new_string": str}, Required: []string{"path", "old_string", "new_string"}}},
		{Name: "bash", Description: "Run a shell command with bash in the workspace root (2 minute timeout). Returns combined stdout and stderr and the exit code. The user may review it first. For logs, downloads and build output that don't belong in the project, use $TMPDIR: a private scratch folder for this project, kept between commands and cleared by the system; read it with bash (the file tools only reach the project). Never put such files in the project. To use secrets (see secrets_list), name them in `secrets` and refer to them as $NAME in the command: you never see their values, they are removed from the output, and such a command can reach only the secrets' hosts and cannot change the project (except .git). Build tools share one cache per project through environment variables (`env` shows them: CARGO_TARGET_DIR, UV_CACHE_DIR…), so two builds at once wait for each other; for a clean or separate build set the variable for that one command, e.g. `CARGO_TARGET_DIR=$TMPDIR/t cargo build`.",
			Schema: llm.ToolSchema{Properties: map[string]any{"command": str, "secrets": map[string]any{"type": "array", "items": str, "description": "Names of secrets to give this command as environment variables."},
				"skills": map[string]any{"type": "array", "items": str, "description": "Names of skills whose files this command uses (their scripts): each folder is $SKILL_<NAME>, read-only."}}, Required: []string{"command"}}},
		{Name: "ask_user", Description: "Ask the user (the person running this workspace) one or more questions and wait for the answers. Use it when you need a decision or information only they have; offer options when the likely answers are known (they can always write their own). Your turn pauses until they answer; the answers come back as this tool's result.",
			Schema: llm.ToolSchema{Properties: askSpec, Required: []string{"questions"}}},
	}
}

var effects = map[string]string{"list_dir": Read, "read_file": Read, "search": Read, "write_file": Write, "edit_file": Write, "bash": Exec, "ask_user": Ask}

// commitRE spots commands that commit or push, read as text; policy treats
// them separately (see commitsOrPushes).
var commitRE = regexp.MustCompile(`\bgit\b[^\n;&|]*\b(commit|push)\b`)

// commitsOrPushes reports whether a command line commits or pushes. It reads
// the shell words, so g'i't commit is a commit. The text check runs as well,
// so the answer is never weaker than commitRE alone. A word with spaces is
// read as a command line of its own (sh -c 'git commit …'), up to three levels.
func commitsOrPushes(line string, depth int) bool {
	line = JoinLines(line)
	if commitRE.MatchString(line) {
		return true
	}
	cmds, ok := SimpleCommands(line)
	if !ok {
		return commitRE.MatchString(strings.NewReplacer(`'`, "", `"`, "", `\`, "", `$`, "").Replace(line))
	}
	for _, words := range cmds {
		for i, w := range words {
			if w != "git" && !strings.HasSuffix(w, "/git") {
				continue
			}
			for _, a := range words[i+1:] {
				if a == "commit" || a == "push" {
					return true
				}
			}
		}
		if depth < 3 {
			for _, w := range words {
				if strings.ContainsAny(w, " \t") && commitsOrPushes(w, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

// Prepare validates a model's tool call against root. The error is meant for
// the model: it says what was wrong so the next attempt can fix it.
func Prepare(root string, c llm.ToolCall) (Call, error) {
	call := Call{ID: c.ID, Name: c.Name, Effect: effects[c.Name]}
	if call.Effect == "" {
		return call, fmt.Errorf("unknown tool %q", c.Name)
	}
	if c.Name == "ask_user" {
		return prepareAsk(call, c.Input)
	}
	dec := json.NewDecoder(bytes.NewReader(c.Input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&call.input); err != nil {
		return call, fmt.Errorf("invalid input for %s: %v", c.Name, err)
	}
	in := &call.input
	need := func(field, v string) error {
		if v == "" {
			return fmt.Errorf("%s needs %s", c.Name, field)
		}
		return nil
	}
	switch c.Name {
	case "bash":
		if err := need("command", strings.TrimSpace(in.Command)); err != nil {
			return call, err
		}
		call.Summary = in.Command
		call.Commit = commitsOrPushes(in.Command, 0)
		call.Effect = ClassifyCommand(Relative(root, in.Command)) // read, git, or exec; the project by its absolute path counts as inside
		if call.Effect == Read && GitDriverRisk(root, in.Command) {
			call.Effect = Exec // git diff/log/show would run a driver the project's config names
		}
		for _, s := range in.Secrets {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(call.Secrets, s) {
				call.Secrets = append(call.Secrets, s)
			}
		}
		for _, s := range in.Skills {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(call.Skills, s) {
				call.Skills = append(call.Skills, s)
			}
		}
		return call, nil
	case "search":
		if err := need("pattern", in.Pattern); err != nil {
			return call, err
		}
		if _, err := regexp.Compile(in.Pattern); err != nil {
			return call, fmt.Errorf("invalid pattern: %v", err)
		}
	case "read_file", "write_file", "edit_file":
		if err := need("path", in.Path); err != nil {
			return call, err
		}
	}
	var path string
	var err error
	if c.Name == "read_file" {
		// An image may also come from the agent's $TMPDIR, where screenshots go.
		var inTmp bool
		if path, inTmp, err = readTarget(root, in.Path); err == nil && inTmp && !isImageFile(path) {
			err = fmt.Errorf("%s is outside the workspace; read_file reads only images from $TMPDIR (use bash for other files there)", in.Path)
		}
	} else {
		path, err = Resolve(root, in.Path)
	}
	if err != nil {
		return call, err
	}
	if call.Effect == Write && insideGit(root, path) {
		// Hooks in .git run on commit: a file write must not plant one.
		return call, errors.New("files inside .git cannot be written; use git commands")
	}
	call.Summary = in.Path
	if c.Name == "search" {
		call.Summary = in.Pattern
		if in.Path != "" {
			call.Summary += " in " + in.Path
		}
	}
	switch c.Name {
	case "write_file":
		if in.Content == nil {
			return call, errors.New("write_file needs content")
		}
		old, _ := os.ReadFile(mustResolve(root, in.Path))
		call.Preview = diff(in.Path, string(old), *in.Content)
	case "edit_file":
		if in.OldString == "" {
			return call, errors.New("edit_file needs old_string; use write_file to create a file")
		}
		if in.OldString == in.NewString {
			return call, errors.New("old_string and new_string are the same")
		}
		data, err := os.ReadFile(mustResolve(root, in.Path))
		if err != nil {
			return call, fmt.Errorf("cannot read %s: %v", in.Path, errors.Unwrap(err))
		}
		if _, err := replaceOnce(string(data), in.OldString, in.NewString); err != nil {
			return call, err
		}
		call.Preview = diff(in.Path, in.OldString, in.NewString)
	}
	return call, nil
}

// Execute runs an allowed call. Errors are tool failures to report to the model.
func Execute(ctx context.Context, root string, call Call) (string, error) {
	return ExecuteIn(ctx, root, sandbox.Config{}, call)
}

// ExecuteIn runs a call; bash commands run under sb (package sandbox).
func ExecuteIn(ctx context.Context, root string, sb sandbox.Config, call Call) (string, error) {
	return ExecuteWith(ctx, root, sb, sandbox.Extra{}, call)
}

// ExecuteWith runs a call; a bash command gets extra (skills' folders).
func ExecuteWith(ctx context.Context, root string, sb sandbox.Config, extra sandbox.Extra, call Call) (string, error) {
	in := call.input
	switch call.Name {
	case "list_dir":
		return listDir(root, in.Path)
	case "read_file":
		return readFile(root, in.Path, in.Offset, in.Limit)
	case "search":
		return search(ctx, root, in.Path, in.Pattern)
	case "write_file":
		path, err := Resolve(root, in.Path)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(*in.Content), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("Wrote %s (%d bytes).", in.Path, len(*in.Content)), nil
	case "edit_file":
		path, err := Resolve(root, in.Path)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		// The file may have changed since approval; check again.
		out, err := replaceOnce(string(data), in.OldString, in.NewString)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(out), info.Mode().Perm()); err != nil {
			return "", err
		}
		return "Edited " + in.Path + ".", nil
	case "bash":
		if call.Effect == Read {
			// Every read-class command gets git's safe settings, whatever its
			// text: git can be named through quotes, a backslash or a variable,
			// so the raw text does not show that it runs git.
			extra.Env = append(slicesClip(extra.Env), gitSafeEnv(root)...)
		}
		return bash(ctx, root, sb, extra, in.Command)
	}
	return "", fmt.Errorf("unknown tool %q", call.Name)
}

// Resolve maps a workspace-relative path to an absolute one and rejects any
// path that leaves root, including through symlinks.
func Resolve(root, rel string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("workspace root: %w", err)
	}
	path := rel
	if !filepath.IsAbs(path) {
		path = filepath.Join(realRoot, rel)
	}
	path = filepath.Clean(path)
	// Resolve symlinks in the longest existing prefix; the rest is created later.
	existing, rest := path, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	if real, err := filepath.EvalSymlinks(existing); err == nil {
		path = filepath.Join(real, rest)
	}
	if path != realRoot && !strings.HasPrefix(path, realRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the workspace", rel)
	}
	return path, nil
}

// insideGit reports whether path is in the project's .git directory.
// insideGit reports whether path is inside a .git folder or is one, at the
// root or in any subfolder.
func insideGit(root, path string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realRoot, path)
	if err != nil {
		return false
	}
	// Any .git below the root counts: a repo in a subfolder has its own
	// hooks and config.
	return slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), ".git")
}

func mustResolve(root, rel string) string { p, _ := Resolve(root, rel); return p }

func replaceOnce(text, old, new string) (string, error) {
	switch n := strings.Count(text, old); n {
	case 1:
		return strings.Replace(text, old, new, 1), nil
	case 0:
		return "", errors.New("old_string was not found; read the file again and copy it exactly")
	default:
		return "", fmt.Errorf("old_string occurs %d times; include more surrounding lines", n)
	}
}

func listDir(root, rel string) (string, error) {
	path, err := Resolve(root, rel)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Name())
		if e.IsDir() {
			b.WriteString("/")
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return "(empty directory)", nil
	}
	return clip(b.String()), nil
}

func readFile(root, rel string, offset, limit int) (string, error) {
	path, inTmp, err := readTarget(root, rel)
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	// What is not text is named, never read as text: raw bytes would only
	// cost tokens. (A run gives an image to the model before it gets here.)
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if t := imagefile.Sniff(head); t != "" {
		return "", fmt.Errorf("%s is %s: an image is shown to the model only when an agent reads it, and this call is not one", rel, t)
	}
	if http.DetectContentType(head) == "application/pdf" {
		return "", fmt.Errorf("%s is a PDF, which read_file cannot read; make PNG pages of it (for example pdftoppm -png -r 100 -f 1 -l 1 in.pdf $TMPDIR/page in bash) and read those", rel)
	}
	if inTmp {
		return "", fmt.Errorf("%s is outside the workspace; read_file reads only images from $TMPDIR (use bash for other files there)", rel)
	}
	if offset < 1 {
		offset = 1
	}
	if limit <= 0 || limit > maxReadLines {
		limit = maxReadLines
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	var b strings.Builder
	n, shown := 0, 0
	for sc.Scan() {
		n++
		if n < offset || shown >= limit {
			continue
		}
		if bytes.IndexByte(sc.Bytes(), 0) >= 0 {
			return "", fmt.Errorf("%s looks like a binary file", rel)
		}
		fmt.Fprintf(&b, "%6d\t%s\n", n, sc.Text())
		shown++
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if n > offset-1+shown {
		fmt.Fprintf(&b, "… %d lines total; pass offset to read more.\n", n)
	}
	if b.Len() == 0 {
		return "(empty file)", nil
	}
	return clip(b.String()), nil
}

func search(ctx context.Context, root, rel, pattern string) (string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", err
	}
	base, err := Resolve(root, rel)
	if err != nil {
		return "", err
	}
	realRoot, _ := filepath.EvalSymlinks(root)
	var hits []string
	errStop := errors.New("stop")
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if name := d.Name(); path != base && (name == ".git" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil // unreadable or binary
		}
		relPath, _ := filepath.Rel(realRoot, path)
		for i, line := range strings.Split(string(data), "\n") {
			if re.MatchString(line) {
				if len(line) > 300 {
					line = line[:300] + "…"
				}
				hits = append(hits, fmt.Sprintf("%s:%d: %s", relPath, i+1, line))
				if len(hits) >= maxMatches {
					return errStop
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		return "", err
	}
	if len(hits) == 0 {
		return "No matches.", nil
	}
	out := strings.Join(hits, "\n")
	if len(hits) >= maxMatches {
		out += fmt.Sprintf("\n… stopped at %d matches; narrow the pattern or path.", maxMatches)
	}
	return clip(out), nil
}

// ExecuteSealed runs a bash call that holds secrets, in a sealed
// environment; scrub removes the values from what the model gets back.
func ExecuteSealed(ctx context.Context, root string, sb sandbox.Config, call Call, sealed sandbox.Sealed, scrub func(string) string) (string, error) {
	if call.Name != "bash" {
		return "", fmt.Errorf("only bash takes secrets")
	}
	ctx, cancel := context.WithTimeout(ctx, bashTimeout)
	defer cancel()
	cmd, cleanup, err := sb.CommandSealed(ctx, root, call.input.Command, sealed)
	if err != nil {
		return "", err
	}
	defer cleanup()
	out, err := runCommand(ctx, cmd)
	if err != nil {
		return scrub(out), errors.New(scrub(err.Error()))
	}
	return scrub(out), nil
}

func bash(ctx context.Context, root string, sb sandbox.Config, extra sandbox.Extra, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, bashTimeout)
	defer cancel()
	cmd, err := sb.Command(ctx, root, command, extra)
	if err != nil {
		return "", err
	}
	return runCommand(ctx, cmd)
}

// runCommand runs cmd (already bound to ctx and its timeout) and reports
// its output and exit status.
func runCommand(ctx context.Context, cmd *exec.Cmd) (string, error) {
	// Own process group, so stopping kills the command's children too
	// (otherwise `sleep` in `sleep 20; make` outlives a stop).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	text := clip(out.String())
	var exit *exec.ExitError
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return text, fmt.Errorf("timed out after %s\n%s", bashTimeout, text)
	case errors.As(err, &exit):
		return text, fmt.Errorf("exit code %d\n%s", exit.ExitCode(), text)
	case err != nil:
		return text, err
	}
	if text == "" {
		return "(no output, exit code 0)", nil
	}
	return text, nil
}

// Clip limits tool output to what the model is sent.
func Clip(s string) string { return clip(s) }

func clip(s string) string {
	if len(s) <= maxOutput {
		return s
	}
	return s[:maxOutput] + fmt.Sprintf("\n… output cut at %d of %d bytes.", maxOutput, len(s))
}

// diff is a minimal before/after view: removed lines, then added lines.
func diff(path, before, after string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", path, path)
	lines := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}
	for _, l := range lines(before) {
		b.WriteString("-" + l + "\n")
	}
	for _, l := range lines(after) {
		b.WriteString("+" + l + "\n")
	}
	return clip(b.String())
}

// readTarget is the file a read_file path names: inside root as for every
// tool, or else an absolute path in the project's $TMPDIR (inTmp), where
// agents put screenshots. "$TMPDIR/name" stands for that folder. The caller
// decides what may be read from $TMPDIR (only images).
func readTarget(root, rel string) (path string, inTmp bool, err error) {
	for _, prefix := range []string{"$TMPDIR", "${TMPDIR}"} {
		if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
			tmp, terr := sandbox.TempDir(root)
			if terr != nil {
				return "", false, terr
			}
			rel = tmp + strings.TrimPrefix(rel, prefix)
		}
	}
	path, err = Resolve(root, rel)
	if err == nil || !filepath.IsAbs(rel) {
		return path, false, err
	}
	tmp, terr := sandbox.TempDir(root)
	if terr != nil {
		return "", false, err
	}
	realTmp, terr := filepath.EvalSymlinks(tmp)
	if terr != nil {
		return "", false, err
	}
	// Symlinks are followed first: a link in $TMPDIR to elsewhere is elsewhere.
	real, rerr := filepath.EvalSymlinks(filepath.Clean(rel))
	if rerr != nil {
		return "", false, fmt.Errorf("cannot find %s", rel)
	}
	if real != realTmp && !strings.HasPrefix(real, realTmp+string(filepath.Separator)) {
		return "", false, fmt.Errorf("%s is outside the workspace and your $TMPDIR (%s)", rel, tmp)
	}
	return real, true, nil
}

// isImageFile reports whether the file at path is a PNG, JPEG, GIF or WebP by
// its first bytes.
func isImageFile(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	return imagefile.Sniff(head[:n]) != ""
}

// ReadImage is what a read_file call returns when it names an image: the
// image, shrunk to the limits of package imagefile. ok is false when the file
// is not an image, and the call is an ordinary text read. The path rules are
// those of Prepare: the workspace, or an image in the project's $TMPDIR.
func ReadImage(root string, call Call) (img imagefile.Image, ok bool, err error) {
	if call.Name != "read_file" {
		return img, false, nil
	}
	path, _, err := readTarget(root, call.input.Path)
	if err != nil {
		return img, false, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return img, false, fmt.Errorf("cannot open %s: %v", call.input.Path, errors.Unwrap(err))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return img, false, nil // a folder or a device: the text read says so
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	if imagefile.Sniff(head[:n]) == "" {
		return img, false, nil
	}
	if info.Size() > imagefile.MaxFileBytes {
		return img, true, fmt.Errorf("%s is %.1f MB; the most an image can be is %d MB", call.input.Path, float64(info.Size())/(1<<20), imagefile.MaxFileBytes>>20)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return img, true, err
	}
	data, err := io.ReadAll(io.LimitReader(f, imagefile.MaxFileBytes+1))
	if err != nil {
		return img, true, err
	}
	img, err = imagefile.Prepare(filepath.Base(path), data)
	return img, true, err
}
