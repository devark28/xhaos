// Package run executes model turns for agents. The server owns execution:
// turns continue when no browser is connected. One turn runs per agent at a
// time; owner messages that arrive meanwhile queue exactly one more turn.
// A turn loops model call → tool calls → results until the model stops
// calling tools, or a call waits for the owner (the agent needs attention;
// the owner's decision wakes it again).
package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/classifier"
	"github.com/devark28/xhaos/app/danger"
	"github.com/devark28/xhaos/app/egress"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/retry"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/secret"
	"github.com/devark28/xhaos/app/skill"
	"github.com/devark28/xhaos/app/tool"
	"github.com/devark28/xhaos/app/usage"
)

// Delta is a live, unpersisted text chunk of an agent's reply in progress.
// Reset, with no Text, says the draft so far is void: the call failed
// part-way and is being tried again from the start.
type Delta struct {
	WorkspaceID string `json:"workspaceId"`
	AgentID     int64  `json:"agentId"`
	Text        string `json:"text"`
	Reset       bool   `json:"reset,omitempty"`
}

// Notifier delivers live-only notifications (not part of the event log).
type Notifier func(Delta)

type key struct {
	workspace string
	agent     int64
}

type Runner struct {
	explaining atomic.Bool // a classifier reason is being written (see explainSoon)
	agents     *agent.Store
	providers  *provider.Store
	notify     Notifier
	// ProjectRoot, when set, maps an agent's project to the folder its tools
	// work in. Agents in different projects cannot see each other's files.
	ProjectRoot func(workspaceID string, projectID int64) (string, error)
	// Memories, when set, returns the memory index for the agent's system
	// prompt: the workspace memories and the agent's own notes (rebuilt every
	// turn, so it survives compaction).
	Memories func(workspaceID string, a agent.Agent) string
	// Files reads attachments sent with owner messages.
	Files *attachment.Store
	// Extras add tools beyond the built-in ones (MCP servers, channels and
	// spawn_agent). Their calls pass the same gate as the built-in tools.
	Extras []ExternalTools
	// Profiles give agents with a role their own system prompt and tools
	// (the supervisor chat). Agents without one get the usual.
	Profiles map[string]Profile
	// OnFinal, when set, receives an agent's final answer when a turn ends
	// with one (channels use it to report a subagent's result to its parent).
	OnFinal func(a agent.Agent, answer string)
	// OnTool, when set, is told after each built-in tool call has run, with
	// the folder it ran in and its error (nil: it succeeded). The hooks use
	// it to learn which worktrees and files an agent made (package hook).
	OnTool func(ws string, a agent.Agent, root string, call tool.Call, err error)
	// Sandbox confines agents' shell commands (package sandbox).
	Sandbox sandbox.Config
	// CommandEnv, when set, gives the environment variables of Settings →
	// Command environment for an agent's shell command (cmdenv.Service.For):
	// the agent and its project's folder in, NAME=value out. It is called as
	// each command is built, so nothing can run first. A command's own
	// assignment still wins, and sealed commands (with secrets) skip it.
	CommandEnv func(workspaceID string, agentID, projectID int64, root string) []string
	// Guard keeps protected git state as it was around a dangerously allowed
	// agent's commands (package danger).
	Guard *danger.Service
	// Skills lists skills in the system prompt and gives bash calls their
	// folders (package skill).
	Skills *skill.Service
	// Worktrees, when set, lists the git worktrees an agent created (package
	// hook records them), so a fork is told which are its sources'.
	Worktrees func(workspaceID string, agentID int64) []string
	// Secrets and Egress give bash calls secrets, in a sealed environment
	// whose network goes through the proxy (package secret, egress).
	Secrets *secret.Sealer
	Egress  *egress.Proxy
	// ModelSwitch, when set, gives agents set_model: asking the owner to
	// switch their own model (selfmodel.go).
	ModelSwitch *ModelSwitch
	// Usage, when set, counts the tokens of every model call.
	Usage *usage.Recorder
	// Limits, when set, knows which providers are out of limit: a turn on one
	// stops with its message instead of calling it (package limit).
	Limits LimitGate
	// Classifier, when set, may allow an ordinary command the policy would
	// ask about (package classifier); it never overrules a deny.
	Classifier *classifier.Classifier

	titling  map[key]bool // titles asked for since start (at most once each)
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	mu       sync.Mutex
	active   map[key]bool         // value: another turn requested while running
	sessions map[key]*llm.Session // survives idle turns; removed on stop/termination
	stops    map[key]context.CancelFunc
}

