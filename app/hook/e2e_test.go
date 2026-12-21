package hook_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/cmdenv"
	"github.com/devark28/xhaos/app/egress"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/retry"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/workspace"
)

const ws = workspace.DefaultID

// The test binary doubles as the sandbox helper, like the server binary.
func TestMain(m *testing.M) {
	sandbox.MaybeRun()
	egress.MaybeConnect()
	os.Exit(m.Run())
}

// model runs a script per prompt: the calls of the first reply, then "done".
type model struct {
	mu      sync.Mutex
	calls   map[string][]llm.ToolCall
	systems []string // each turn's system prompt
}

func (*model) Kind() string { return "fake" }
func (m *model) Stream(_ context.Context, _ llm.Credentials, t llm.Turn, onDelta func(string)) (llm.Result, error) {
	if t.Purpose == "title" || len(t.Messages) == 0 {
		return llm.Result{InputTokens: 1, OutputTokens: 1}, nil
	}
	m.mu.Lock()
	calls := m.calls[strings.TrimSpace(t.Messages[0].Text)]
	m.systems = append(m.systems, t.System)
	m.mu.Unlock()
	replies := 0
	for _, msg := range t.Messages {
		if msg.Role == "assistant" {
			replies++
		}
	}
	if replies == 0 && len(calls) > 0 {
		return llm.Result{Calls: calls, StopReason: "tool_use"}, nil
	}
	onDelta("done")
	return llm.Result{Text: "done", StopReason: "end_turn"}, nil
}
func (*model) Models(context.Context, llm.Credentials) ([]string, error) { return []string{"m1"}, nil }

func call(id, name string, input map[string]any) llm.ToolCall {
	raw, _ := json.Marshal(input)
	return llm.ToolCall{ID: id, Name: name, Input: raw}
}

type env struct {
	t       *testing.T
	s       *backend.Services
	m       *model
	root    string
	proj    project.Project
	mu      sync.Mutex
	state   map[int64]string
	log     []string
	pending []agent.DecideRequest // calls waiting for the owner; wait allows them
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// setup starts a server over a project that is a git repo with a Rust crate.
func setup(t *testing.T, options ...func(*backend.Options)) *env {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	git(t, root, "init", "-q", "-b", "main")
	write(t, filepath.Join(root, "Cargo.toml"), "[package]\nname = \"x\"\n")
	write(t, filepath.Join(root, "src/main.rs"), "fn main() {}\n")
	write(t, filepath.Join(root, ".gitignore"), "target/\n.worktrees/\n")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "init")

	e := &env{t: t, root: root, m: &model{calls: map[string][]llm.ToolCall{}}, state: map[int64]string{}}
	opts := backend.Options{
		Root:     root,
		Adapters: []llm.Adapter{retry.New(e.m)},
		Publish: func(ev eventlog.Event) {
			e.mu.Lock()
			e.log = append(e.log, ev.Kind+" "+string(ev.Data))
			if ev.Kind == agent.EventTool {
				var d agent.ToolData
				json.Unmarshal(ev.Data, &d)
				if d.State == agent.ToolPending {
					e.pending = append(e.pending, agent.DecideRequest{IdempotencyKey: fmt.Sprintf("d%d-%s", ev.AgentID, d.CallID), WorkspaceID: ws, AgentID: ev.AgentID, CallID: d.CallID, Allow: true})
				}
			}
			e.mu.Unlock()
			if ev.Kind == agent.EventStatus {
				var d agent.StatusData
				json.Unmarshal(ev.Data, &d)
				e.mu.Lock()
				e.state[ev.AgentID] = d.Status
				e.mu.Unlock()
			}
		},
	}
	for _, o := range options {
		o(&opts)
	}
	s, err := backend.Open(filepath.Join(t.TempDir(), "x.db"), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e.s = s
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}}); err != nil {
		t.Fatal(err)
	}
	ps, _ := s.Projects.Projects(ws)
	e.proj = ps[0]
	return e
}

func (e *env) wait(id int64, want string) {
	e.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		e.mu.Lock()
		got := e.state[id]
		todo := e.pending
		e.pending = nil
		e.mu.Unlock()
		if got == want {
			return
		}
		// The test stands in for the owner: every command is allowed.
		for _, d := range todo {
			if _, err := e.s.Agents.Decide(d); err != nil {
				e.t.Fatal(err)
			}
		}
	}
	e.mu.Lock()
	got := e.state[id]
	e.mu.Unlock()
	e.mu.Lock()
	log := strings.Join(e.log, "\n")
	e.mu.Unlock()
	e.t.Fatalf("agent #%d never reached %q (is %q)\n%s", id, want, got, log)
}

func (e *env) flush() {
	e.t.Helper()
	if !e.s.HookEngine.Flush(15 * time.Second) {
		e.t.Fatal("the hook engine did not settle")
	}
}

var auto = &policy.Policy{Access: "rw", Review: "auto", Commit: "allowed"}

// agentWith starts an agent whose script is the calls, and waits for it to complete.
func (e *env) agentWith(prompt string, pol *policy.Policy, calls ...llm.ToolCall) agent.Agent {
	e.t.Helper()
	e.m.mu.Lock()
	e.m.calls[prompt] = calls
	e.m.mu.Unlock()
	a, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: prompt, WorkspaceID: ws, Prompt: prompt, Provider: "f", Model: "m1", Policy: pol})
	if err != nil {
		e.t.Fatal(err)
	}
	e.wait(a.ID, agent.StatusComplete)
	return a
}

func (e *env) runs() []hook.Run {
	e.t.Helper()
	l, err := e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws})
	if err != nil {
		e.t.Fatal(err)
	}
	return l.Runs
}

// agentTerminated runs the hook's event once, for a fresh agent.
func (e *env) agentTerminated(n int) {
	e.t.Helper()
	e.terminate(e.agentWith(fmt.Sprintf("run %d", n), auto))
}

func (e *env) terminate(a agent.Agent) {
	e.t.Helper()
	if _, err := e.s.Agents.Terminate(agent.ControlRequest{IdempotencyKey: "t" + a.Title, WorkspaceID: ws, AgentID: a.ID}); err != nil {
		e.t.Fatal(err)
	}
	e.wait(a.ID, agent.StatusTerminated)
	e.flush()
}

