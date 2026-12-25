package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/egress"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/retry"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/workflow"
	"github.com/devark28/xhaos/app/workspace"
)

const ws = workspace.DefaultID

// The test binary doubles as the sandbox helper, like the server binary.
func TestMain(m *testing.M) {
	sandbox.MaybeRun()
	egress.MaybeConnect()
	os.Exit(m.Run())
}

// model ends every turn at once.
type model struct{}

func (*model) Kind() string { return "fake" }
func (*model) Stream(_ context.Context, _ llm.Credentials, t llm.Turn, onDelta func(string)) (llm.Result, error) {
	if t.Purpose == "title" || len(t.Messages) == 0 {
		return llm.Result{InputTokens: 1, OutputTokens: 1}, nil
	}
	onDelta("done")
	return llm.Result{Text: "done", StopReason: "end_turn"}, nil
}
func (*model) Models(context.Context, llm.Credentials) ([]string, error) { return []string{"m1"}, nil }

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

type env struct {
	t      *testing.T
	dbPath string
	s      *backend.Services
	root   string
	mu     sync.Mutex
	state  map[int64]string
	notice []hook.Notice
}

func setup(t *testing.T) *env {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	git(t, root, "init", "-q", "-b", "main")
	write(t, filepath.Join(root, "Cargo.toml"), "[package]\nname = \"x\"\n")
	write(t, filepath.Join(root, ".gitignore"), "target/\n.worktrees/\n")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "init")
	e := &env{t: t, root: root, state: map[int64]string{}, dbPath: filepath.Join(t.TempDir(), "x.db")}
	e.open()
	if _, err := e.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1"}}); err != nil {
		t.Fatal(err)
	}
	return e
}