// New creates a runner whose tools work inside root.
func New(agents *agent.Store, providers *provider.Store, notify Notifier) *Runner {
	if notify == nil {
		notify = func(Delta) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Runner{agents: agents, providers: providers, notify: notify, ctx: ctx, cancel: cancel, active: map[key]bool{}, stops: map[key]context.CancelFunc{}}
}

// ExternalTools is a source of extra tools (MCP servers, channels). Calls
// receive the calling agent.
type ExternalTools interface {
	Specs(workspaceID string) []llm.Tool
	Owns(name string) bool
	Prepare(workspaceID string, a agent.Agent, c llm.ToolCall) (tool.Call, error)
	Execute(ctx context.Context, workspaceID string, a agent.Agent, call tool.Call) (string, error)
}

// Profile is what an agent's role changes: its system prompt, the tools only
// it has, and which of the usual tools it keeps. The role's tools pass the
// same policy gate as every other tool, and its agent has no project folder.
type Profile struct {
	// System is the system prompt (fixed per agent, like SystemPrompt).
	System func(a agent.Agent) string
	// Tools are the role's own tools; no other agent lists or runs them.
	Tools ExternalTools
	// Keep says which of the usual tools (built-in, channels, memory...) the
	// role keeps; the others are neither listed nor run.
	Keep func(name string) bool
}

// profile is the profile of the agent's role, if it has one.
func (r *Runner) profile(a agent.Agent) (Profile, bool) {
	if a.Role == "" {
		return Profile{}, false
	}
	p, ok := r.Profiles[a.Role]
	return p, ok
}

// specs lists every tool an agent in the workspace can call.
func (r *Runner) specs(ws string, a agent.Agent) []llm.Tool {
	specs := append(append(append(tool.Specs(), attachTools{r}.Specs(ws)...), titleTools{r}.Specs(ws)...), selfModel{r}.Specs(ws)...)
	for _, x := range r.Extras {
		specs = append(specs, x.Specs(ws)...)
	}
	if p, ok := r.profile(a); ok {
		specs = slices.DeleteFunc(specs, func(t llm.Tool) bool { return !p.Keep(t.Name) })
		if p.Tools != nil {
			specs = append(specs, p.Tools.Specs(ws)...)
		}
	}
	return specs
}

// extra is the source of a tool the agent may call, or nil for a built-in
// tool. A name the agent's role does not keep has no source and no built-in
// either: prepare refuses it.
func (r *Runner) extra(a agent.Agent, name string) ExternalTools {
	if p, ok := r.profile(a); ok && p.Tools != nil && p.Tools.Owns(name) {
		return p.Tools
	}
	if (attachTools{r}).Owns(name) {
		return attachTools{r}
	}
	if (titleTools{r}).Owns(name) {
		return titleTools{r}
	}
	if (selfModel{r}).Owns(name) {
		return selfModel{r}
	}
	for _, x := range r.Extras {
		if x.Owns(name) {
			return x
		}
	}
	return nil
}

func (r *Runner) prepare(root, ws string, a agent.Agent, c llm.ToolCall) (tool.Call, error) {
	if p, ok := r.profile(a); ok && !(p.Tools != nil && p.Tools.Owns(c.Name)) && !p.Keep(c.Name) {
		return tool.Call{ID: c.ID, Name: c.Name}, fmt.Errorf("%s is not a tool this chat has", c.Name)
	}
	if x := r.extra(a, c.Name); x != nil {
		return x.Prepare(ws, a, c)
	}
	call, err := tool.Prepare(root, c)
	if err != nil || len(call.Secrets) == 0 {
		return call, err
	}
	if r.Secrets == nil || r.Egress == nil {
		return call, errors.New("secrets are not available on this server")
	}
	use, err := r.Secrets.Check(ws, a, call.Secrets)
	if err != nil {
		return call, err
	}
	// Each use asks, unless every secret is trusted to this agent.
	if !use.Trusted {
		call.Effect = policy.EffectSecret
	}
	call.Preview = use.Preview
	return call, nil
}

// skillDirs gives a bash call the folders of the skills it names, read-only,
// as $SKILL_<NAME>.
func (r *Runner) skillDirs(ws string, a agent.Agent, call tool.Call) (sandbox.Extra, error) {
	if len(call.Skills) == 0 {
		return sandbox.Extra{}, nil
	}
	if r.Skills == nil {
		return sandbox.Extra{}, errors.New("skills are not available on this server")
	}
	dirs, err := r.Skills.Dirs(ws, a.ProjectID, call.Skills)
	if err != nil {
		return sandbox.Extra{}, err
	}
	var x sandbox.Extra
	for name, dir := range dirs {
		x.Read = append(x.Read, dir)
		x.Env = append(x.Env, "SKILL_"+skill.EnvName(name)+"="+dir)
	}
	return x, nil
}

// lockBreak says why a dangerously allowed agent's command would do what
// cannot be undone afterwards (see danger.CheckCommand).
func lockBreak(a agent.Agent, call tool.Call) string {
	if call.Name != "bash" || a.Danger == nil {
		return ""
	}
	return danger.CheckCommand(call.Summary)
}

// sealed runs a bash call that holds secrets: values as environment
// variables, network only to their hosts through the proxy, values
// scrubbed from the output.
func (r *Runner) sealed(ctx context.Context, root, ws string, a agent.Agent, call tool.Call) (string, error) {
	values, use, err := r.Secrets.Open(ws, a, call.Secrets)
	if err != nil {
		return "", err
	}
	proxyURL, release := r.Egress.Lease(use.Rules)
	defer release()
	env := []string{"GIT_TERMINAL_PROMPT=0", "NO_PROXY=", "no_proxy=", "XHAOS_PROXY=" + proxyURL}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "https_proxy", "http_proxy", "all_proxy"} {
		env = append(env, k+"="+proxyURL)
	}
	var keys []string
	for name, v := range values {
		if use.Kinds[name] == secret.KindSSH {
			keys = append(keys, name)
			continue
		}
		env = append(env, name+"="+v)
	}
	sort.Strings(keys)
	extra, err := r.skillDirs(ws, a, call)
	if err != nil {
		return "", err
	}
	sealed := sandbox.Sealed{Env: env, ProxyPort: r.Egress.Port(), Extra: extra}
	if len(keys) > 0 {
		sealed.Setup = func(scratch string) ([]string, error) {
			return sshSetup(scratch, keys, values, use, r.Secrets.KnownHosts(ws, keys[0]))
		}
		sealed.Done = func(scratch string) {
			if b, err := os.ReadFile(filepath.Join(scratch, "home", ".ssh", "known_hosts")); err == nil {
				for _, k := range keys {
					r.Secrets.RememberHosts(ws, k, string(b))
				}
			}
		}
	}
	scrub := func(s string) string { return secret.Scrub(strings.ReplaceAll(s, proxyURL, "[proxy]"), values) }
	return tool.ExecuteSealed(ctx, root, r.Sandbox, call, sealed, scrub)
}

// sshSetup gives a sealed command its SSH keys: each key in a file ($NAME is
// its path), an ssh config that uses it for its hosts and reaches them only
// through the proxy (the server's binary as ProxyCommand), the host keys
// accepted before, and ssh/scp/sftp wrappers on PATH that use that config
// (ssh reads ~/.ssh from the real home otherwise, which the sandbox hides).
// git uses it through GIT_SSH_COMMAND.
func sshSetup(scratch string, keys []string, values map[string]string, use secret.Use, known string) ([]string, error) {
	dir := filepath.Join(scratch, "home", ".ssh")
	bin := filepath.Join(scratch, "bin")
	for _, d := range []string{dir, bin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	config := filepath.Join(dir, "config")
	var cfg strings.Builder
	var env []string
	for _, name := range keys {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(values[name]), 0o600); err != nil {
			return nil, err
		}
		env = append(env, name+"="+path)
		for _, h := range use.Hosts[name] {
			user, host, port := "", h, "22"
			if u, rest, ok := strings.Cut(h, "@"); ok {
				user, host = u, rest
			}
			if hh, pp, err := net.SplitHostPort(host); err == nil {
				host, port = hh, pp
			}
			fmt.Fprintf(&cfg, "Host %s\n  HostName %s\n  Port %s\n  IdentityFile %s\n  IdentitiesOnly yes\n", host, host, port, path)
			if user != "" {
				fmt.Fprintf(&cfg, "  User %s\n", user)
			}
		}
	}
	fmt.Fprintf(&cfg, "Host *\n  ProxyCommand %s\n  UserKnownHostsFile %s\n  GlobalKnownHostsFile /dev/null\n  StrictHostKeyChecking accept-new\n  BatchMode yes\n  ForwardAgent no\n",
		egress.ConnectCommand(self), filepath.Join(dir, "known_hosts"))
	if err := os.WriteFile(config, []byte(cfg.String()), 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(known), 0o600); err != nil {
		return nil, err
	}
	for _, prog := range []string{"ssh", "scp", "sftp"} {
		real, err := exec.LookPath(prog)
		if err != nil {
			continue
		}
		script := fmt.Sprintf("#!/bin/sh\nexec %q -F %q \"$@\"\n", real, config)
		if err := os.WriteFile(filepath.Join(bin, prog), []byte(script), 0o700); err != nil {
			return nil, err
		}
	}
	env = append(env, "PATH="+bin+":"+os.Getenv("PATH"), fmt.Sprintf("GIT_SSH_COMMAND=%s -F %q", filepath.Join(bin, "ssh"), config))
	return env, nil
}

// explainLater writes the classifier's reason for a call it allowed into the
// call's tool state. It runs in the background, after the call was recorded
// as allowed; the answer's time is not part of the call's wait.
func (r *Runner) explainLater(ws string, agentID int64, callID string, req classifier.Request) {
	text := r.Classifier.Explain(context.Background(), req)
	if err := r.agents.SetToolReason(ws, agentID, callID, text); err != nil {
		slog.Error("run: record the classifier's reason", "agent", agentID, "err", err)
	}
}

// explainSoon starts explainLater unless one is still running: the classifier
// answers one request at a time, so a reason that would queue behind another
// is dropped (its card then says only that the model allowed the call).
func (r *Runner) explainSoon(ws string, agentID int64, callID string, req classifier.Request) {
	if !r.explaining.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer r.explaining.Store(false)
		r.explainLater(ws, agentID, callID, req)
	}()
}