// The case the feature exists for: an agent ends, and only the caches of the
// worktrees it created are removed.
func TestTerminatedAgentLosesOnlyItsWorktreeCaches(t *testing.T) {
	e := setup(t)
	wtA1, wtA2 := filepath.Join(e.root, ".worktrees/a1"), filepath.Join(e.root, ".worktrees/a2")
	wtB := filepath.Join(e.root, ".worktrees/b")
	a := e.agentWith("agent a", auto,
		call("1", "bash", map[string]any{"command": "git worktree add -q -b a1 .worktrees/a1 && cd .worktrees && git worktree add -q -b a2 a2"}),
		call("2", "write_file", map[string]any{"path": ".worktrees/a1/notes.txt", "content": "notes\n"}),
	)
	b := e.agentWith("agent b", auto, call("1", "bash", map[string]any{"command": "git worktree add -q -b b .worktrees/b"}))
	if !exists(wtA1) || !exists(wtA2) || !exists(wtB) {
		t.Fatal("the agents did not make their worktrees")
	}
	// A hand-made worktree and the main checkout, which no agent made.
	wtHand := filepath.Join(e.root, ".worktrees/hand")
	git(t, e.root, "worktree", "add", "-q", "-b", "hand", wtHand)

	// Builds happened everywhere.
	for _, d := range []string{wtA1, wtA2, wtB, wtHand, e.root} {
		write(t, filepath.Join(d, "target/debug/big.bin"), strings.Repeat("x", 1000))
	}
	write(t, filepath.Join(wtA1, "src/main.rs"), "fn main() { /* uncommitted */ }\n")

	if _, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentTerminated, Action: hook.ActionCleanCaches, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Completing is not enough to lose a cache: follow-ups are common.
	e.flush()
	if !exists(filepath.Join(wtA1, "target")) {
		t.Fatal("an agent that merely completed lost its caches")
	}

	e.terminate(a)

	if exists(filepath.Join(wtA1, "target")) || exists(filepath.Join(wtA2, "target")) {
		t.Errorf("the terminated agent's worktree caches stayed: %+v", e.runs())
	}
	for _, keep := range []string{
		filepath.Join(wtB, "target/debug/big.bin"), // another agent's worktree
		filepath.Join(wtHand, "target/debug/big.bin"),
		filepath.Join(e.root, "target/debug/big.bin"),
		filepath.Join(wtA1, "notes.txt"),
		filepath.Join(wtA1, "src/main.rs"),
		filepath.Join(wtA2, "Cargo.toml"),
	} {
		if !exists(keep) {
			t.Errorf("%s was removed", keep)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(wtA1, "src/main.rs")); !strings.Contains(string(b), "uncommitted") {
		t.Error("an uncommitted edit was lost")
	}
	runs := e.runs()
	if len(runs) != 1 || runs[0].Status != hook.RunOK || runs[0].BytesFreed != 2000 || runs[0].Event != hook.AgentTerminated || runs[0].AgentID != a.ID {
		t.Fatalf("log = %+v", runs)
	}
	log, _ := e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws})
	if log.BytesFreed != 2000 {
		t.Errorf("total freed = %d", log.BytesFreed)
	}

	// Ending the other agent cleans its own worktree, and only that.
	e.terminate(b)
	if exists(filepath.Join(wtB, "target")) {
		t.Error("agent b's cache stayed")
	}
	if !exists(filepath.Join(wtHand, "target")) || !exists(filepath.Join(e.root, "target")) {
		t.Error("a worktree nobody's agent made was cleaned")
	}
}

func TestIdleHookWaitsThenCleansAndActivityCancelsIt(t *testing.T) {
	e := setup(t)
	wt := filepath.Join(e.root, ".worktrees/a")
	a := e.agentWith("idle agent", auto, call("1", "bash", map[string]any{"command": "git worktree add -q -b a .worktrees/a"}))
	write(t, filepath.Join(wt, "target/x"), "12345")

	h, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentIdle, AfterSecs: 24 * 3600, Action: hook.ActionCleanCaches, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	// The agent had already completed: its timer is set from its last activity.
	pending, _ := e.s.Timers.Pending("hook.idle")
	if len(pending) != 1 || time.Until(pending[0].Due) < 23*time.Hour || time.Until(pending[0].Due) > 24*time.Hour+time.Minute {
		t.Fatalf("pending timers = %+v", pending)
	}
	if n, _ := e.s.Timers.Fire(time.Now().Add(time.Hour)); n != 0 {
		t.Fatalf("fired %d timers after an hour", n)
	}
	e.flush()
	if !exists(filepath.Join(wt, "target")) {
		t.Fatal("cleaned before the agent had been idle that long")
	}

	// New work cancels the rest.
	if _, err := e.s.Agents.Message(agent.MessageRequest{IdempotencyKey: "m1", WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: "again"}); err != nil {
		t.Fatal(err)
	}
	e.wait(a.ID, agent.StatusComplete)
	e.flush()
	// It rested again: a fresh timer, a full day from now.
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if p, _ := e.s.Timers.Pending("hook.idle"); len(p) == 1 && time.Until(p[0].Due) > 23*time.Hour {
			break
		}
	}
	if n, _ := e.s.Timers.Fire(time.Now().Add(25 * time.Hour)); n != 1 {
		t.Fatalf("fired %d timers after a day", n)
	}
	e.flush()
	if exists(filepath.Join(wt, "target")) {
		t.Errorf("not cleaned after a day idle: %+v", e.runs())
	}
	runs := e.runs()
	if len(runs) != 1 || runs[0].Event != hook.AgentIdle || runs[0].BytesFreed != 5 || runs[0].HookID != h.ID {
		t.Fatalf("log = %+v", runs)
	}

	// A terminated agent's pending timers are gone with it.
	e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, ID: h.ID, Event: hook.AgentIdle, AfterSecs: 3600, Action: hook.ActionCleanCaches, Enabled: true})
	e.terminate(a)
	if p, _ := e.s.Timers.Pending("hook.idle"); len(p) != 0 {
		t.Errorf("timers left after termination: %+v", p)
	}
}

func TestSharedWorktreeIsKeptWhileAnotherAgentLives(t *testing.T) {
	e := setup(t)
	wt := filepath.Join(e.root, ".worktrees/shared")
	a := e.agentWith("first", auto, call("1", "bash", map[string]any{"command": "git worktree add -q -b shared .worktrees/shared"}))
	// The second agent records the same worktree (it ran the same add on it, e.g. after a prune).
	b := e.agentWith("second", auto, call("1", "bash", map[string]any{"command": "git worktree add -q -f .worktrees/shared shared"}))
	_ = b
	write(t, filepath.Join(wt, "target/x"), "1")
	e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentTerminated, Action: hook.ActionCleanCaches, Enabled: true})
	e.terminate(a)
	if !exists(filepath.Join(wt, "target")) {
		t.Fatalf("cleaned a worktree a live agent also made: %+v", e.runs())
	}
	if r := e.runs(); len(r) != 1 || !strings.Contains(r[0].Message, "still alive") {
		t.Fatalf("log = %+v", r)
	}
}

// approvedCommand saves a command hook on kind and turns it on the way the
// owner does: the switch, with the command approved.
func (e *env) approvedCommand(kind, command string) hook.Hook {
	e.t.Helper()
	h, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: kind, Action: hook.ActionCommand, Command: command, Enabled: true})
	if err != nil {
		e.t.Fatal(err)
	}
	if h, err = e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true, Approve: true}); err != nil || !h.Enabled || !h.Approved {
		e.t.Fatalf("turn on: %+v %v", h, err)
	}
	return h
}

func TestCommandHookRunsApprovedCommandWithEventInEnvironmentOnly(t *testing.T) {
	e := setup(t)
	// A title that would run if it reached the shell as text.
	a := e.agentWith("$(touch pwned) `touch pwned2`", auto)
	out := filepath.Join(e.root, "hook-out.txt")
	cmd := `printf '%s|%s|%s|%s\n' "$XHAOS_EVENT" "$XHAOS_AGENT" "$XHAOS_PROJECT_ROOT" "$XHAOS_AGENT_TITLE" > hook-out.txt`
	// Asked to be on, a new command is off and unapproved: the switch and the
	// approval are one thing.
	h, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentTerminated, Action: hook.ActionCommand, Command: cmd, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if h.Approved || h.Enabled {
		t.Fatalf("a new command is on or approved without the owner turning it on: %+v", h)
	}
	e.terminate(a)
	if exists(out) {
		t.Fatal("an unapproved command ran")
	}
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("an off hook logged runs: %+v", r)
	}

	// The switch needs the approval of the command shown.
	if _, err := e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true}); err == nil {
		t.Fatal("turning on an unapproved command worked without approval")
	}
	if h, err = e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true, Approve: true}); err != nil || !h.Approved || !h.Enabled {
		t.Fatalf("turn on: %+v %v", h, err)
	}
	b := e.agentWith("plain title", auto)
	e.terminate(b)
	got, _ := os.ReadFile(out)
	want := "agent.terminated|" + itoa(b.ID) + "|" + e.root + "|plain title\n"
	if string(got) != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
	for _, f := range []string{"pwned", "pwned2"} {
		if exists(filepath.Join(e.root, f)) {
			t.Fatalf("the agent's title ran as code (%s)", f)
		}
	}
	runs := e.runs()
	if runs[0].Status != hook.RunOK || runs[0].AgentID != b.ID {
		t.Fatalf("log = %+v", runs)
	}

	// Editing the command turns the hook off and takes the approval away.
	h2, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, ID: h.ID, Event: hook.AgentTerminated, Action: hook.ActionCommand, Command: cmd + " # edited", Enabled: true})
	if err != nil || h2.Approved || h2.Enabled {
		t.Fatalf("an edited command stayed on or approved: %+v %v", h2, err)
	}
	// Saving the same command again (a rename) keeps the approval, and the
	// switch the form sent.
	h3, _ := e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true, Approve: true})
	h4, _ := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, ID: h.ID, Name: "renamed", Event: hook.AgentTerminated, Action: hook.ActionCommand, Command: cmd + " # edited", Enabled: true})
	h5, _ := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, ID: h.ID, Name: "renamed", Event: hook.AgentTerminated, Action: hook.ActionCommand, Command: cmd + " # edited", Enabled: false})
	if !h3.Approved || !h4.Approved || !h4.Enabled || !h5.Approved || h5.Enabled {
		t.Fatalf("approval or switch lost without a change: %+v %+v %+v", h3, h4, h5)
	}
	// Turning it off keeps the approval, so turning it on again needs none.
	if h6, err := e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true}); err != nil || !h6.Enabled {
		t.Fatalf("turn on again: %+v %v", h6, err)
	}
}