// open starts a server on the env's database (again, after a restart).
func (e *env) open() {
	t, root := e.t, e.root
	s, err := backend.Open(e.dbPath, backend.Options{
		Root:     root,
		Adapters: []llm.Adapter{retry.New(&model{})},
		HookLive: func(n hook.Notice) { e.mu.Lock(); e.notice = append(e.notice, n); e.mu.Unlock() },
		Publish: func(ev eventlog.Event) {
			if ev.Kind == agent.EventStatus {
				var d agent.StatusData
				json.Unmarshal(ev.Data, &d)
				e.mu.Lock()
				e.state[ev.AgentID] = d.Status
				e.mu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e.s = s
}

func (e *env) wait(id int64, want string) {
	e.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		e.mu.Lock()
		got := e.state[id]
		e.mu.Unlock()
		if got == want {
			return
		}
	}
	e.t.Fatalf("agent #%d never reached %q", id, want)
}

var auto = &policy.Policy{Access: "rw", Review: "auto", Commit: "allowed"}

func (e *env) agent(title string) agent.Agent {
	e.t.Helper()
	a, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: title, WorkspaceID: ws, Prompt: title, Provider: "f", Model: "m1", Policy: auto})
	if err != nil {
		e.t.Fatal(err)
	}
	e.wait(a.ID, agent.StatusComplete)
	return a
}

func (e *env) terminate(a agent.Agent) {
	e.t.Helper()
	if _, err := e.s.Agents.Terminate(agent.ControlRequest{IdempotencyKey: "t" + a.Title, WorkspaceID: ws, AgentID: a.ID}); err != nil {
		e.t.Fatal(err)
	}
	e.wait(a.ID, agent.StatusTerminated)
	e.flush()
}

// flush waits for the hook engine, then for the workflow engine its events feed.
func (e *env) flush() {
	e.t.Helper()
	for range 3 {
		if !e.s.HookEngine.Flush(15*time.Second) || !e.s.WorkflowEngine.Flush(15*time.Second) {
			e.t.Fatal("the engines did not settle")
		}
	}
}

func (e *env) save(text string) workflow.Item {
	e.t.Helper()
	it, err := e.s.Workflows.Save(workflow.SaveRequest{WorkspaceID: ws, Text: text})
	if err != nil {
		e.t.Fatal(err)
	}
	return it
}

func (e *env) on(it workflow.Item) workflow.Item {
	e.t.Helper()
	it, err := e.s.Workflows.SetEnabled(workflow.EnableRequest{WorkspaceID: ws, ID: it.ID, Enabled: true, Approve: true})
	if err != nil || !it.Enabled {
		e.t.Fatalf("switch on: %+v %v", it, err)
	}
	return it
}

func (e *env) runs() []workflow.Run {
	e.t.Helper()
	r, err := e.s.Workflows.Runs(workflow.RunsRequest{WorkspaceID: ws})
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) notices() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, n := range e.notice {
		if n.Text != "" { // not the page's "the event log changed"
			out = append(out, n.Text)
		}
	}
	return out
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

const tellMe = `workflow: tell-me
name: Tell me
events:
  agent_ended:
    type: agent.terminated
    where: event.agent.title != 'skip me'
actions:
  notify_owner:
    type: notify
    after: events.agent_ended
    with:
      message: "${event.agent.title} is gone."
  clean_worktree_caches:
    type: clean_caches
    after: actions.notify_owner
`

func TestWorkflowRunsOnAnEventWithItsSteps(t *testing.T) {
	e := setup(t)
	it := e.save(tellMe)
	if it.Enabled || len(it.Problems) != 0 {
		t.Fatalf("a saved workflow is on, or has problems: %+v", it)
	}
	// Off: nothing happens.
	a := e.agent("first")
	e.terminate(a)
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("an off workflow ran: %+v", r)
	}
	e.on(it)

	// The `where` keeps the event away.
	e.terminate(e.agent("skip me"))
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("`where` was ignored: %+v", r)
	}

	b := e.agent("second")
	e.terminate(b)
	runs := e.runs()
	if len(runs) != 1 || runs[0].Status != workflow.RunSucceeded || runs[0].Slug != "tell-me" {
		t.Fatalf("runs = %+v", runs)
	}
	if n := e.notices(); len(n) != 1 || !strings.Contains(n[0], "second is gone.") {
		t.Fatalf("notices = %q", n)
	}
	d, err := e.s.Workflows.RunDetail(ws, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range d.Steps {
		got[s.Action] = s.Status
	}
	want := map[string]string{"agent_ended": "done", "notify_owner": "done", "clean_worktree_caches": "done"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		// clean_caches with nothing to clean is skipped by the runner, not failed.
		t.Fatalf("steps = %v, want %v", got, want)
	}
	if d.Text != tellMe {
		t.Error("the run does not keep the text it read")
	}
	// Editing the workflow does not change what the finished run says it read.
	it2, err := e.s.Workflows.Save(workflow.SaveRequest{WorkspaceID: ws, ID: it.ID, Text: strings.Replace(tellMe, "is gone", "left", 1)})
	if err != nil || it2.Hash == runs[0].TextHash {
		t.Fatalf("save: %+v %v", it2, err)
	}
	if d2, _ := e.s.Workflows.RunDetail(ws, runs[0].ID); d2.Text != tellMe {
		t.Error("an edit rewrote history")
	}
}

func TestCleanCachesStepLeavesWorktreesTheAgentDidNotMake(t *testing.T) {
	e := setup(t)
	a := e.agent("builder")
	hand := filepath.Join(e.root, ".worktrees/hand")
	git(t, e.root, "worktree", "add", "-q", "-b", "hand", hand)
	write(t, filepath.Join(hand, "target/debug/big.bin"), "xxxx")
	write(t, filepath.Join(e.root, "target/debug/big.bin"), "xxxx")
	e.on(e.save(strings.Replace(tellMe, "tell-me", "just-clean", 1)))
	e.terminate(a)
	if !exists(filepath.Join(hand, "target")) || !exists(filepath.Join(e.root, "target")) {
		t.Fatal("a cache the agent did not make was removed")
	}
	if r := e.runs(); len(r) != 1 || r[0].Status != workflow.RunSucceeded {
		t.Fatalf("runs = %+v", r)
	}
}

func (e *env) runsWorkflowID(slug string) int64 {
	e.t.Helper()
	l, err := e.s.Workflows.Workflows(ws)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, it := range l {
		if it.Slug == slug {
			return it.ID
		}
	}
	e.t.Fatalf("no workflow %q", slug)
	return 0
}

const command = `workflow: write-file
name: Write a file
events:
  agent_ended:
    type: agent.terminated
actions:
  write_file:
    type: run_command
    after: events.agent_ended
    with:
      access: rw
      run: printf '%s|%s' "$XHAOS_AGENT" "$XHAOS_WORKFLOW" > wf-out.txt
`