// noNetReason is the card's reason when the model is not asked because its
// allow could not be given the no-network rule.
const noNetReason = "the local classifier does not decide it: a command it allows must run with no network, which needs the sandbox on a kernel with Landlock ABI 4 or newer"

// noNetNote is added to the output of a command the local model allowed when
// it fails: the failure may be for want of the network, which that command
// does not get (the owner can run it with the network).
const noNetNote = "(ran without network (allowed by the local model); ask the owner to run it with network)"

// execute runs an allowed call. noNet is true when the local model allowed it
// (ToolData.ViaModel): a bash command then runs with no TCP connections.
func (r *Runner) execute(ctx context.Context, root, ws string, a agent.Agent, call tool.Call, noNet bool) (string, error) {
	// While dangerously allowed, git is checked around each command: what it
	// did to protected branches or the project's checkout is undone.
	if call.Name == "bash" && r.Guard != nil && a.DangerActive(time.Now()) {
		before, err := r.Guard.Capture(root)
		out, runErr := r.run(ctx, root, ws, a, call, noNet)
		if err == nil {
			if note := r.Guard.Repair(root, before); note != "" {
				out = strings.TrimRight(out, "\n") + "\n\n" + note
			}
		}
		return out, runErr
	}
	return r.run(ctx, root, ws, a, call, noNet)
}

// run runs a call: an extra tool, a sealed command (with secrets), or a
// built-in tool.
func (r *Runner) run(ctx context.Context, root, ws string, a agent.Agent, call tool.Call, noNet bool) (string, error) {
	if x := r.extra(a, call.Name); x != nil {
		return x.Execute(ctx, ws, a, call)
	}
	if len(call.Secrets) > 0 {
		return r.sealed(ctx, root, ws, a, call)
	}
	extra, err := r.skillDirs(ws, a, call)
	if err != nil {
		return "", err
	}
	extra.NoNet = noNet
	// The hooks' variables go first, so the skills' folders (SKILL_*) are
	// never replaced; a command's own assignment beats them all.
	if call.Name == "bash" && r.CommandEnv != nil {
		extra.Env = append(r.CommandEnv(ws, a.ID, a.ProjectID, root), extra.Env...)
	}
	return tool.ExecuteWith(ctx, root, r.Sandbox, extra, call)
}

// Catalog lists the runner's own tools beyond tool.Specs (read_attachment,
// propose_title, set_model), for the Tools panel.
func (r *Runner) Catalog() []tool.Info {
	return append(append(attachTools{r}.Catalog(), titleTools{r}.Catalog()...), selfModel{r}.Catalog()...)
}

// rootFor is the folder an agent's tools work in.
func (r *Runner) rootFor(a agent.Agent) (string, error) {
	if _, ok := r.profile(a); ok {
		return "", nil // a role with its own tools works in no folder
	}
	if a.ProjectID == 0 || r.ProjectRoot == nil {
		return "", errors.New("this agent has no project; its tools have no folder to work in")
	}
	return r.ProjectRoot(a.WorkspaceID, a.ProjectID)
}

// Resume continues agents left running by a previous server process.
// Resume continues a workspace's agents left running by a previous server
// process (once its key is available: they need its provider keys).
func (r *Runner) Resume(ws string) {
	agents, err := r.agents.Running()
	if err != nil {
		slog.Error("run: resume", "err", err)
		return
	}
	for _, a := range agents {
		if a.WorkspaceID == ws {
			r.Kick(a.WorkspaceID, a.ID)
		}
	}
}

// Kick schedules a turn for the agent. It never blocks.
func (r *Runner) Kick(workspaceID string, agentID int64) {
	k := key{workspaceID, agentID}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return
	}
	if _, running := r.active[k]; running {
		r.active[k] = true
		return
	}
	r.active[k] = false
	r.wg.Add(1)
	go r.loop(k)
}

// Close cancels running turns and waits for them to stop.
func (r *Runner) Close() {
	r.cancel()
	r.wg.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, session := range r.sessions {
		_ = session.Close()
		delete(r.sessions, k)
	}
}

// Stop cancels the agent's running turn and drops a queued one. It reports
// whether a turn was running.
func (r *Runner) Stop(workspaceID string, agentID int64) bool {
	k := key{workspaceID, agentID}
	r.mu.Lock()
	stop, running := r.stops[k]
	if running {
		stop()
		r.active[k] = false
	}
	session := r.sessions[k]
	delete(r.sessions, k)
	r.mu.Unlock()
	if session != nil {
		_ = session.Close()
	}
	return running
}

// sessionLocked is called while installing the turn's cancellation function.
func (r *Runner) sessionLocked(k key) *llm.Session {
	if r.sessions == nil {
		r.sessions = map[key]*llm.Session{}
	}
	if r.sessions[k] == nil {
		r.sessions[k] = &llm.Session{}
	}
	return r.sessions[k]
}

func (r *Runner) loop(k key) {
	defer r.wg.Done()
	for {
		r.mu.Lock()
		ctx, stop := context.WithCancel(r.ctx)
		r.stops[k] = stop
		session := r.sessionLocked(k)
		r.mu.Unlock()
		r.turn(ctx, k.workspace, k.agent, session)
		stop()
		r.mu.Lock()
		delete(r.stops, k)
		if again := r.active[k]; again && r.ctx.Err() == nil {
			r.active[k] = false
			r.mu.Unlock()
			continue
		}
		delete(r.active, k)
		r.mu.Unlock()
		return
	}
}

// maxSteps bounds model calls per wake-up, so a looping agent stops and asks.
// A dangerously-allowed session may raise or lift it (callLimit).
const maxSteps = 40

// callLimit is the limit on model calls in a row for a at now: the
// session's while dangerously allowed, else maxSteps. 0 means none.
func callLimit(a agent.Agent, now time.Time) int {
	if a.DangerActive(now) && a.Danger.Calls != 0 {
		if a.Danger.Calls == agent.NoCallLimit {
			return 0
		}
		return a.Danger.Calls
	}
	return maxSteps
}

// SystemPrompt is fixed per agent so every turn of a conversation sends the
// same system prompt (a requirement for replaying thinking blocks and for
// the prompt cache). It leaves out the title, which the model may rewrite
// after the first turn; the task is in the first message anyway.
func SystemPrompt(a agent.Agent, root string) string {
	return fmt.Sprintf("You are agent #%d in Xhaos, an agent workspace.\n"+
		"The workspace is the directory %s. Use the tools to read, search, and change files there and to run commands. "+
		"Paths are relative to the workspace. Depending on your policy (access %s, review %s, commits %s), "+
		"changes and commands may wait for the user to allow or deny them; a denied call is the user's answer, so do not retry it unchanged. "+
		"When you need a decision or information only the user has, ask with ask_user instead of guessing. "+
		"Other agents work in this workspace, some in other projects; you cannot see their files, so coordinate through channels (agents_list, channel_create, channel_send). "+
		"Messages from other agents arrive marked [channel #N]. Use spawn_agent to hand a self-contained task to a subagent. "+
		"When you start a new task or your focus clearly changes, so that your title in the user's list no longer fits, propose a new one with propose_title (not every turn); it returns at once, so keep working. "+
		"Read before you edit, keep changes small, and reply to the user in concise Markdown.",
		a.ID, root, a.Policy.Access, a.Policy.Review, a.Policy.Commit)
}