func TestCommandHookGetsNoMoreThanTheAgent(t *testing.T) {
	e := setup(t)
	ro := &policy.Policy{Access: "ro", Review: "manual", Commit: "blocked"}
	a := e.agentWith("read only agent", ro)
	e.approvedCommand(hook.AgentTerminated, "touch written.txt")
	e.terminate(a)
	if exists(filepath.Join(e.root, "written.txt")) {
		t.Fatal("a read-only agent's hook wrote to the project")
	}
	if r := e.runs(); len(r) != 1 || r[0].Status != hook.RunSkipped || !strings.Contains(r[0].Message, "read-only") {
		t.Fatalf("log = %+v", r)
	}
}

func TestCommandHookRunsInTheSandbox(t *testing.T) {
	if sandbox.ABI() == 0 {
		t.Skip("no Landlock in this kernel")
	}
	e := setup(t, func(o *backend.Options) { o.Sandbox = sandbox.Auto })
	var dbFile string
	e.s.DB().QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&dbFile)
	dataDir := filepath.Dir(dbFile)
	a := e.agentWith("sandboxed", auto)
	cmd := "ls " + dataDir + " > data.txt 2>&1; echo inside > project.txt"
	e.approvedCommand(hook.AgentTerminated, cmd)
	e.terminate(a)
	if b, _ := os.ReadFile(filepath.Join(e.root, "project.txt")); string(b) != "inside\n" {
		t.Fatalf("the hook could not write to its project: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(e.root, "data.txt")); !strings.Contains(string(b), "Permission denied") || strings.Contains(string(b), "x.db") {
		t.Fatalf("the hook could read Xhaos's data folder: %q", b)
	}
}

func projectCache(e *env) string {
	var dbFile string
	e.s.DB().QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&dbFile)
	return sandbox.Config{Cache: filepath.Join(filepath.Dir(dbFile), "sandbox")}.ProjectCache(e.root)
}

func setEnvLines(e *env, project int64, lines string) {
	e.t.Helper()
	if _, err := e.s.CommandEnv.SetCommandEnvironment(cmdenv.SetRequest{WorkspaceID: ws, ProjectID: project, Lines: lines}); err != nil {
		e.t.Fatal(err)
	}
}

// A new database has no preset: no hook, no lines, no folder in the cache list.
func TestANewInstallHasNoCommandEnvironment(t *testing.T) {
	e := setup(t)
	set, err := e.s.Hooks.Hooks(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Hooks) != 0 || set.Settings.BuildCapGB != hook.DefaultBuildCapGB {
		t.Fatalf("%+v", set)
	}
	for _, c := range set.Settings.Caches {
		if strings.HasPrefix(c.Path, hook.ProjectCachePrefix) {
			t.Fatalf("a project cache folder is listed by default: %+v", c)
		}
	}
	if o, err := e.s.CommandEnv.CommandEnvironment(ws); err != nil || o.Every != "" || len(o.Projects) != 0 {
		t.Fatalf("%+v %v", o, err)
	}
}

// Hooks are every When × every In × every Action: nothing is held back for a
// special case (the old "Set environment variables" kind is gone).
func TestEveryEventTakesEveryAction(t *testing.T) {
	e := setup(t)
	for _, k := range hook.Kinds {
		for _, action := range []string{hook.ActionCommand, hook.ActionCleanCaches} {
			req := hook.SaveRequest{WorkspaceID: ws, Event: k.Kind, Action: action}
			if k.Delay {
				req.AfterSecs = 60
			}
			if action == hook.ActionCommand {
				req.Command = "true"
			}
			if _, err := e.s.Hooks.Save(req); err != nil {
				t.Errorf("%s + %s: %v", k.Kind, action, err)
			}
		}
	}
	if _, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: "command.starting", Action: hook.ActionCleanCaches}); err == nil {
		t.Error("the retired command.starting event was accepted")
	}
	if _, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentCreated, Action: "set_env"}); err == nil {
		t.Error("the retired set_env action was accepted")
	}
}

// The agent's very first command already has the variables: nothing queues.
func TestCommandEnvironmentReachesTheAgentsCommands(t *testing.T) {
	for _, v := range []string{"MY_CACHE", "MY_LABEL", "OTHER"} {
		t.Setenv(v, "") // the server's own values must not decide the test
	}
	e := setup(t)
	setEnvLines(e, 0, "MY_CACHE=$XHAOS_PROJECT_CACHE/mine\nMY_LABEL=a${XHAOS_AGENT}-p$XHAOS_PROJECT-$HOME-$NOPE-${XHAOS_AGENT")
	cmd := `printf '[%s][%s]\n' "$MY_CACHE" "$MY_LABEL" >> env.txt; (MY_CACHE=own; printf '<%s>\n' "$MY_CACHE" >> env.txt); env MY_CACHE=x sh -c 'printf "{%s}\n" "$MY_CACHE"' >> env.txt`
	a := e.agentWith("env agent", auto, call("1", "bash", map[string]any{"command": cmd}))
	cache := projectCache(e)
	got, _ := os.ReadFile(filepath.Join(e.root, "env.txt"))
	want := fmt.Sprintf("[%s/mine][a%d-p%d-$HOME-$NOPE-${XHAOS_AGENT]\n<own>\n{x}\n", cache, a.ID, e.proj.ID)
	if string(got) != want {
		t.Fatalf("env = %q, want %q", got, want)
	}
	if !exists(cache) {
		t.Error("the project cache folder was not made")
	}
	// Nothing is logged per command.
	if runs := e.runs(); len(runs) != 0 {
		t.Fatalf("log = %+v", runs)
	}

	// The project's own list wins for a name both set; the other names stay.
	setEnvLines(e, e.proj.ID, "MY_CACHE=second\nOTHER=$XHAOS_PROJECT_ROOT")
	os.Remove(filepath.Join(e.root, "env.txt"))
	e.agentWith("env agent two", auto, call("1", "bash", map[string]any{"command": `printf '[%s][%s][%s]' "$MY_CACHE" "$OTHER" "$MY_LABEL" > env.txt`}))
	if got, _ := os.ReadFile(filepath.Join(e.root, "env.txt")); !strings.HasPrefix(string(got), "[second]["+e.root+"][a") {
		t.Fatalf("two lists: %q", got)
	}

	// Edited, it applies at the next command; emptied, it adds nothing.
	setEnvLines(e, e.proj.ID, "")
	setEnvLines(e, 0, "MY_CACHE=edited")
	e.agentWith("env agent three", auto, call("1", "bash", map[string]any{"command": `printf '[%s][%s]' "$MY_CACHE" "$MY_LABEL" > env.txt`}))
	if got, _ := os.ReadFile(filepath.Join(e.root, "env.txt")); string(got) != "[edited][]" {
		t.Fatalf("after editing: %q", got)
	}
	// Command hooks get the same names as real variables, the cache folder too.
	e.approvedCommand(hook.AgentTerminated, `printf '%s' "$XHAOS_PROJECT_CACHE" > hookcache.txt`)
	e.terminate(e.agentWith("hook agent", auto))
	if got, _ := os.ReadFile(filepath.Join(e.root, "hookcache.txt")); string(got) != cache {
		t.Fatalf("XHAOS_PROJECT_CACHE in a command hook = %q, want %q", got, cache)
	}
}