func TestCommandStepNeedsApprovalAndRunsInTheSandbox(t *testing.T) {
	e := setup(t)
	it := e.save(command)
	if len(it.Commands) != 1 || len(it.NeedsApproval) != 1 {
		t.Fatalf("the approval dialog has nothing to show: %+v", it)
	}
	if _, err := e.s.Workflows.SetEnabled(workflow.EnableRequest{WorkspaceID: ws, ID: it.ID, Enabled: true}); err == nil {
		t.Fatal("switched on a command without the owner reading it")
	}
	e.on(it)
	a := e.agent("one")
	e.terminate(a)
	out := filepath.Join(e.root, "wf-out.txt")
	got, _ := os.ReadFile(out)
	if want := fmt.Sprintf("%d|write-file", a.ID); string(got) != want {
		t.Fatalf("output = %q, want %q (runs %+v)", got, want, e.runs())
	}
	if r := e.runs(); len(r) != 1 || r[0].Status != workflow.RunSucceeded {
		t.Fatalf("runs = %+v", r)
	}

	// Editing the command's text takes the approval, and the switch, away.
	os.Remove(out)
	edited, err := e.s.Workflows.Save(workflow.SaveRequest{WorkspaceID: ws, ID: it.ID, Text: strings.Replace(command, "wf-out.txt", "wf-out2.txt", 1)})
	if err != nil || edited.Enabled || len(edited.NeedsApproval) != 1 {
		t.Fatalf("an edited command stayed on: %+v %v", edited, err)
	}
	e.terminate(e.agent("two"))
	if exists(out) || exists(filepath.Join(e.root, "wf-out2.txt")) || len(e.runs()) != 1 {
		t.Fatal("an unapproved command ran")
	}
	// A rename keeps the approval.
	e.on(edited)
	renamed, err := e.s.Workflows.Save(workflow.SaveRequest{WorkspaceID: ws, ID: it.ID, Text: strings.Replace(edited.Text, "Write a file", "Writes a file", 1)})
	if err != nil || !renamed.Enabled {
		t.Fatalf("a rename lost the approval: %+v %v", renamed, err)
	}
}

func TestCommandStepIsGatedByItsAccess(t *testing.T) {
	e := setup(t)
	e.on(e.save(strings.Replace(command, "access: rw", "access: ro", 1)))
	e.terminate(e.agent("one"))
	if exists(filepath.Join(e.root, "wf-out.txt")) {
		t.Fatal("a read-only command wrote a file")
	}
	r := e.runs()
	if len(r) != 1 || r[0].Status != workflow.RunFailed {
		t.Fatalf("runs = %+v", r)
	}
}

func TestSaveRefusesTextTheCheckerRefuses(t *testing.T) {
	e := setup(t)
	_, err := e.s.Workflows.Save(workflow.SaveRequest{WorkspaceID: ws, Text: strings.Replace(tellMe, "type: notify", "type: nope", 1)})
	if err == nil {
		t.Fatal("saved a text with an unknown action")
	}
	if _, err := e.s.Workflows.Save(workflow.SaveRequest{WorkspaceID: ws, Text: "workflow: [oops"}); err == nil {
		t.Fatal("saved a text that is not YAML")
	}
	if l, _ := e.s.Workflows.Workflows(ws); len(l) != 0 {
		t.Fatalf("a refused text was stored: %+v", l)
	}
	// A model's draft is never on.
	d, err := e.s.Workflows.SaveDraft(workflow.SaveRequest{WorkspaceID: ws, Text: tellMe})
	if err != nil || d.Enabled {
		t.Fatalf("draft: %+v %v", d, err)
	}
	e.on(d)
	d2, err := e.s.Workflows.SaveDraft(workflow.SaveRequest{WorkspaceID: ws, ID: d.ID, Text: tellMe + "# edit\n"})
	if err != nil || d2.Enabled {
		t.Fatalf("a model's save switched a workflow on: %+v %v", d2, err)
	}
}