// stopped marks the agent paused after its turn was cancelled by the owner.
// On server shutdown it stays running, so Resume continues it next start.
func (r *Runner) stopped(ws string, id int64) {
	if r.ctx.Err() == nil {
		_ = r.agents.SetStatus(ws, id, agent.StatusPaused)
	}
}

func (r *Runner) turn(ctx context.Context, ws string, id int64, session *llm.Session) {
	a, err := r.agents.Get(ws, id)
	if err != nil || a.Status == agent.StatusTerminated {
		return
	}
	fail := func(msg string) {
		_ = r.agents.Append(ws, id, agent.MessageData{From: agent.FromSystem, Body: msg})
		_ = r.agents.SetStatus(ws, id, agent.StatusAttention)
	}
	var (
		adapter  llm.Adapter
		creds    llm.Credentials
		kind     string
		budget   int64
		overflow bool // the model rejected the request as too long; compact once
	)
	for step := 0; ; step++ {
		if ctx.Err() != nil {
			r.stopped(ws, id)
			return
		}
		if step > 0 {
			// The owner may have changed the policy during the turn: the
			// next calls (and the system prompt that names it) use the new one.
			if fresh, err := r.agents.Get(ws, id); err == nil {
				a.Policy = fresh.Policy
			}
		}
		history, err := r.agents.Messages(ws, id)
		if err != nil {
			slog.Error("run: load transcript", "agent", id, "err", err)
			return
		}
		conv := Conversation(history)
		if len(conv) == 0 {
			return
		}
		// The latest reply's tool calls are settled before anything else, even
		// when the owner wrote meanwhile: results must follow their calls.
		if i := lastReply(conv); i >= 0 && len(conv[i].Calls) > 0 && (i+1 == len(conv) || conv[i+1].From != agent.FromTool) {
			if !r.settle(ctx, ws, a, conv[i], budget) {
				return
			}
			continue
		}
		if conv[len(conv)-1].From == agent.FromAgent {
			return // answered; a queued wake-up found nothing new
		}
		if limit := callLimit(a, time.Now()); limit > 0 && step >= limit {
			fail(fmt.Sprintf("Stopped after %d model calls in a row. Send a message to let the agent continue.", limit))
			return
		}
		if adapter == nil {
			if a.Provider == "" || a.Model == "" {
				fail("No model is selected for this agent. Add a provider in Settings → Providers, then create the agent with a model.")
				return
			}
			p, c, err := r.providers.Credentials(ws, a.Provider)
			if err != nil {
				fail(fmt.Sprintf("Cannot use provider %q: %v. Check Settings → Providers.", a.Provider, err))
				return
			}
			if adapter = r.providers.Adapter(p.Kind); adapter == nil {
				fail(fmt.Sprintf("Provider kind %q has no adapter.", p.Kind))
				return
			}
			creds, kind, budget = c, p.Kind, p.Budget()
			r.maybeTitle(ws, a, adapter, creds, kind, conv)
		}

		// Keep the request within the model's context: summarize the older
		// part of the conversation when it nears the budget.
		last := latestCompaction(history)
		if overflow || estimate(conv, last) > int64(float64(budget)*compactAt) {
			forced := overflow
			overflow = false
			if why := compactionStorm(history, conv); why != "" {
				fail(why)
				return
			}
			switch err := r.compact(ctx, ws, a, adapter, creds, kind, budget, conv, last); {
			case err == nil:
				_ = session.Reset()
				continue
			case ctx.Err() != nil:
				r.stopped(ws, id)
				return
			case forced && func() bool { _, ok := llm.AsLimit(err); return ok }():
				msg, _ := r.limited(ws, a, kind, err)
				fail(msg)
				return
			case forced:
				fail(fmt.Sprintf("The conversation is too long for %s and could not be compacted: %v", a.Model, err))
				return
			default:
				slog.Warn("run: compaction skipped", "agent", id, "err", err)
			}
		}

		root, err := r.rootFor(a)
		if err != nil {
			fail(fmt.Sprintf("Cannot use the agent's project: %v.", err))
			return
		}
		system := SystemPrompt(a, root)
		if p, ok := r.profile(a); ok {
			system = p.System(a)
		}
		if a.ForkOf != 0 {
			system += "\n\n" + ForkPrompt(a, r.worktreeGuide(ws, a, root), r.sourceWorktrees(ws, a))
		}
		if r.Memories != nil {
			system += "\n\n" + r.Memories(ws, a)
		}
		if r.Skills != nil {
			if index := r.Skills.Index(ws, a.ProjectID); index != "" {
				system += "\n\n" + index
			}
		}
		turn := llm.Turn{Session: session, Model: a.Model, System: system, Tools: r.specs(ws, a)}
		prefix := Prefix(turn)
		start, madeAt := 0, 0
		if last != nil {
			// The model sees the summary, then the messages after it.
			start, madeAt = last.Covers, last.Seen
			turn.Messages = append(turn.Messages, llm.Message{Role: "user", Text: summaryIntro + last.Body})
		}
		// What the model reads. why is empty when images may be sent; else it
		// says why they are left out, and a note takes the place of each.
		head := turn.Messages // the summary, if any
		messages := func(why string) []llm.Message {
			msgs := slices.Clone(head)
			for i, m := range conv[start:] {
				// Replies made before the latest compaction were made on a longer
				// history; their thinking does not replay on the shorter one.
				stale := start+i < madeAt
				switch m.From {
				case agent.FromOwner, agent.FromChannel, agent.FromSchedule:
					msgs = append(msgs, r.userMessage(ws, m, why))
				case agent.FromTool:
					msgs = append(msgs, r.toolMessage(ws, why, m))
				default:
					msgs = append(msgs, llm.Message{Role: "assistant", Text: m.Body, RawKind: m.Provider, Raw: m.Raw, Calls: m.Calls, StripThinking: m.Prefix != prefix || stale || m.Model != "" && m.Model != a.Model})
				}
			}
			return msgs
		}
		images := r.imagesOf(ws, a)
		turn.Messages = messages(images.Why())

		_ = r.agents.SetStatus(ws, id, agent.StatusRunning)
		if r.Limits != nil {
			// A provider known to be out of limit is not called: its reset time is the answer.
			if msg, blocked := r.Limits.Blocked(ws, a.Provider, kind, a.Model); blocked {
				fail(msg)
				return
			}
		}
		began := time.Now()
		res, err := r.stream(ctx, ws, a, adapter, creds, turn)
		r.count(ws, a, kind, usage.Turn, began, res, err)
		if err != nil && ctx.Err() == nil && images.Sends() && hasImages(turn.Messages) && llm.ImageRefused(err) {
			// The provider refused an image: this model cannot take them. Learn
			// it, and ask again at once with a note where each image was.
			why := r.learnNoImages(ws, a, images, err)
			_ = session.Reset() // a CLI's own copy of the conversation holds the image
			turn.Messages = messages(why)
			began = time.Now()
			res, err = r.stream(ctx, ws, a, adapter, creds, turn)
			r.count(ws, a, kind, usage.Turn, began, res, err)
		}
		if err != nil {
			if ctx.Err() != nil {
				r.stopped(ws, id)
				return
			}
			if msg, ok := r.limited(ws, a, kind, err); ok {
				fail(msg)
				return
			}
			if tooLong(err) && last == nil || tooLong(err) && last.Seen < len(conv) {
				overflow = true // compact what is there, then try again
				continue
			}
			fail(fmt.Sprintf("Model call failed (%s %s): %v", kind, a.Model, err))
			return
		}
		reply := agent.MessageData{From: agent.FromAgent, Body: res.Text, Provider: kind, Model: a.Model, Raw: res.Raw, Seen: len(conv), Calls: res.Calls, Stop: res.StopReason, Prefix: prefix, InputTokens: res.Context()}
		if res.Text != "" || len(res.Raw) > 0 || len(res.Calls) > 0 {
			if err := r.agents.Append(ws, id, reply); err != nil {
				slog.Error("run: save reply", "agent", id, "err", err)
				return
			}
		}
		if len(res.Calls) > 0 {
			continue // settle them next
		}
		switch res.StopReason {
		case "refusal":
			fail("The model declined this request. Rephrase it, or choose another model for a new agent.")
		case "max_tokens":
			fail("The reply hit the output limit and may be cut off. Ask the agent to continue.")
		default:
			_ = r.agents.SetStatus(ws, id, agent.StatusComplete)
			if r.OnFinal != nil && res.Text != "" {
				r.OnFinal(a, res.Text)
			}
		}
		return
	}
}