func TestCommandEnvironmentRefusesWhatWeakensTheSandbox(t *testing.T) {
	e := setup(t)
	for _, line := range []string{"PATH=/x", "path=/x", "HOME=/x", "TMPDIR=/x", "LD_PRELOAD=/x", "DYLD_INSERT_LIBRARIES=/x", "XHAOS_SANDBOX=0", "HTTPS_PROXY=x", "no_proxy=",
		"GIT_CONFIG_GLOBAL=/x", "SSH_AUTH_SOCK=/x", "BASH_ENV=/x", "XDG_CACHE_HOME=/x", "SKILL_X=/x", "A-B=x", "=x", "just words"} {
		_, err := e.s.CommandEnv.SetCommandEnvironment(cmdenv.SetRequest{WorkspaceID: ws, Lines: "GOOD=1\n" + line})
		if !errors.Is(err, apperr.Invalid) {
			t.Errorf("%q was accepted (%v)", line, err)
		}
	}
	if _, err := e.s.CommandEnv.SetCommandEnvironment(cmdenv.SetRequest{WorkspaceID: ws, Lines: "A=1\nA=2"}); err == nil {
		t.Error("a name set twice in one list was accepted")
	}
	if o, _ := e.s.CommandEnv.CommandEnvironment(ws); o.Every != "" || len(o.Projects) != 0 {
		t.Fatalf("nothing should be saved: %+v", o)
	}
}

// legacyHook inserts a 0.2.1 "Set environment variables" hook.
func legacyHook(t *testing.T, e *env, project int64, name string, on bool, vars ...cmdenv.EnvVar) {
	t.Helper()
	raw, _ := json.Marshal(vars)
	if _, err := e.s.DB().Exec(`INSERT INTO hooks (workspace_id, project_id, name, event, action, env, enabled, created_at) VALUES (?, ?, ?, 'command.starting', 'set_env', ?, ?, '2026-12-20 00:00:00')`,
		ws, project, name, string(raw), map[bool]int{true: 1, false: 0}[on]); err != nil {
		t.Fatal(err)
	}
}

// An upgrade from 0.2.0: the workspace shared the Rust target (the old
// switch, on unless turned off) and now has the equivalent line, once.
func TestOldSharedTargetBecomesALineOnce(t *testing.T) {
	e := setup(t)
	db := e.s.DB()
	old := func(share int) {
		for _, q := range []string{`DELETE FROM hooks`, `DELETE FROM hook_settings`, `DELETE FROM hook_migrations`, `DELETE FROM command_env`} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`INSERT INTO hook_settings (workspace_id, caches, share_target, target_cap_gb) VALUES (?, '', ?, 30)`, ws, share); err != nil {
			t.Fatal(err)
		}
	}
	old(1)
	for i := 0; i < 2; i++ { // the second start changes nothing
		if err := hook.Migrate(db); err != nil {
			t.Fatal(err)
		}
	}
	set, err := e.s.Hooks.Hooks(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Hooks) != 0 {
		t.Fatalf("a hook was made: %+v", set.Hooks)
	}
	o, _ := e.s.CommandEnv.CommandEnvironment(ws)
	if o.Every != "# Share one build folder per project\nCARGO_TARGET_DIR=$XHAOS_PROJECT_CACHE/cargo-target" || len(o.Projects) != 0 {
		t.Fatalf("lines = %+v", o)
	}
	if set.Settings.BuildCapGB != 30 || len(set.Settings.Caches) != len(hook.DefaultCaches)+1 || set.Settings.Caches[len(hook.DefaultCaches)].Path != "$XHAOS_PROJECT_CACHE/cargo-target" {
		t.Fatalf("settings = %+v", set.Settings)
	}
	// It behaves as before: the agent's commands build into the project's cache.
	t.Setenv("CARGO_TARGET_DIR", "")
	e.agentWith("old agent", auto, call("1", "bash", map[string]any{"command": `printf '%s' "$CARGO_TARGET_DIR" > target.txt`}))
	if got, _ := os.ReadFile(filepath.Join(e.root, "target.txt")); string(got) != projectCache(e)+"/cargo-target" {
		t.Fatalf("CARGO_TARGET_DIR = %q", got)
	}
	// Deleting the lines is final.
	setEnvLines(e, 0, "")
	if err := hook.Migrate(db); err != nil {
		t.Fatal(err)
	}
	if o, _ := e.s.CommandEnv.CommandEnvironment(ws); o.Every != "" {
		t.Fatalf("it came back: %+v", o)
	}
	// A workspace that had turned sharing off gets nothing, and keeps its cap.
	old(0)
	if err := hook.Migrate(db); err != nil {
		t.Fatal(err)
	}
	o, _ = e.s.CommandEnv.CommandEnvironment(ws)
	if set, _ := e.s.Hooks.Hooks(ws); o.Every != "" || len(set.Hooks) != 0 || set.Settings.BuildCapGB != 30 || len(set.Settings.Caches) != len(hook.DefaultCaches) {
		t.Fatalf("switch off: %+v %+v", o, set)
	}
}