func TestConcurrencyKeySkipsASecondRun(t *testing.T) {
	e := setup(t)
	// Two events for one agent: terminating it twice is impossible, so use the
	// same key for every agent and a command that holds the key for a while.
	text := `workflow: one-at-a-time
name: One at a time
events:
  agent_ended:
    type: agent.terminated
    concurrency: { key: "all", on_conflict: skip }
actions:
  run_slow_command:
    type: run_command
    after: events.agent_ended
    with:
      access: rw
      run: sleep 1
`
	e.on(e.save(text))
	a, b := e.agent("a"), e.agent("b")
	e.s.Agents.Terminate(agent.ControlRequest{IdempotencyKey: "ta", WorkspaceID: ws, AgentID: a.ID})
	e.s.Agents.Terminate(agent.ControlRequest{IdempotencyKey: "tb", WorkspaceID: ws, AgentID: b.ID})
	e.wait(a.ID, agent.StatusTerminated)
	e.wait(b.ID, agent.StatusTerminated)
	e.flush()
	var ok, refused int
	for _, r := range e.runs() {
		switch r.Status {
		case workflow.RunSucceeded:
			ok++
		case workflow.RunRefused:
			refused++
		}
	}
	if ok != 1 || refused != 1 {
		t.Fatalf("succeeded %d, refused %d: %+v", ok, refused, e.runs())
	}
}

func (e *env) steps(run workflow.Run) map[string]string {
	e.t.Helper()
	d, err := e.s.Workflows.RunDetail(ws, run.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	for _, s := range d.Steps {
		out[s.Action] = s.Status
	}
	return out
}

func TestIfSkipsAStepAndASkippedStepSkipsWhatFollowsIt(t *testing.T) {
	e := setup(t)
	e.on(e.save(`workflow: ifs
name: Ifs
events:
  agent_ended:
    type: agent.terminated
actions:
  skip_notice:
    type: notify
    after: events.agent_ended
    if: event.agent.title == 'other'
    with:
      message: never
  skip_follow_up:
    type: notify
    after: actions.skip_notice
    with:
      message: never either
  greet_agent:
    type: notify
    after: events.agent_ended
    if: event.agent.title == 'mine'
    with:
      message: "Hello ${event.agent.title}"
`))
	e.terminate(e.agent("mine"))
	r := e.runs()
	if len(r) != 1 || r[0].Status != workflow.RunSucceeded {
		t.Fatalf("runs = %+v", r)
	}
	got := e.steps(r[0])
	if got["skip_notice"] != "skipped" || got["skip_follow_up"] != "skipped" || got["greet_agent"] != "done" {
		t.Fatalf("steps = %v", got)
	}
	if n := e.notices(); len(n) != 1 || !strings.Contains(n[0], "Hello mine") {
		t.Fatalf("notices = %q", n)
	}
}

func TestFailedStepFailsTheRunAndOnFailTellsTheOwner(t *testing.T) {
	e := setup(t)
	e.on(e.save(`workflow: failing
name: Failing
events:
  agent_ended:
    type: agent.terminated
actions:
  fail_command:
    type: run_command
    after: events.agent_ended
    on_error: fail
    with:
      access: rw
      run: exit 3
  notify_after_fail:
    type: notify
    after: actions.fail_command
    with:
      message: not reached
  notify_owner_stopped:
    type: notify
    with:
      message: "Stopped: ${run.stopped_because}"
on_fail: actions.notify_owner_stopped
`))
	e.terminate(e.agent("one"))
	r := e.runs()
	if len(r) != 1 || r[0].Status != workflow.RunFailed {
		t.Fatalf("runs = %+v", r)
	}
	got := e.steps(r[0])
	if got["fail_command"] != "failed" || got["notify_owner_stopped"] != "done" || got["notify_after_fail"] != "" {
		t.Fatalf("steps = %v", got)
	}
	if n := e.notices(); len(n) != 1 || !strings.Contains(n[0], "Stopped: actions.fail_command failed") {
		t.Fatalf("notices = %q", n)
	}
}

func TestRunsPerHourLimitRefusesTheNext(t *testing.T) {
	e := setup(t)
	e.on(e.save(strings.Replace(tellMe, "name: Tell me", "name: Tell me\nlimits:\n  runs_per_hour: 1", 1)))
	e.terminate(e.agent("one"))
	e.terminate(e.agent("two"))
	r := e.runs()
	if len(r) != 2 || r[0].Status != workflow.RunRefused || r[1].Status != workflow.RunSucceeded {
		t.Fatalf("runs = %+v", r)
	}
	if !strings.Contains(r[0].Info.StoppedBecause, "runs_per_hour") {
		t.Fatalf("the refusal does not say which limit: %q", r[0].Info.StoppedBecause)
	}
	if n := e.notices(); len(n) != 1 {
		t.Fatalf("a refused run did something: %q", n)
	}
}

func TestStopEndsARunningStep(t *testing.T) {
	e := setup(t)
	e.on(e.save(strings.Replace(command, "run: printf", "run: sleep 30; printf", 1)))
	a := e.agent("one")
	if _, err := e.s.Agents.Terminate(agent.ControlRequest{IdempotencyKey: "t", WorkspaceID: ws, AgentID: a.ID}); err != nil {
		t.Fatal(err)
	}
	var run workflow.Run
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if r := e.runs(); len(r) == 1 && e.steps(r[0])["write_file"] == "running" {
			run = r[0]
			break
		}
	}
	if run.ID == 0 {
		t.Fatalf("the command never started: %+v", e.runs())
	}
	if err := e.s.Workflows.Stop(ws, run.ID); err != nil {
		t.Fatal(err)
	}
	e.flush()
	got, _ := e.s.Workflows.RunDetail(ws, run.ID)
	if got.Run.Status != workflow.RunStopped || !strings.Contains(got.Run.Info.StoppedBecause, "stopped") {
		t.Fatalf("run = %+v", got.Run)
	}
	if err := e.s.Workflows.Stop(ws, run.ID); err == nil {
		t.Error("stopped a run that had finished")
	}
}