// Prefix fingerprints a turn's system prompt and tools. Replies made under
// another prefix (an older build's prompt, for example) cannot replay their
// thinking: the provider rejects it as bound to a different conversation.
// Comparing recorded fingerprints keeps the strip deterministic, so every
// later request sends the same history.
func Prefix(t llm.Turn) string {
	tools, _ := json.Marshal(t.Tools)
	sum := sha256.Sum256(append([]byte(t.System+"\x00"), tools...))
	return hex.EncodeToString(sum[:8])
}

func lastReply(conv []agent.MessageData) int {
	for i := len(conv) - 1; i >= 0; i-- {
		if conv[i].From == agent.FromAgent {
			return i
		}
	}
	return -1
}

// hinted reports whether one of the agent's calls already carries
// classifier.ManualHint.
func hinted(states map[string]agent.ToolData) bool {
	for _, d := range states {
		if strings.Contains(d.Reason, classifier.ManualHint) {
			return true
		}
	}
	return false
}

// settle moves a reply's tool calls through the policy gate. Calls the gate
// allows or denies are decided at once; the rest wait for the owner. When
// every call is decided it runs the allowed ones in order, records their
// results for the model, and returns true.
func (r *Runner) settle(ctx context.Context, ws string, a agent.Agent, reply agent.MessageData, budget int64) bool {
	root, err := r.rootFor(a)
	if err != nil {
		slog.Error("run: project root", "agent", a.ID, "err", err)
		return false
	}
	states, err := r.agents.Tools(ws, a.ID)
	if err != nil {
		slog.Error("run: load tool states", "agent", a.ID, "err", err)
		return false
	}
	record := func(d agent.ToolData) {
		if err := r.agents.RecordTool(ws, a.ID, d); err != nil {
			slog.Error("run: record tool state", "agent", a.ID, "err", err)
		}
		states[d.CallID] = d
	}
	waiting := false
	for _, c := range reply.Calls {
		if st, ok := states[c.ID]; ok {
			waiting = waiting || st.State == agent.ToolPending
			continue
		}
		call, err := r.prepare(root, ws, a, c)
		d := agent.ToolData{CallID: c.ID, Name: c.Name, Effect: call.Effect, Summary: call.Summary, Preview: call.Preview, Commit: call.Commit}
		explain := false // the classifier allowed it and its reason follows in the background
		var creq classifier.Request
		switch {
		case reply.Stop == "max_tokens":
			// The input may be cut off yet still parse; never run it.
			d.State, d.Output = agent.ToolFailed, "Not run: the reply hit the output limit, so this call may be incomplete. Make it again, in smaller pieces if it is large."
		case err != nil:
			d.State, d.Output = agent.ToolFailed, err.Error()
		case call.Effect == tool.Ask:
			// Asking needs no permission; the call waits for the answers.
			d.State, d.Reason = agent.ToolPending, "waiting for your answers"
			waiting = true
		default:
			verdict, reason := a.Policy.Gate(call.Effect, call.Commit)
			by := "policy"
			// Dangerously allow: what would ask runs, except secrets, channels outside
			// the family, deleting the owner's drawing, and switching its own model; git stays on its locked branch.
			if a.DangerActive(time.Now()) {
				if why := lockBreak(a, call); why != "" {
					verdict, reason = policy.Deny, why
				} else if verdict == policy.Ask && call.Effect != policy.EffectSecret && call.Effect != policy.EffectContact && call.Effect != policy.EffectDelete && call.Effect != policy.EffectModel {
					verdict, reason, by = policy.Allow, "", "danger"
				}
			}
			// The project's own absolute path counts as inside it (tool.Relative); the command runs as written.
			cmd := tool.Relative(root, call.Summary)
			cc := classifier.Call{Name: call.Name, Effect: call.Effect, Commit: call.Commit, Command: cmd, Policy: a.Policy, Root: root}
			creq = classifier.Request{Workspace: ws, Agent: a.ID, Project: root, Command: cmd}
			if verdict == policy.Ask && r.Classifier != nil {
				if name, ok := r.Classifier.List(creq, cc); ok { // the built-in list: no model
					verdict, reason, by = policy.Allow, classifier.ReasonPrefix+classifier.ListReason(name), classifier.By
				}
			}
			if verdict == policy.Ask && r.Classifier != nil && classifier.Eligible(cc) {
				if !r.Sandbox.NoNetPossible() {
					// A command the model allows runs with no network: without
					// that, it asks.
					reason = noNetReason
				} else if ok, why := r.Classifier.Decide(ctx, creq); ok {
					verdict, reason, by = policy.Allow, why, classifier.By
					explain = why == ""
					d.ViaModel = true
				} else if why != "" {
					reason = "the local classifier asks: " + why
				}
			}
			// Manual review alone kept the classifier out: say so, once per
			// agent, so the owner knows why it asked.
			if verdict == policy.Ask && by == "policy" && classifier.OnlyManual(cc) && r.Classifier.On() && !hinted(states) {
				reason += "; " + classifier.ManualHint
			}
			d.Reason = reason
			switch verdict {
			case policy.Allow:
				d.State, d.By = agent.ToolAllowed, by
			case policy.Deny:
				d.State, d.By = agent.ToolDenied, by
			default:
				d.State = agent.ToolPending
				waiting = true
			}
		}
		record(d)
		if explain && d.State == agent.ToolAllowed {
			r.explainSoon(ws, a.ID, c.ID, creq)
		}
	}
	if waiting {
		_ = r.agents.SetStatus(ws, a.ID, agent.StatusAttention)
		return false
	}

	_ = r.agents.SetStatus(ws, a.ID, agent.StatusRunning)
	results := make([]llm.ToolResult, 0, len(reply.Calls))
	var seen []attachment.Ref // images the round's read_file calls returned
	perResult, perRound := tool.Caps(r.windowFor(ws, a, budget))
	used := 0 // bytes of results this round has produced so far
	for _, c := range reply.Calls {
		d := states[c.ID]
		// What this result may take: the per-result cap, less what the round
		// has used, but a call late in a round still gets a short answer.
		allow := min(perResult, max(perRound-used, tool.FloorResult))
		if d.State == agent.ToolAllowed {
			if d.By != classifier.By { // the classifier's reason stays with the result
				d.By, d.Reason = "", ""
			}
			if ctx.Err() != nil {
				d.State, d.Output = agent.ToolFailed, "Not run: the agent was stopped."
			} else {
				// An MCP client allowed a commit or push: Xhaos's own command for
				// it runs, not the agent's (package mcpserver).
				run := c
				if d.Run != "" {
					run = withCommand(c, d.Run)
				}
				// Prepare again: files may have changed while the call waited.
				call, err := r.prepare(root, ws, a, run)
				out := ""
				var shown *attachment.Ref // the image a read_file call returned
				if err == nil {
					handled := false
					if call.Name == "read_file" { // an image goes to the model as a file
						out, shown, handled, err = r.readImage(ws, a, root, call)
					}
					if !handled {
						if call.Name == "web_fetch" || call.Name == "read_attachment" || call.Name == "history_read" && tool.ReadsResult(call.Args) {
							call.Args = tool.ClampRead(call.Args, allow-800) // the tool then says where the next part starts
						}
						out, err = r.execute(ctx, root, ws, a, call, d.ViaModel)
					}
					if r.OnTool != nil { // after every built-in call, an image read included
						r.OnTool(ws, a, root, call, err)
					}
				}
				if d.Run != "" {
					out = "Allowed via MCP; Xhaos ran its own command for it instead of yours:\n" + d.Run + "\n\n" + out
				}
				d.State, d.Output = agent.ToolDone, out
				switch {
				case ctx.Err() != nil:
					d.State, d.Output = agent.ToolFailed, "Stopped before it finished.\n"+out
				case err != nil:
					d.State, d.Output = agent.ToolFailed, err.Error()
					if d.ViaModel { // it may have failed for want of the network
						d.Output += "\n" + noNetNote
					}
				}
				if shown != nil && d.State == agent.ToolDone {
					seen = append(seen, *shown)
				}
			}
			record(d)
		}
		res := llm.ToolResult{CallID: c.ID, Content: d.Output}
		switch d.State {
		case agent.ToolDenied:
			res.IsError, res.Content = true, "Denied: "+d.Reason+"."
		case agent.ToolFailed:
			res.IsError = true
		}
		if res.Content == "" {
			res.Content = "(no output)"
		}
		res.Content = tool.Cap(c.Name, res.Content, allow)
		used += len(res.Content)
		results = append(results, res)
	}
	if err := r.agents.Append(ws, a.ID, agent.MessageData{From: agent.FromTool, Results: results, Attachments: seen}); err != nil {
		slog.Error("run: save tool results", "agent", a.ID, "err", err)
		return false
	}
	return true
}