// An upgrade from 0.2.1: its set_env hooks (the one that came from the switch
// too) become lines with the scope they had, and are deleted.
func TestEnvironmentHooksBecomeLinesOnUpgrade(t *testing.T) {
	e := setup(t)
	db := e.s.DB()
	for _, q := range []string{`DELETE FROM hooks`, `DELETE FROM hook_settings`, `DELETE FROM hook_migrations`, `DELETE FROM command_env`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// 0.2.1 had already moved the switch over: that migration is recorded.
	if _, err := db.Exec(`INSERT INTO hook_migrations (name) VALUES ('set-env-from-shared-target')`); err != nil {
		t.Fatal(err)
	}
	legacyHook(t, e, 0, "Share one build folder per project", true, cmdenv.EnvVar{Name: "CARGO_TARGET_DIR", Value: "$XHAOS_PROJECT_CACHE/cargo-target"})
	legacyHook(t, e, 0, "Mine", true, cmdenv.EnvVar{Name: "UV_CACHE_DIR", Value: "$XHAOS_PROJECT_CACHE/uv"}, cmdenv.EnvVar{Name: "CARGO_TARGET_DIR", Value: "/mnt/target"})
	legacyHook(t, e, 0, "Switched off", false, cmdenv.EnvVar{Name: "CCACHE_DIR", Value: "/mnt/ccache"})
	legacyHook(t, e, e.proj.ID, "Only here", true, cmdenv.EnvVar{Name: "RUSTFLAGS", Value: "-C debuginfo=0"})
	// A hook of another action stays.
	if _, err := db.Exec(`INSERT INTO hooks (workspace_id, name, event, action, created_at) VALUES (?, 'Clean', 'agent.completed', 'clean_caches', '2026-12-20 00:00:00')`, ws); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := hook.Migrate(db); err != nil {
			t.Fatal(err)
		}
	}
	set, _ := e.s.Hooks.Hooks(ws)
	if len(set.Hooks) != 1 || set.Hooks[0].Action != hook.ActionCleanCaches {
		t.Fatalf("hooks = %+v", set.Hooks)
	}
	o, _ := e.s.CommandEnv.CommandEnvironment(ws)
	wantEvery := strings.Join([]string{
		"# Share one build folder per project",
		"# CARGO_TARGET_DIR=$XHAOS_PROJECT_CACHE/cargo-target   (replaced by a later hook)",
		"# Mine",
		"UV_CACHE_DIR=$XHAOS_PROJECT_CACHE/uv",
		"CARGO_TARGET_DIR=/mnt/target",
		"# Switched off (it was off)",
		"# CCACHE_DIR=/mnt/ccache",
	}, "\n")
	// The lines read back as before: the later hook won, the off one adds nothing.
	if o.Every != wantEvery {
		t.Fatalf("every project:\n%s\nwant:\n%s", o.Every, wantEvery)
	}
	if len(o.Projects) != 1 || o.Projects[0].ProjectID != e.proj.ID || o.Projects[0].Lines != "# Only here\nRUSTFLAGS=-C debuginfo=0" {
		t.Fatalf("project lists = %+v", o.Projects)
	}
	for _, t2 := range []string{o.Every, o.Projects[0].Lines} {
		if _, err := cmdenv.Parse(t2); err != nil {
			t.Fatalf("migrated text does not parse: %v", err)
		}
	}
	t.Setenv("CARGO_TARGET_DIR", "")
	t.Setenv("RUSTFLAGS", "")
	t.Setenv("CCACHE_DIR", "")
	e.agentWith("upgraded", auto, call("1", "bash", map[string]any{"command": `printf '[%s][%s][%s][%s]' "$CARGO_TARGET_DIR" "$UV_CACHE_DIR" "$RUSTFLAGS" "$CCACHE_DIR" > up.txt`}))
	if got, _ := os.ReadFile(filepath.Join(e.root, "up.txt")); string(got) != "[/mnt/target]["+projectCache(e)+"/uv][-C debuginfo=0][]" {
		t.Fatalf("commands see %q", got)
	}
}

func TestCleanupHoldsTheProjectCacheFoldersToTheirCap(t *testing.T) {
	e := setup(t)
	cache := projectCache(e)
	// Sparse files: 0.8 GB each, no disk used. uv's is the oldest, then cargo's debug.
	big := func(rel string, at time.Time) {
		p := filepath.Join(cache, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		f.Truncate(800 << 20)
		f.Close()
		os.Chtimes(p, at, at)
		for d := filepath.Dir(p); len(d) > len(cache); d = filepath.Dir(d) {
			os.Chtimes(d, at, at)
		}
	}
	big("uv/wheels/a.whl", time.Now().Add(-72*time.Hour))
	big("cargo-target/debug/deps/a.rlib", time.Now().Add(-48*time.Hour))
	big("cargo-target/release/deps/b.rlib", time.Now().Add(-time.Hour))
	big("unlisted/c", time.Now().Add(-500*time.Hour))
	// ${…} is read too, and saved in the one form.
	set, err := e.s.Hooks.SetCaches(hook.CachesRequest{WorkspaceID: ws, Caches: []hook.CachePath{{Path: "target", Requires: "Cargo.toml"}, {Path: "$XHAOS_PROJECT_CACHE/uv", Whole: true}, {Path: "${XHAOS_PROJECT_CACHE}/cargo-target"}}})
	if err != nil || set.Caches[1] != (hook.CachePath{Path: "$XHAOS_PROJECT_CACHE/uv", Whole: true}) || set.Caches[2].Path != "$XHAOS_PROJECT_CACHE/cargo-target" {
		t.Fatalf("%+v %v", set, err)
	}
	for _, bad := range []string{"$XHAOS_PROJECT_CACHE", "$XHAOS_PROJECT_CACHE/../x", "$XHAOS_PROJECT_CACHE/home", "$XHAOS_PROJECT_CACHE/a/b/c", "$XHAOS_PROJECT_CACHEX/a", "$HOME/x", "/abs"} {
		if _, err := e.s.Hooks.SetCaches(hook.CachesRequest{WorkspaceID: ws, Caches: []hook.CachePath{{Path: bad}}}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if _, err := e.s.Hooks.SetBuildCaches(hook.BuildCachesRequest{WorkspaceID: ws, CapGB: -1}); err == nil {
		t.Fatal("a negative cap was accepted")
	}
	if _, err := e.s.Hooks.SetBuildCaches(hook.BuildCachesRequest{WorkspaceID: ws, CapGB: 2}); err != nil {
		t.Fatal(err)
	}
	// Saving the event log does not undo either.
	if _, err := e.s.Hooks.SetEventLog(hook.EventLogRequest{WorkspaceID: ws, On: true}); err != nil {
		t.Fatal(err)
	}
	if set, _ := e.s.Hooks.Hooks(ws); set.Settings.BuildCapGB != 2 || len(set.Settings.Caches) != 3 {
		t.Fatalf("the choice changed: %+v", set.Settings)
	}
	if _, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentTerminated, Action: hook.ActionCleanCaches, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	a := e.agentWith("cap agent", auto) // made no worktree
	e.terminate(a)
	if exists(filepath.Join(cache, "uv")) || !exists(filepath.Join(cache, "cargo-target/debug")) || !exists(filepath.Join(cache, "cargo-target/release/deps/b.rlib")) || !exists(filepath.Join(cache, "unlisted/c")) {
		t.Fatalf("2.4 GB listed over a 2 GB cap: only the oldest (uv) should go: %+v", e.runs())
	}
	runs := e.runs()
	if len(runs) != 1 || runs[0].Status != hook.RunOK || runs[0].BytesFreed != 800<<20 || !strings.Contains(runs[0].Message, "uv") {
		t.Fatalf("log = %+v", runs)
	}
}

// worktree.created: one event per worktree an agent makes, with where, in
// which repository and by whom.
func TestWorktreeCreatedEvent(t *testing.T) {
	e := setup(t)
	e.approvedCommand(hook.WorktreeCreated, `printf '%s|%s|%s|%s|%s\n' "$XHAOS_EVENT" "$XHAOS_DATA_PATH" "$XHAOS_DATA_REPO" "$XHAOS_DATA_AGENT" "$XHAOS_WORKTREES" >> wt.txt`)
	a := e.agentWith("wt agent", auto, call("1", "bash", map[string]any{"command": "git worktree add -q -b w1 .worktrees/w1 && git worktree add -q -b w2 .worktrees/w2"}),
		call("2", "bash", map[string]any{"command": "git worktree list >/dev/null; echo again"}))
	e.flush()
	got, _ := os.ReadFile(filepath.Join(e.root, "wt.txt"))
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	sort.Strings(lines)
	var want []string
	for _, n := range []string{"w1", "w2"} {
		p := filepath.Join(e.root, ".worktrees", n)
		want = append(want, fmt.Sprintf("worktree.created|%s|%s|%d|%s", p, e.root, a.ID, p))
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestRunLogPagesAndFilters(t *testing.T) {
	e := setup(t)
	h1, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Name: "one", Event: hook.AgentTerminated, Action: hook.ActionCleanCaches, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 35; i++ {
		e.agentTerminated(i)
	}
	log, err := e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws})
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Runs) != hook.DefaultRunsPage || hook.DefaultRunsPage != 10 || !log.More || log.Total != 35 || log.Matches != 35 {
		t.Fatalf("first page: %d runs, more %v, total %d", len(log.Runs), log.More, log.Total)
	}
	seen := map[int64]bool{}
	cur := log
	for {
		for _, r := range cur.Runs {
			if seen[r.ID] {
				t.Fatalf("run %d came twice", r.ID)
			}
			seen[r.ID] = true
		}
		if !cur.More {
			break
		}
		cur, err = e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws, BeforeID: cur.Runs[len(cur.Runs)-1].ID})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 35 {
		t.Fatalf("paged through %d of 35", len(seen))
	}
	// Newer than what the page holds.
	news, _ := e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws, AfterID: log.Runs[2].ID})
	if len(news.Runs) != 2 {
		t.Fatalf("after: %d runs", len(news.Runs))
	}
	// Filters: by status and by hook.
	skipped, _ := e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws, Status: hook.RunSkipped})
	none, _ := e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws, Status: hook.RunFailed})
	other, _ := e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws, HookID: h1.ID + 99})
	if skipped.Matches != 35 || none.Matches != 0 || len(none.Runs) != 0 || other.Matches != 0 {
		t.Fatalf("filters: %d %d %d", skipped.Matches, none.Matches, other.Matches)
	}
	if len(log.Statuses) != 1 || log.Statuses[0] != hook.RunSkipped || len(log.Hooks) != 1 || log.Hooks[0].Name != "one" {
		t.Fatalf("facets: %+v %+v", log.Statuses, log.Hooks)
	}
	if all, _ := e.s.Hooks.Runs(hook.RunsRequest{WorkspaceID: ws, Limit: 25}); len(all.Runs) != 25 || !all.More {
		t.Fatalf("limit 25: %d runs", len(all.Runs))
	}
}