func TestRestartEndsACommandThatWasRunningAndFinishesTheRun(t *testing.T) {
	e := setup(t)
	it := e.on(e.save(command))
	// What a crash leaves: a run going, its command step running.
	db := e.s.DB()
	info, _ := json.Marshal(workflow.RunInfo{Cause: &workflow.Cause{ID: "x", Kind: "agent.terminated", Entry: "agent_ended", View: map[string]any{}}, StartedBy: "events.agent_ended", Depth: 1})
	res, err := db.Exec(`INSERT INTO workflow_runs (workspace_id, workflow_id, slug, text_hash, status, started_at, info_json) VALUES (?,?,?,?,?,?,?)`,
		ws, it.ID, it.Slug, it.Hash, workflow.RunRunning, "2026-12-24T10:00:00Z", string(info))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO workflow_steps (run_id, action, visit, attempt, status, started_at, data_json) VALUES (?,?,?,?,?,?,?)`,
		id, "write_file", 1, 1, workflow.StepRunning, "2026-12-24T10:00:01Z", "{}"); err != nil {
		t.Fatal(err)
	}
	e.s.Close()
	e.open()
	var d workflow.RunDetail
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if d, err = e.s.Workflows.RunDetail(ws, id); err != nil || d.Run.Status != workflow.RunRunning {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if d.Run.Status != workflow.RunFailed {
		t.Fatalf("run = %+v", d.Run)
	}
	var step workflow.Step
	for _, s := range d.Steps {
		if s.Action == "write_file" {
			step = s
		}
	}
	if step.Status != workflow.StepFailed || !step.Data.Interrupted || !strings.Contains(step.Data.Error, "restart") {
		t.Fatalf("step = %+v", step)
	}
	if exists(filepath.Join(e.root, "wf-out.txt")) {
		t.Fatal("the interrupted command was run again")
	}
}

func TestDeleteStopsItsRunsAndRemovesItsHistory(t *testing.T) {
	e := setup(t)
	it := e.on(e.save(tellMe))
	e.terminate(e.agent("one"))
	if len(e.runs()) != 1 {
		t.Fatalf("runs = %+v", e.runs())
	}
	if err := e.s.Workflows.Delete(ws, it.ID); err != nil {
		t.Fatal(err)
	}
	if l, _ := e.s.Workflows.Workflows(ws); len(l) != 0 {
		t.Fatalf("workflows = %+v", l)
	}
	if r := e.runs(); len(r) != 0 {
		t.Fatalf("a deleted workflow's runs stayed: %+v", r)
	}
	var n int
	e.s.DB().QueryRow(`SELECT COUNT(*) FROM workflow_steps`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d steps stayed", n)
	}
}