// windowFor is the model's context window in tokens for this agent: the
// budget the run loop already holds, or the provider's own when the turn
// resumed at a tool round before it looked it up.
func (r *Runner) windowFor(ws string, a agent.Agent, budget int64) int64 {
	if budget > 0 {
		return budget
	}
	if r.providers == nil {
		return provider.Provider{}.Budget()
	}
	if p, _, err := r.providers.Credentials(ws, a.Provider); err == nil || p.Kind != "" {
		return p.Budget()
	}
	return provider.Provider{}.Budget()
}

// Conversation orders owner, agent, and tool-result messages as the model saw
// them. The log is in arrival order, so an owner message sent while a turn was
// running sits before that turn's reply; the reply belongs right after the
// messages it saw (its Seen count). Tool results belong right after the reply
// whose calls they answer, ahead of owner messages sent while tools waited.
// System notes are for the owner, not the model.
func Conversation(history []agent.MessageData) []agent.MessageData {
	conv := make([]agent.MessageData, 0, len(history))
	insert := func(at int, m agent.MessageData) {
		conv = append(conv[:at], append([]agent.MessageData{m}, conv[at:]...)...)
	}
	for _, m := range history {
		switch m.From {
		case agent.FromOwner, agent.FromChannel, agent.FromSchedule:
			conv = append(conv, m)
		case agent.FromTool:
			at := len(conv)
			for i := len(conv) - 1; i >= 0; i-- {
				if conv[i].From == agent.FromAgent {
					at = i + 1
					break
				}
			}
			insert(at, m)
		case agent.FromAgent:
			at := len(conv)
			if m.Seen > 0 && m.Seen < at {
				at = m.Seen
			}
			insert(at, m)
		}
	}
	return conv
}

// ---- context management ------------------------------------------------------

// compactAt is the share of the context budget that triggers a compaction.
const compactAt = 0.8

const summaryIntro = "Summary of the earlier conversation (older messages were compacted to save context; Xhaos keeps the full history):\n\n"

const summarizer = `You compact a conversation between a user and a coding agent so the agent can continue without the older messages.
Write a summary that keeps: the user's goals and requirements, decisions and their reasons, what was done (files changed, commands run and their outcomes), what was found, open problems, and the next steps.
Be complete but concise, in Markdown bullet points. Quote exact names, paths, and values. Do not invent anything.
Messages list attached files as (attached name, type, id ...). Keep every attachment's name and id in the summary: the agent reads a file again by its id.`

// latestCompaction returns the newest compaction in the log, or nil.
func latestCompaction(history []agent.MessageData) *agent.MessageData {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].From == agent.FromCompaction {
			return &history[i]
		}
	}
	return nil
}

// estimate approximates the next request's input tokens: the usage reported
// for the latest reply made on the current (possibly compacted) history, plus
// about four characters per token for what came after it.
func estimate(conv []agent.MessageData, last *agent.MessageData) int64 {
	var tokens int64
	start, madeAt, chars := 0, 0, 0
	if last != nil {
		start, madeAt, chars = last.Covers, last.Seen, len(last.Body)
	}
	from := start
	for i := len(conv) - 1; i >= start && i >= madeAt; i-- {
		if conv[i].From == agent.FromAgent && conv[i].InputTokens > 0 {
			tokens, from, chars = spikeChecked(conv, start, i), i, 0
			break
		}
	}
	return tokens + int64((chars+charsOf(conv[from:]))/4)
}

// charsOf counts what a request carries of these messages.
func charsOf(ms []agent.MessageData) int {
	chars := 0
	for _, m := range ms {
		chars += len(m.Body)
		for _, f := range m.Attachments {
			chars += attachmentChars(f)
		}
		for _, r := range m.Results {
			chars += len(r.Content)
		}
		for _, c := range m.Calls {
			chars += len(c.Input)
		}
	}
	return chars
}

// spikeChecked is the reported input tokens of the reply at conv[i], unless
// they are far more than the reply before it plus what was added since: then
// the previous count and the new text stand in for them. A provider that sums
// the requests of a turn reports about twice the context, and acting on one
// such number compacts a conversation that is half full (agent 197 compacted
// six times in 150 messages that way). The reply after it decides: it is
// compared with this one's reported count, so a real jump is believed one
// reply late.
func spikeChecked(conv []agent.MessageData, start, i int) int64 {
	got := conv[i].InputTokens
	for j := i - 1; j >= start; j-- {
		if conv[j].From != agent.FromAgent || conv[j].InputTokens <= 0 {
			continue
		}
		want := conv[j].InputTokens + int64(charsOf(conv[j+1:i])/4)
		if got > want*3/2+spikeSlack {
			return want
		}
		break
	}
	return got
}