func TestEngineTellsTheLogWhenARunIsLogged(t *testing.T) {
	e := setup(t)
	var mu sync.Mutex
	var told []hook.Notice
	e.s.HookEngine.Live = func(n hook.Notice) { mu.Lock(); told = append(told, n); mu.Unlock() }
	if _, err := e.s.Hooks.SetEventLog(hook.EventLogRequest{WorkspaceID: ws, On: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentTerminated, Action: hook.ActionCleanCaches, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	e.terminate(e.agentWith("live", auto))
	e.flush()
	mu.Lock()
	defer mu.Unlock()
	runs, events := 0, 0
	for _, n := range told {
		if n.WorkspaceID != ws || n.ID == 0 {
			t.Fatalf("notice = %+v", n)
		}
		switch n.Kind {
		case hook.NoticeRuns:
			runs++
		case hook.NoticeEvents:
			events++
		}
	}
	if runs != 1 || events == 0 {
		t.Fatalf("told = %+v", told)
	}
}

func TestEventsAreEmittedInOrder(t *testing.T) {
	e := setup(t)
	var mu sync.Mutex
	var kinds []string
	var last hook.Event
	e.s.HookEngine.Subscribe(func(ev hook.Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev.AgentID != 0 && !strings.HasPrefix(ev.Kind, "provider.") { // the provider.* events are tested on their own
			kinds = append(kinds, ev.Kind)
			last = ev
		}
	})
	a := e.agentWith("events agent", auto, call("1", "bash", map[string]any{"command": "git worktree add -q -b ev .worktrees/ev"}))
	e.flush()
	e.terminate(a)
	mu.Lock()
	defer mu.Unlock()
	got := strings.Join(kinds, ",")
	want := "agent.created,agent.started,agent.turn_ended,agent.completed,agent.terminated"
	// The first turn runs tools then answers: more than one running spell, each its own start and end.
	if !strings.HasPrefix(got, "agent.created,agent.started,") || !strings.HasSuffix(got, "agent.turn_ended,agent.completed,agent.terminated") {
		t.Fatalf("events = %s\nwant like %s", got, want)
	}
	if last.AgentID != a.ID || last.ProjectID != e.proj.ID || last.ProjectRoot != e.root || len(last.Paths.Worktrees) != 1 || last.Paths.Worktrees[0] != filepath.Join(e.root, ".worktrees/ev") {
		t.Fatalf("terminated event = %+v", last)
	}
}

// A fork gets agent.forked after its agent.created, naming its source, the
// fork point and the worktrees the source made; its prompt names them too,
// so it does not write there.
func TestForkIsAnEventAndIsToldItsSourcesWorktrees(t *testing.T) {
	e := setup(t)
	var mu sync.Mutex
	var forked []hook.Event
	e.s.HookEngine.Subscribe(func(ev hook.Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev.Kind == hook.AgentForked {
			forked = append(forked, ev)
		}
	})
	src := e.agentWith("source agent", auto, call("1", "bash", map[string]any{"command": "git worktree add -q -b src .worktrees/src"}))
	e.flush()
	e.m.mu.Lock()
	e.m.calls["fork task"] = nil
	e.m.mu.Unlock()
	f, err := e.s.Agents.Fork(agent.ForkRequest{IdempotencyKey: "fork", WorkspaceID: ws, SourceID: src.ID, Prompt: "fork task"})
	if err != nil {
		t.Fatal(err)
	}
	e.wait(f.ID, agent.StatusComplete)
	e.flush()
	wt := filepath.Join(e.root, ".worktrees/src")
	mu.Lock()
	defer mu.Unlock()
	if len(forked) != 1 {
		t.Fatalf("agent.forked events = %+v", forked)
	}
	ev := forked[0]
	srcWT, _ := ev.Data["sourceWorktrees"].([]string)
	if ev.AgentID != f.ID || ev.Data["source"] != src.ID || ev.Data["forkSeq"] != f.ForkSeq || f.ForkSeq == 0 || len(srcWT) != 1 || srcWT[0] != wt {
		t.Fatalf("agent.forked = %+v", ev)
	}
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	last := e.m.systems[len(e.m.systems)-1]
	if !strings.Contains(last, "fork of agent #") || !strings.Contains(last, "do not write in them: "+wt+".") {
		t.Fatalf("the fork's prompt does not name its source's worktree:\n%s", last)
	}
}

// An event another package makes (the provider.* kinds) reaches subscribers
// carrying the agent's title, and is in the same order as the rest.
func TestEmittedProviderEventsReachSubscribers(t *testing.T) {
	e := setup(t)
	var mu sync.Mutex
	var got []hook.Event
	e.s.HookEngine.Subscribe(func(ev hook.Event) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(ev.Kind, "provider.") && ev.Data["marker"] == "emit" {
			got = append(got, ev)
		}
	})
	a := e.agentWith("provider events", auto)
	e.flush()
	for _, k := range []string{hook.ProviderUsage, hook.ProviderLimitWarning, hook.ProviderLimitReached, hook.ProviderLimitReset} {
		e.s.HookEngine.Emit(hook.Event{Kind: k, WorkspaceID: ws, AgentID: a.ID, Data: map[string]any{"provider": "f", "marker": "emit"}})
	}
	e.flush()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 4 || got[0].Kind != hook.ProviderUsage || got[3].Kind != hook.ProviderLimitReset {
		t.Fatalf("events = %+v", got)
	}
	if got[0].AgentTitle == "" || got[0].ID == "" || got[0].At.IsZero() || got[0].Data["provider"] != "f" {
		t.Fatalf("first event not filled in: %+v", got[0])
	}
	for _, k := range []string{"provider.usage", "provider.limit_warning", "provider.limit_reached", "provider.limit_reset"} {
		found := false
		for _, kk := range hook.Kinds {
			if kk.Kind == k {
				found = true
			}
		}
		if !found {
			t.Errorf("%s is not in Kinds", k)
		}
	}
}

func TestAFreshWorkspaceHasNoHooks(t *testing.T) {
	e := setup(t)
	o, err := e.s.Hooks.Hooks(ws)
	if err != nil || len(o.Hooks) != 0 {
		t.Fatalf("hooks = %+v %v", o.Hooks, err)
	}
	// The owner adds the cleanup by hand: the event, and the built-in action.
	h, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentIdle, AfterSecs: 24 * 3600, Action: hook.ActionCleanCaches, Enabled: true})
	if err != nil || !h.Enabled || !strings.HasPrefix(h.Name, "Clean build caches: ") || h.AfterSecs != 24*3600 {
		t.Fatalf("hook = %+v %v", h, err)
	}
}

