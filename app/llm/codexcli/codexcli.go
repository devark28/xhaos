// Package codexcli runs a model turn through the Codex CLI (`codex`), signed in
// with the owner's ChatGPT login, and adapts it to llm. It drives `codex
// app-server` over JSON-RPC on stdio: one process per model turn, in its own
// process group, with one ephemeral thread that carries the whole conversation
// (replayed with thread/inject_items). Codex's own tools are switched off and
// Xhaos' tools are offered to it as dynamic tools: Codex only decides what to
// answer or call. A tool call ends the turn; Xhaos runs the tool and asks again.
package codexcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/llm"
)

const Kind = "codex-cli"

// DefaultModels are offered when a provider config lists none. Codex's catalog
// also lists gpt-6.2-*, but a ChatGPT plan refuses them
// (model_not_in_accessible_catalog); these were checked to run.
var DefaultModels = []string{"gpt-6-astra", "gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-luna"}

// defaultIdle is how long Codex may say nothing before the turn is given up.
// Any notification, even a reasoning delta, restarts it.
const defaultIdle = 3 * time.Minute

// interruptGrace is how long Codex has to end a turn after it was interrupted
// for a tool call; the turn's calls are returned either way.
var interruptGrace = 5 * time.Second

type Adapter struct {
	// Command is the Codex program; empty: $XHAOS_CODEX_COMMAND, then `codex`.
	Command string
	// Env is the environment Codex starts from; nil: this process's.
	Env []string
	// Idle overrides how long a silent Codex is waited for.
	Idle time.Duration
}

func (Adapter) Kind() string { return Kind }

// KeyOptional reports that this kind has no API key: Codex holds the login.
func (Adapter) KeyOptional() bool { return true }

// Verified is what a passing Test says: it checked the login, not a key.
func (Adapter) Verified(llm.Credentials) string { return "Codex CLI is signed in" }

func (a Adapter) command() string {
	if a.Command != "" {
		return a.Command
	}
	return os.Getenv(CommandEnv)
}

func (a Adapter) baseEnv() []string {
	if a.Env != nil {
		return a.Env
	}
	return os.Environ()
}

// Models checks that Codex is installed and logged in (`codex login status`
// reads the local login and sends nothing), then lists the pinned models.
func (a Adapter) Models(ctx context.Context, _ llm.Credentials) ([]string, error) {
	env, err := childEnv(a.baseEnv())
	if err != nil {
		return nil, err
	}
	program, err := resolve(a.command(), env)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "login", "status")
	cmd.Env = env
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	text := strings.ToLower(strings.TrimSpace(string(out)))
	if ctx.Err() != nil {
		return nil, errors.New("`codex login status` did not answer in time")
	}
	if err != nil || !strings.HasPrefix(text, "logged in") {
		return nil, ErrLoggedOut
	}
	return append([]string(nil), DefaultModels...), nil
}

// Stream runs one model turn. The turn's conversation is replayed into a fresh
// thread; Xhaos' tool calls come back as turn.Calls and end the turn.
func (a Adapter) Stream(ctx context.Context, _ llm.Credentials, turn llm.Turn, onDelta func(string)) (llm.Result, error) {
	if turn.Model == "" {
		return llm.Result{}, errors.New("a model is required")
	}
	if err := checkTools(turn.Tools); err != nil {
		return llm.Result{}, err
	}
	items, input, err := history(turn.Messages)
	if err != nil {
		return llm.Result{}, err
	}
	env, err := childEnv(a.baseEnv())
	if err != nil {
		return llm.Result{}, err
	}
	program, err := resolve(a.command(), env)
	if err != nil {
		return llm.Result{}, err
	}
	cwd, err := workDir()
	if err != nil {
		return llm.Result{}, err
	}
	return a.run(ctx, program, env, cwd, turn, items, input, onDelta)
}

// ErrNotInstalled and ErrLoggedOut say what to do; the run loop shows them to the owner.
var (
	ErrNotInstalled = errors.New(installHint)
	ErrLoggedOut    = errors.New(loggedOutHint)
)

// codexErrorText turns a Codex error code into the owner's words. The limit
// wording deliberately avoids the phrase the retry policy treats as transient.
func codexErrorText(code, message string) error {
	switch {
	case code == "unauthorized":
		return fmt.Errorf("%w (Codex said: %s)", ErrLoggedOut, message)
	case code == "usageLimitExceeded" || code == "rateLimitExceeded":
		return errors.New("Codex: the ChatGPT plan's usage is used up for now; wait for it to reset, or choose another model")
	}
	if code != "" && code != "other" {
		return fmt.Errorf("Codex: %s (%s)", message, code)
	}
	return fmt.Errorf("Codex: %s", message)
}

// Overrides that switch off Codex's own tools and the features that run
// programs or reach outside the turn. Xhaos' tools are the only ones offered.
var offTools = []string{
	"features.shell_tool=false",
	"features.unified_exec=false",
	"features.view_image=false",
	"features.image_generation=false",
	"features.tool_suggest=false",
	"features.apps=false",
	"features.browser_use=false",
	"features.computer_use=false",
	"features.multi_agent=false",
	"features.code_mode=false",
	"features.hooks=false",
	"features.skill_search=false",
	`web_search="disabled"`,
}

// Environment names that would make Codex bill an API key or send requests
// elsewhere instead of using the owner's login.
var (
	apiCredentials = []string{"OPENAI_API_KEY", "CODEX_API_KEY"}
	endpointEnv    = "OPENAI_BASE_URL"
)

// childEnv is the environment of a Codex child: the server's, without API
// credentials, refused when it points Codex at another endpoint.
func childEnv(base []string) ([]string, error) {
	if v := envValue(base, endpointEnv); v != "" {
		return nil, fmt.Errorf("%s is set in the server's environment, so Codex would not use the ChatGPT login; unset it", endpointEnv)
	}
	drop := map[string]bool{}
	for _, k := range apiCredentials {
		drop[k] = true
	}
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if drop[k] {
			continue
		}
		env = append(env, kv)
	}
	return env, nil
}

func envValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], key+"="); ok {
			return v
		}
	}
	return ""
}