// spikeSlack is how far above the expectation a reported count may be before it
// is doubted: images and the system prompt change are not in the character count.
const spikeSlack = 8_000

// cutPoint picks where a compaction ends: the latest point after `after`
// that leaves at least the last message, and where nothing is split: before
// a user message, or before a reply that follows a finished tool round.
func cutPoint(conv []agent.MessageData, after int) int {
	for i := len(conv) - 1; i > after; i-- {
		switch {
		case conv[i].From == agent.FromOwner || conv[i].From == agent.FromChannel || conv[i].From == agent.FromSchedule:
			return i
		case conv[i].From == agent.FromAgent && conv[i-1].From == agent.FromTool:
			return i
		}
	}
	return -1
}

// compact summarizes the conversation up to a cut point with the agent's own
// model and records the summary; nothing is removed from the log.
//
// What is to be summarized can be larger than the model's window: an agent
// switched from a model with a million tokens to one with a hundred thousand
// carries a history the new model cannot read at once. So it is summarized in
// stages, oldest first, each request sized to the budget of the model that
// runs it: stage n gets the summary of stages before it and the next part of
// the history. One record, covering the whole cut, is saved at the end. When it
// all fits, that is a single request, as it always was. The model that runs it
// is the agent's current one, not the one it came from: that provider may be
// gone or without a key, and the owner chose this one.
func (r *Runner) compact(ctx context.Context, ws string, a agent.Agent, adapter llm.Adapter, creds llm.Credentials, kind string, budget int64, conv []agent.MessageData, last *agent.MessageData) error {
	from, summary := 0, ""
	if last != nil {
		from, summary = last.Covers, stripAttachmentLine(last.Body)
	}
	cut := cutPoint(conv, from)
	if cut < 0 {
		return errors.New("no point to compact at yet")
	}
	limit := summaryRequestChars(budget)
	pieces := compactPieces(conv[from:cut], limit/4)
	for len(pieces) > 0 {
		var b strings.Builder
		if summary != "" {
			b.WriteString("Summary so far:\n" + clipText(summary, limit/2) + "\n\nWhat happened next:\n")
		}
		took := 0
		for took < len(pieces) && (took == 0 || b.Len()+len(pieces[took]) <= limit) {
			b.WriteString(pieces[took])
			took++
		}
		pieces = pieces[took:]
		turn := llm.Turn{Model: a.Model, System: summarizer, Messages: []llm.Message{{Role: "user", Text: b.String()}}}
		began := time.Now()
		res, err := adapter.Stream(ctx, creds, turn, func(string) {})
		r.count(ws, a, kind, usage.Compaction, began, res, err)
		if err != nil {
			return err
		}
		if summary = strings.TrimSpace(res.Text); summary == "" {
			return errors.New("the model returned an empty summary")
		}
	}
	summary += attachmentLine(conv[:cut])
	return r.agents.Append(ws, a.ID, agent.MessageData{From: agent.FromCompaction, Body: summary, Covers: cut, Seen: len(conv)})
}

// summaryRequestChars is how much text one summarizing request may carry for a
// model with this budget (tokens): the share that triggers a compaction, at
// about four characters a token, less the instructions. What the model writes
// back is short against that.
func summaryRequestChars(budget int64) int {
	n := int(float64(budget)*compactAt)*4 - len(summarizer)
	if n < 400 {
		n = 400
	}
	return n
}

// compactPieces renders messages for the summarizer, one string per part,
// each clipped to at most max characters (and to its usual limit).
func compactPieces(msgs []agent.MessageData, max int) []string {
	clip := func(s string, n int) string {
		if n > max {
			n = max
		}
		return clipText(s, n)
	}
	var out []string
	for _, m := range msgs {
		switch m.From {
		case agent.FromOwner, agent.FromChannel, agent.FromSchedule:
			var b strings.Builder
			fmt.Fprintf(&b, "\n[user]\n%s\n", clip(m.Body, 4000))
			writeAttached(&b, m.Attachments)
			out = append(out, b.String())
		case agent.FromAgent:
			var b strings.Builder
			if m.Body != "" {
				fmt.Fprintf(&b, "\n[agent]\n%s\n", clip(m.Body, 4000))
			}
			for _, c := range m.Calls {
				fmt.Fprintf(&b, "[agent calls %s %s]\n", c.Name, clip(string(c.Input), 600))
			}
			if b.Len() > 0 {
				out = append(out, b.String())
			}
		case agent.FromTool:
			for _, res := range m.Results {
				state := "result"
				if res.IsError {
					state = "error"
				}
				out = append(out, fmt.Sprintf("[tool %s]\n%s\n", state, clip(res.Content, 1500)))
			}
		}
	}
	return out
}

// writeAttached lists attachments for the summarizer, with their ids.
func writeAttached(b *strings.Builder, files []attachment.Ref) {
	for _, f := range files {
		fmt.Fprintf(b, "(attached %s, %s, id %s)\n", f.Name, f.Type, f.ID)
	}
}

// The lines Xhaos adds to a summary. Each starts with its mark, so the next
// compaction can find and drop it.
const (
	attachmentsMark = "\n\nAttached files you can still read with read_attachment (name, id): "
	shownMark       = "\n\nImages and PDFs shown earlier, no longer visible, and not readable with read_attachment (name, id): "
	// attachmentLimit is how many files each line names: the newest.
	attachmentLimit = 50
	// olderFiles says where the rest are; "ask the owner" until the agent
	// has a tool to search its history.
	olderFiles = "… and %d older: ask the owner"
)

// attachmentLine adds to a summary, from the log, the files sent in msgs:
// the newest attachmentLimit that read_attachment can read (text), then,
// in a shorter note, the images and PDFs that only came with their own
// message. Each file counts once, however often it was sent, whatever the
// summary says. It is empty when there are none.
func attachmentLine(msgs []agent.MessageData) string {
	var readable, shown []string
	seen := map[string]bool{}
	for i := len(msgs) - 1; i >= 0; i-- { // newest first
		for j := len(msgs[i].Attachments) - 1; j >= 0; j-- {
			f := msgs[i].Attachments[j]
			if f.ID == "" || seen[f.ID] {
				continue
			}
			seen[f.ID] = true
			// One short line each, whatever the file is called.
			item := fmt.Sprintf("%.120s (%s)", strings.Join(strings.Fields(f.Name), " "), f.ID)
			if strings.HasPrefix(f.Type, "image/") || f.Type == "application/pdf" {
				shown = append(shown, item)
			} else {
				readable = append(readable, item)
			}
		}
	}
	return listAttachments(attachmentsMark, readable) + listAttachments(shownMark, shown)
}

// listAttachments writes items (newest first) oldest first, at most
// attachmentLimit of them, and how many older ones were left out.
func listAttachments(mark string, items []string) string {
	if len(items) == 0 {
		return ""
	}
	older := len(items) - min(len(items), attachmentLimit)
	items = items[:len(items)-older]
	slices.Reverse(items)
	out := mark + strings.Join(items, "; ")
	if older > 0 {
		out += "; " + fmt.Sprintf(olderFiles, older)
	}
	return out
}

// stripAttachmentLine removes those lines from a summary, so the next
// compaction writes them again from the log instead of summarizing them.
func stripAttachmentLine(summary string) string {
	cut := len(summary)
	for _, mark := range []string{attachmentsMark, shownMark} {
		if i := strings.LastIndex(summary, mark); i >= 0 {
			cut = min(cut, i)
		}
	}
	return summary[:cut]
}