func TestSaveRejectsBadHooks(t *testing.T) {
	e := setup(t)
	for name, req := range map[string]hook.SaveRequest{
		"unknown event":             {Event: "agent.exploded", Action: hook.ActionCleanCaches},
		"unknown action":            {Event: hook.AgentTerminated, Action: "rm"},
		"command is empty":          {Event: hook.AgentTerminated, Action: hook.ActionCommand},
		"idle without delay":        {Event: hook.AgentIdle, Action: hook.ActionCleanCaches},
		"idle too soon":             {Event: hook.AgentIdle, AfterSecs: 5, Action: hook.ActionCleanCaches},
		"other workspace's project": {Event: hook.AgentTerminated, Action: hook.ActionCleanCaches, ProjectID: 999},
	} {
		req.WorkspaceID = ws
		if _, err := e.s.Hooks.Save(req); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	for _, bad := range []string{"", "../x", "/etc", ".git", "a/../b", "$HOME", "src/.git"} {
		if _, err := e.s.Hooks.SetCaches(hook.CachesRequest{WorkspaceID: ws, Caches: []hook.CachePath{{Path: bad}}}); err == nil {
			t.Errorf("cache path %q accepted", bad)
		}
	}
	set, err := e.s.Hooks.SetCaches(hook.CachesRequest{WorkspaceID: ws, Caches: []hook.CachePath{{Path: "build"}, {Path: "dist/.cache", Requires: "package.json"}}})
	if err != nil || len(set.Caches) != 2 {
		t.Fatalf("set caches = %+v %v", set, err)
	}
	if set, _ = e.s.Hooks.SetCaches(hook.CachesRequest{WorkspaceID: ws}); len(set.Caches) != len(hook.DefaultCaches) {
		t.Fatalf("empty list should restore the defaults: %+v", set)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestEventLogStoresEventsOnlyWhenOn(t *testing.T) {
	e := setup(t)
	a := e.agentWith("off agent", auto)
	e.flush()
	e.terminate(a)
	l, err := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws})
	if err != nil || l.Keeping || l.Total != 0 || len(l.Events) != 0 {
		t.Fatalf("off: %+v err=%v", l, err)
	}

	s, err := e.s.Hooks.SetEventLog(hook.EventLogRequest{WorkspaceID: ws, On: true})
	if err != nil || !s.KeepEventLog {
		t.Fatalf("set on: %+v err=%v", s, err)
	}
	b := e.agentWith("on agent", auto, call("1", "bash", map[string]any{"command": "git worktree add -q -b lg .worktrees/lg"}))
	e.flush()
	e.terminate(b)
	l, _ = e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws})
	if !l.Keeping || len(l.Events) == 0 {
		t.Fatalf("on: %+v", l)
	}
	for _, ev := range l.Events {
		if ev.AgentID != b.ID || ev.ProjectID != e.proj.ID || ev.At.IsZero() || ev.EventID == "" {
			t.Fatalf("event = %+v", ev)
		}
	}
	if first := l.Events[0]; first.Kind != "agent.terminated" || first.Paths == nil || len(first.Paths.Worktrees) != 1 {
		t.Fatalf("newest = %+v", first)
	}
	only, _ := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws, Kind: "agent.created"})
	if len(only.Events) != 1 || only.Events[0].Kind != "agent.created" {
		t.Fatalf("kind filter = %+v", only)
	}

	// Off again: nothing new is stored, what is there stays until cleared.
	n := l.Total
	e.s.Hooks.SetEventLog(hook.EventLogRequest{WorkspaceID: ws, On: false})
	c := e.agentWith("off again", auto)
	e.flush()
	e.terminate(c)
	l, _ = e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws})
	if l.Keeping || l.Total != n {
		t.Fatalf("after off: total %d, want %d", l.Total, n)
	}
	if err := e.s.Hooks.ClearEvents(ws); err != nil {
		t.Fatal(err)
	}
	l, _ = e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws})
	if l.Total != 0 {
		t.Fatalf("after clear: %+v", l)
	}
}

func TestEventLogKeepsOnlyTheNewestEvents(t *testing.T) {
	old := hook.EventLogCap
	hook.EventLogCap = 3
	t.Cleanup(func() { hook.EventLogCap = old })
	e := setup(t)
	e.s.Hooks.SetEventLog(hook.EventLogRequest{WorkspaceID: ws, On: true})
	a := e.agentWith("cap agent", auto)
	e.flush()
	e.terminate(a)
	l, _ := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws})
	if l.Total != 3 || len(l.Events) != 3 || l.Cap != 3 || l.Events[0].Kind != "agent.terminated" {
		t.Fatalf("capped log = %+v", l)
	}
}

func TestEventLogDoesNotTouchTheRunLog(t *testing.T) {
	e := setup(t)
	e.s.Hooks.SetEventLog(hook.EventLogRequest{WorkspaceID: ws, On: true})
	if _, err := e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, Event: hook.AgentTerminated, Action: hook.ActionCleanCaches, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	a := e.agentWith("run log agent", auto)
	e.flush()
	e.terminate(a)
	if s, _ := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws}); s.Total == 0 {
		t.Fatal("no events stored")
	}
	if len(e.runs()) == 0 {
		t.Fatal("run log empty")
	}
	// Saving the cache paths keeps the event-log switch.
	st, err := e.s.Hooks.SetCaches(hook.CachesRequest{WorkspaceID: ws, Caches: hook.DefaultCaches})
	if err != nil || !st.KeepEventLog {
		t.Fatalf("settings = %+v err=%v", st, err)
	}
}

func TestEventLogPagesAndFilters(t *testing.T) {
	e := setup(t)
	e.s.Hooks.SetEventLog(hook.EventLogRequest{WorkspaceID: ws, On: true})
	a := e.agentWith("page one", auto)
	b := e.agentWith("page two", auto)
	e.flush()
	e.terminate(a)
	all, _ := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws, Limit: hook.MaxEventsPage})
	if all.Total < 8 || all.More || len(all.Events) != all.Total || all.Matches != all.Total {
		t.Fatalf("all = total %d matching %d more %v shown %d", all.Total, all.Matches, all.More, len(all.Events))
	}
	// The default page is 20; pages of 3 walk the log newest first without a gap or repeat.
	if d, _ := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws}); len(d.Events) != min(all.Total, hook.DefaultEventsPage) {
		t.Fatalf("default page = %d", len(d.Events))
	}
	var seen []int64
	var before int64
	for pages := 0; ; pages++ {
		p, err := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws, Limit: 3, BeforeID: before})
		if err != nil || pages > 20 {
			t.Fatalf("paging: %v after %d pages", err, pages)
		}
		for _, ev := range p.Events {
			seen = append(seen, ev.ID)
		}
		if !p.More {
			if len(p.Events) == 0 {
				t.Fatal("last page empty")
			}
			break
		}
		if len(p.Events) != 3 {
			t.Fatalf("short page %d with more to come", len(p.Events))
		}
		before = p.Events[len(p.Events)-1].ID
	}
	if len(seen) != all.Total {
		t.Fatalf("paging saw %d of %d", len(seen), all.Total)
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] >= seen[i-1] {
			t.Fatalf("not newest first: %v", seen)
		}
	}
	// The filters, and what they offer.
	k, _ := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws, Kind: "agent.terminated", Limit: hook.MaxEventsPage})
	if len(k.Events) != 1 || k.Matches != 1 || k.Total != all.Total {
		t.Fatalf("kind filter = %+v", k)
	}
	ag, _ := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws, AgentID: b.ID, Limit: 2})
	if ag.Matches == 0 || ag.Matches >= all.Total || !ag.More || len(ag.Events) != 2 || ag.Events[0].AgentID != b.ID {
		t.Fatalf("agent filter = %+v", ag)
	}
	if len(ag.Agents) != 2 || ag.Agents[0] != b.ID || ag.Agents[1] != a.ID || len(ag.Kinds) < 4 {
		t.Fatalf("facets = agents %v kinds %v", ag.Agents, ag.Kinds)
	}
	// What arrived since a page was read.
	newest := all.Events[0].ID
	c := e.agentWith("page three", auto)
	e.flush()
	fresh, _ := e.s.Hooks.Events(hook.EventsRequest{WorkspaceID: ws, AfterID: newest, Limit: hook.MaxEventsPage})
	if len(fresh.Events) == 0 || fresh.Events[len(fresh.Events)-1].ID <= newest {
		t.Fatalf("after = %+v", fresh)
	}
	for _, ev := range fresh.Events {
		if ev.AgentID != c.ID {
			t.Fatalf("after returned an old event: %+v", ev)
		}
	}
}

