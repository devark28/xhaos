package codexcli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/devark28/xhaos/app/sandbox"
)

// CommandEnv names the Codex program to run when the adapter sets none.
const CommandEnv = "XHAOS_CODEX_COMMAND"

const installHint = "Codex CLI is not installed for the user the Xhaos server runs as (no `codex` on PATH or in the usual install folders). " +
	"Install it with `npm install -g @openai/codex`, or set " + CommandEnv + " to its path."

const loggedOutHint = "Codex CLI has no usable login for the user the Xhaos server runs as. " +
	"Run `codex login` as that user (a ChatGPT sign-in)."

// installDirs are looked in after PATH: a service started by systemd or a
// launcher has a short PATH that carries none of them.
func installDirs(home string) []string {
	dirs := []string{"/usr/local/bin", "/opt/homebrew/bin"}
	if home != "" {
		for _, d := range []string{".local/bin", "bin", ".npm-global/bin", ".bun/bin", ".volta/bin"} {
			dirs = append([]string{filepath.Join(home, d)}, dirs...)
		}
	}
	return dirs
}

// resolve finds the program the way claudecli does, and refuses a program in
// a folder sandboxed commands can write: the server runs it outside the sandbox.
func resolve(command string, env []string) (string, error) {
	path, err := find(command, env)
	if err != nil {
		return "", err
	}
	if err := sandbox.CheckProgram(path); err != nil {
		return "", fmt.Errorf("Codex CLI: %w", err)
	}
	return path, nil
}

func find(command string, env []string) (string, error) {
	explicit := command != ""
	if command == "" {
		command = "codex"
	}
	if strings.ContainsRune(command, '/') {
		if info, err := os.Stat(command); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return command, nil
		}
		return "", ErrNotInstalled
	}
	if path, err := exec.LookPath(command); err == nil {
		return path, nil
	}
	if !explicit {
		for _, dir := range installDirs(envValue(env, "HOME")) {
			p := filepath.Join(dir, command)
			if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				return p, nil
			}
		}
	}
	return "", ErrNotInstalled
}

// workDir is the folder Codex runs in. Codex names its working directory in
// the prompt, so the same folder is used every turn (a new one would move the
// start of the prompt and miss the cache). It must be ours, in a shared temp folder.
func workDir() (string, error) {
	path := filepath.Join(os.TempDir(), fmt.Sprintf("xhaos-codex-%d", os.Getuid()))
	if ours(path) {
		return path, nil
	}
	if err := os.Mkdir(path, 0o700); err == nil && ours(path) {
		return path, nil
	}
	return "", fmt.Errorf("no private working folder for Codex at %s", path)
}

// ours reports a real directory owned by this user and closed to others.
func ours(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && info.Mode().Perm()&0o077 == 0
}

// rpcMsg is one JSON-RPC message from Codex: a response, a notification, or a
// request from Codex to us (a tool call). Only the fields Xhaos reads are kept.
type rpcMsg struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// proc is one running `codex app-server` and the JSON-RPC conversation on it.
type proc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	wmu    sync.Mutex
	nextID atomic.Int64

	pmu     sync.Mutex
	pending map[string]chan rpcMsg // responses, by request id
	closed  bool

	events   chan rpcMsg // notifications and requests from Codex, in order
	exited   chan struct{}
	stderr   ring
	killOnce sync.Once
	timedOut atomic.Bool
}

// kill ends Codex and everything it started: the whole process group goes.
func (p *proc) kill() {
	p.killOnce.Do(func() {
		if p.cmd.Process != nil {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		}
	})
}

// start runs the program. onLine is called for every line Codex writes, so an
// idle watchdog can be reset.
func start(program string, args, env []string, cwd string, onLine func()) (*proc, error) {
	cmd := exec.Command(program, args...)
	cmd.Dir, cmd.Env = cwd, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	p := &proc{cmd: cmd, stdin: stdin, pending: map[string]chan rpcMsg{}, events: make(chan rpcMsg, 1024), exited: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { // stderr: the last lines explain a failure
		defer readers.Done()
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			p.stderr.add(sc.Text())
		}
		_, _ = io.Copy(io.Discard, stderr)
	}()
	go func() {
		defer readers.Done()
		defer p.finish()
		br := bufio.NewReaderSize(stdout, 64<<10)
		for {
			line, err := br.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				onLine()
				p.dispatch(line)
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		readers.Wait() // Wait closes the pipes: only after everything is read
		_ = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

// dispatch hands a response to the call waiting for it; anything else goes to
// the events in the order Codex wrote it. A line that is not JSON is kept as
// stderr: it explains a failure, it is not a message.
func (p *proc) dispatch(line []byte) {
	var m rpcMsg
	if err := json.Unmarshal(line, &m); err != nil {
		p.stderr.add(string(bytes.TrimSpace(line)))
		return
	}
	if m.Method == "" && len(m.ID) > 0 {
		p.pmu.Lock()
		ch := p.pending[string(m.ID)]
		delete(p.pending, string(m.ID))
		p.pmu.Unlock()
		if ch != nil {
			ch <- m
		}
		return
	}
	p.events <- m
}

// finish runs when Codex's output ends: nothing more will be answered.
func (p *proc) finish() {
	p.pmu.Lock()
	p.closed = true
	for id, ch := range p.pending {
		close(ch)
		delete(p.pending, id)
	}
	p.pmu.Unlock()
	close(p.events)
}

// write sends one message, a request when id is set.
func (p *proc) write(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	_, err = p.stdin.Write(append(raw, '\n'))
	return err
}

// call sends a request and waits for its response. A closed output (Codex
// exited) returns errGone.
func (p *proc) call(method string, params any) (json.RawMessage, error) {
	id := p.nextID.Add(1)
	key := strconv.FormatInt(id, 10)
	ch := make(chan rpcMsg, 1)
	p.pmu.Lock()
	if p.closed {
		p.pmu.Unlock()
		return nil, errGone
	}
	p.pending[key] = ch
	p.pmu.Unlock()
	if err := p.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, errGone
	}
	m, ok := <-ch
	if !ok {
		return nil, errGone
	}
	if m.Error != nil {
		return nil, fmt.Errorf("Codex: %s", m.Error.Message)
	}
	return m.Result, nil
}

// reply answers a request from Codex with a result.
func (p *proc) reply(id json.RawMessage, result any) error {
	return p.write(map[string]any{"id": id, "result": result})
}

var errGone = errors.New("Codex stopped before the turn ended")

// ring keeps the last lines Codex wrote to stderr: the whole diagnosis of a
// failure that has no other message.
type ring struct {
	mu    sync.Mutex
	lines []string
}

func (r *ring) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lines = append(r.lines, line); len(r.lines) > 40 {
		r.lines = r.lines[1:]
	}
}

// tail is the lines joined, cut to a size fit for an error message.
func (r *ring) tail() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var parts []string
	for _, l := range r.lines {
		if l = strings.TrimSpace(l); l != "" {
			parts = append(parts, l)
		}
	}
	text := strings.Join(parts, " ")
	if len(text) > 400 {
		text = text[len(text)-400:]
	}
	if text == "" {
		return ""
	}
	return " (stderr: " + text + ")"
}