// stream makes one model call of an agent's turn, telling the owner about a
// retry instead of failing the turn: a provider that is briefly busy or a
// connection that resets costs a short wait, not the agent.
func (r *Runner) stream(ctx context.Context, ws string, a agent.Agent, adapter llm.Adapter, creds llm.Credentials, turn llm.Turn) (llm.Result, error) {
	ctx = retry.WithReporter(ctx, func(n retry.Note) {
		if n.Restarted {
			// Part of the reply arrived before the failure: the new attempt
			// streams it again from the start, so the draft is cleared.
			r.notify(Delta{WorkspaceID: ws, AgentID: a.ID, Reset: true})
		}
		_ = r.agents.Append(ws, a.ID, agent.MessageData{From: agent.FromSystem,
			Body: fmt.Sprintf("model call failed (%s), retrying in %s (attempt %d/%d)", n.Reason, roundWait(n.Wait), n.Attempt+1, n.Max)})
	})
	return adapter.Stream(ctx, creds, turn, func(text string) { r.notify(Delta{WorkspaceID: ws, AgentID: a.ID, Text: text}) })
}

// roundWait says a backoff wait the way the owner should read it.
func roundWait(d time.Duration) string {
	if d < time.Second {
		return "a moment"
	}
	return fmt.Sprintf("%d s", int(d.Round(time.Second)/time.Second))
}

// LimitGate says whether a provider's limit stops a call now (limit.Service).
type LimitGate interface {
	// Blocked returns the words to stop with, and true, when provider's model
	// cannot be called until a known time.
	Blocked(workspaceID, provider, kind, model string) (string, bool)
	// Stopped words an llm.LimitError for the owner.
	Stopped(workspaceID, provider, kind string, le *llm.LimitError) string
}

// count records a call's tokens and tells the usage observer how the call
// ended (a failed count is logged, never fatal).
func (r *Runner) count(ws string, a agent.Agent, kind, purpose string, began time.Time, res llm.Result, err error) {
	r.Usage.Call(usage.Call{WorkspaceID: ws, AgentID: a.ID, Provider: a.Provider, Kind: kind, Model: a.Model, Purpose: purpose, Started: began, Result: res, Err: err})
}

// limited reports whether err is a used-up limit, and the owner's words for it.
func (r *Runner) limited(ws string, a agent.Agent, kind string, err error) (string, bool) {
	le, ok := llm.AsLimit(err)
	if !ok {
		return "", false
	}
	if r.Limits != nil {
		return r.Limits.Stopped(ws, a.Provider, kind, le), true
	}
	return le.Error(), true
}

const titler = "You name tasks for a list of agents. Reply with the title only."

// maybeTitle asks the agent's model, once, for a title that says what the
// task is about, replacing the prompt's first line. It runs beside the
// turn and costs one small call.
func (r *Runner) maybeTitle(ws string, a agent.Agent, adapter llm.Adapter, creds llm.Credentials, kind string, conv []agent.MessageData) {
	k := key{ws, a.ID}
	r.mu.Lock()
	if r.titling == nil {
		r.titling = map[key]bool{}
	}
	if r.titling[k] || !r.agents.TitlePending(ws, a.ID) {
		r.mu.Unlock()
		return
	}
	r.titling[k] = true
	r.mu.Unlock()
	task := ""
	for _, m := range conv {
		if m.From == agent.FromOwner && strings.TrimSpace(m.Body) != "" {
			task = m.Body
			break
		}
	}
	if task == "" {
		return
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
		defer cancel()
		turn := llm.Turn{Model: a.Model, System: titler, Small: true, Purpose: "title", Messages: []llm.Message{{Role: "user", Text: "Write a title for this task in 6 to 12 words: plain words saying what will be done, no quotes, no trailing period.\n\nTask:\n" + clipText(task, 3000)}}}
		began := time.Now()
		res, err := adapter.Stream(ctx, creds, turn, func(string) {})
		r.count(ws, a, kind, usage.Title, began, res, err)
		if err != nil {
			slog.Info("run: title", "agent", a.ID, "err", err)
			return
		}
		if t := CleanTitle(res.Text); t != "" {
			if err := r.agents.SetTitle(ws, a.ID, t); err != nil {
				slog.Warn("run: set title", "agent", a.ID, "err", err)
			}
		}
	}()
}

// CleanTitle keeps a model's title to one plain line of 3 to 16 words.
func CleanTitle(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "Title:"), "title:"))
	s = strings.Trim(s, "\"'`*#. ")
	words := strings.Fields(s)
	if len(words) < 3 {
		return ""
	}
	if len(words) > 16 {
		words = words[:16]
	}
	return strings.Join(words, " ")
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + " …[cut]"
}

// tooLong reports a provider error that says the request exceeded the
// model's context window.
func tooLong(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"prompt is too long", "context_length_exceeded", "maximum context length", "context length", "too many tokens", "context window"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// userMessage builds a user message: text attachments are inlined after the
// body, images and PDFs go as files, anything else becomes a note.
func (r *Runner) userMessage(ws string, m agent.MessageData, why string) llm.Message {
	msg := llm.Message{Role: "user", Text: m.Body}
	if len(m.Attachments) == 0 {
		return msg
	}
	var b strings.Builder
	b.WriteString(m.Body)
	for _, ref := range m.Attachments {
		if r.Files == nil {
			fmt.Fprintf(&b, "\n\n(Attached %s could not be read: attachments are not available.)", ref.Name)
			continue
		}
		f, err := r.Files.Load(ws, ref.ID)
		if err != nil {
			fmt.Fprintf(&b, "\n\n(Attached %s could not be read: %v)", ref.Name, err)
			continue
		}
		switch attachment.Kind(f) {
		case "image", "pdf":
			if why != "" && strings.HasPrefix(f.Type, "image/") {
				b.WriteString("\n\n" + skipped(f.Name, ref.ID, why))
				continue
			}
			fmt.Fprintf(&b, "\n\n(Attached %s follows.)", f.Name)
			msg.Files = append(msg.Files, llm.File{Name: f.Name, Type: f.Type, Data: f.Data})
		case "text":
			b.WriteString("\n\n" + inlineText(f))
		default:
			fmt.Fprintf(&b, "\n\n(Attached %s, %s, %d bytes: a binary file the model cannot read.)", f.Name, f.Type, f.Size)
		}
	}
	msg.Text = b.String()
	return msg
}

// attachmentChars estimates an attachment's size in characters (four per
// token): images and PDF pages cost about 1,600 tokens.
func attachmentChars(f attachment.Ref) int {
	switch {
	case strings.HasPrefix(f.Type, "image/"):
		return 1600 * 4
	case f.Type == "application/pdf":
		return int(f.Size/50_000+1) * 2400 * 4
	}
	if f.Size > maxInlineText {
		return previewText
	}
	return int(f.Size)
}

// withCommand is a bash call with its command replaced (its secrets and
// skills kept).
func withCommand(c llm.ToolCall, command string) llm.ToolCall {
	var in map[string]any
	if json.Unmarshal(c.Input, &in) != nil || in == nil {
		in = map[string]any{}
	}
	in["command"] = command
	raw, _ := json.Marshal(in)
	c.Input = raw
	return c
}