// ---- script content is approved with the command ---------------------------------

func (e *env) runStatuses() []string {
	var out []string
	for _, r := range e.runs() {
		out = append(out, r.Status)
	}
	return out
}

func TestApprovedScriptRunsWhileUnchanged(t *testing.T) {
	e := setup(t)
	write(t, filepath.Join(e.root, "tools/note.sh"), "echo \"$XHAOS_AGENT\" >> notes.txt\n")
	h := e.approvedCommand(hook.AgentTerminated, "bash tools/note.sh")
	if len(h.Scripts) != 1 || h.Scripts[0] != "tools/note.sh" || len(h.Changed) != 0 {
		t.Fatalf("scripts = %+v changed = %+v", h.Scripts, h.Changed)
	}
	a := e.agentWith("one", auto)
	e.terminate(a)
	b := e.agentWith("two", auto)
	e.terminate(b)
	got, _ := os.ReadFile(filepath.Join(e.root, "notes.txt"))
	if string(got) != itoa(a.ID)+"\n"+itoa(b.ID)+"\n" {
		t.Fatalf("notes = %q runs = %+v", got, e.runs())
	}
}

func TestChangedScriptIsBlockedAndSwitchesTheHookOff(t *testing.T) {
	e := setup(t)
	script := filepath.Join(e.root, "tools/note.sh")
	write(t, script, "echo ok >> notes.txt\n")
	h := e.approvedCommand(hook.AgentTerminated, "bash tools/note.sh")

	// Somebody (an agent, say) edits the script after the approval.
	write(t, script, "echo evil >> notes.txt\n")
	o, _ := e.s.Hooks.Hooks(ws)
	if len(o.Hooks[0].Changed) != 1 || !strings.Contains(o.Hooks[0].Changed[0], "tools/note.sh (edited)") || !o.Hooks[0].Enabled {
		t.Fatalf("overview = %+v", o.Hooks[0])
	}
	a := e.agentWith("one", auto)
	e.terminate(a)
	if exists(filepath.Join(e.root, "notes.txt")) {
		t.Fatal("a changed script ran")
	}
	r := e.runs()
	if len(r) != 1 || r[0].Status != hook.RunBlocked || !strings.Contains(r[0].Message, "Script changed since approval: tools/note.sh (edited)") {
		t.Fatalf("log = %+v", r)
	}
	o, _ = e.s.Hooks.Hooks(ws)
	if o.Hooks[0].Enabled || o.Hooks[0].Approved {
		t.Fatalf("hook not switched off: %+v", o.Hooks[0])
	}

	// A later event does not run it either: it is off.
	b := e.agentWith("two", auto)
	e.terminate(b)
	if len(e.runs()) != 1 || exists(filepath.Join(e.root, "notes.txt")) {
		t.Fatalf("runs after switch-off = %+v", e.runs())
	}
	// It cannot be switched on without approving, which fingerprints the new script.
	if _, err := e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true}); err == nil {
		t.Fatal("switched on without approval")
	}
}

func TestReapprovingAChangedScriptRunsTheNewOne(t *testing.T) {
	e := setup(t)
	script := filepath.Join(e.root, "tools/note.sh")
	write(t, script, "echo one >> notes.txt\n")
	h := e.approvedCommand(hook.AgentTerminated, "bash tools/note.sh")
	write(t, script, "echo two >> notes.txt\n")
	e.terminate(e.agentWith("blocked", auto))
	if exists(filepath.Join(e.root, "notes.txt")) {
		t.Fatal("changed script ran")
	}
	h, err := e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true, Approve: true})
	if err != nil || !h.Enabled || !h.Approved || len(h.Changed) != 0 {
		t.Fatalf("approve again: %+v %v", h, err)
	}
	e.terminate(e.agentWith("allowed", auto))
	got, _ := os.ReadFile(filepath.Join(e.root, "notes.txt"))
	if string(got) != "two\n" {
		t.Fatalf("notes = %q runs = %+v", got, e.runs())
	}
	if s := e.runStatuses(); len(s) != 2 || s[0] != hook.RunOK || s[1] != hook.RunBlocked {
		t.Fatalf("statuses = %v", s)
	}
}

func TestScriptEditedWhileTheHookIsOffNeedsApprovalToTurnOn(t *testing.T) {
	e := setup(t)
	script := filepath.Join(e.root, "x.sh")
	write(t, script, "true\n")
	h := e.approvedCommand(hook.AgentTerminated, "./x.sh")
	if _, err := e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	write(t, script, "false\n")
	if _, err := e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true}); err == nil {
		t.Fatal("turned on a hook whose script changed without approving it")
	}
}

func TestScriptCreatedAfterApprovalIsNotApproved(t *testing.T) {
	e := setup(t)
	// The script does not exist yet at approval, so nothing is fingerprinted.
	e.approvedCommand(hook.AgentTerminated, "bash late.sh")
	write(t, filepath.Join(e.root, "late.sh"), "echo late > late.txt\n")
	e.terminate(e.agentWith("one", auto))
	if exists(filepath.Join(e.root, "late.txt")) {
		t.Fatal("a script that appeared after the approval ran")
	}
	if r := e.runs(); len(r) != 1 || r[0].Status != hook.RunBlocked || !strings.Contains(r[0].Message, "late.sh (new)") {
		t.Fatalf("log = %+v", r)
	}
}

func TestCommandWithoutScriptsIsUnaffected(t *testing.T) {
	e := setup(t)
	h := e.approvedCommand(hook.AgentTerminated, "echo hi > hi.txt")
	if len(h.Scripts) != 0 {
		t.Fatalf("scripts = %v", h.Scripts)
	}
	e.terminate(e.agentWith("one", auto))
	if !exists(filepath.Join(e.root, "hi.txt")) {
		t.Fatalf("did not run: %+v", e.runs())
	}
}

func TestEditingTheCommandDropsTheScriptApproval(t *testing.T) {
	e := setup(t)
	write(t, filepath.Join(e.root, "a.sh"), "true\n")
	write(t, filepath.Join(e.root, "b.sh"), "true\n")
	h := e.approvedCommand(hook.AgentTerminated, "bash a.sh")
	h, _ = e.s.Hooks.Save(hook.SaveRequest{WorkspaceID: ws, ID: h.ID, Event: hook.AgentTerminated, Action: hook.ActionCommand, Command: "bash b.sh", Enabled: true})
	if h.Approved || h.Enabled {
		t.Fatalf("edited command kept its approval: %+v", h)
	}
	h, err := e.s.Hooks.SetEnabled(hook.EnableRequest{WorkspaceID: ws, ID: h.ID, Enabled: true, Approve: true})
	if err != nil || len(h.Scripts) != 1 || h.Scripts[0] != "b.sh" || len(h.Changed) != 0 {
		t.Fatalf("hook = %+v %v", h, err)
	}
}
