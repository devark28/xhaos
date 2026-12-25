// Package backend assembles the feature services over one database. It is the
// single place that knows migration order and wiring; transports (Wails
// today) bind the client-facing services it returns.
package backend

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/devark28/xhaos/app/artifact"
	"github.com/devark28/xhaos/app/attachment"
	"github.com/devark28/xhaos/app/auth"
	"github.com/devark28/xhaos/app/board"
	"github.com/devark28/xhaos/app/btw"
	"github.com/devark28/xhaos/app/channel"
	"github.com/devark28/xhaos/app/classifier"
	"github.com/devark28/xhaos/app/cmdenv"
	"github.com/devark28/xhaos/app/dictation"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/llm/openai"
	"github.com/devark28/xhaos/app/llm/sim"
	"github.com/devark28/xhaos/app/mcp"
	"github.com/devark28/xhaos/app/mcpserver"
	"github.com/devark28/xhaos/app/memory"
	"github.com/devark28/xhaos/app/node"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/schedule"
	"github.com/devark28/xhaos/app/timer"
	"github.com/devark28/xhaos/app/tool"
	"github.com/devark28/xhaos/app/usage"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/danger"
	"github.com/devark28/xhaos/app/egress"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/idempotency"
	"github.com/devark28/xhaos/app/limit"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/anthropic"
	"github.com/devark28/xhaos/app/llm/claudecli"
	"github.com/devark28/xhaos/app/llm/codexcli"
	"github.com/devark28/xhaos/app/llm/retry"
	"github.com/devark28/xhaos/app/prefs"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/recall"
	"github.com/devark28/xhaos/app/run"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/secret"
	"github.com/devark28/xhaos/app/secretbox"
	"github.com/devark28/xhaos/app/skill"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/supervisor"
	"github.com/devark28/xhaos/app/web"
	"github.com/devark28/xhaos/app/workflow"
	"github.com/devark28/xhaos/app/workspace"
)

// Options configures Open. Zero values are fine for tests.
type Options struct {
	Publish   eventlog.Publisher // committed events
	Notify    run.Notifier       // live, unpersisted reply deltas
	BoardLive board.Notifier     // live, unpersisted board saves
	Adapters  []llm.Adapter      // nil: the real adapters (Anthropic)
	Root      string             // a folder to register as a project at startup (optional)
	// DisableRuns stops owner messages from starting model turns (storage tests).
	DisableRuns bool
	// Passphrase guards the server and its secrets with the owner's
	// passphrase (package auth): the key that encrypts API keys is unwrapped
	// at sign-in, and agents resume only then. Without it (tests) the key
	// sits in secret.key beside the database.
	Passphrase bool
	// Version names this server to MCP servers it connects to.
	Version string
	// Sandbox is how agents' shell commands are confined: sandbox.Auto,
	// On or Off ("" is Off, for tests).
	Sandbox string
	// Dictation is the speech-to-text sidecar (zero Program: dictation off).
	Dictation dictation.Config
	// NodeURL is the public HTTPS address nodes connect to ("" : nodes
	// cannot be added); NodeLive gets nodes' live changes (package node).
	NodeURL  string
	NodeLive node.Notifier
	// HookWebhook calls the webhooks of notify hooks (nil: web.Client, which
	// refuses local and private addresses). Tests give one that allows them.
	HookWebhook *http.Client
	// HookLive hears that a hook run was logged or an event stored (hook.Notice).
	HookLive hook.Notifier
	// Classifier is the local command classifier (zero URL: no model; the built-in list still applies).
	Classifier classifier.Config
	// Artifacts are the size caps of each agent's artifact tray (zero fields:
	// package artifact's defaults).
	Artifacts artifact.Limits
	// Limits reports each provider's quota state to agents asking to switch
	// models (provider.LimitSource); nil: unknown for every provider. This is
	// where provider usage and limit events plug in.
	Limits provider.LimitSource
	// Recall is history search's embedding model (zero URL: keyword search only).
	Recall RecallConfig
}

// RecallConfig is the embedding server history search uses.
type RecallConfig struct {
	URL      string // llama-server --embedding: unix:/path.sock or a base URL; "" for keyword search only
	Model    string // the model it runs (recall.Models), stored with each vector
	Backfill bool   // embed the history from before recall began too
}

// Services are the client-facing feature services plus server internals.
type Services struct {
	scheduleCancel context.CancelFunc
	scheduleWG     sync.WaitGroup
	Schedules      *schedule.Service
	db             *sql.DB
	runner         *run.Runner
	Workspaces     *workspace.Service
	Agents         *agent.Service
	Events         *eventlog.Service
	Providers      *provider.Service
	Btw            *btw.Service
	Tools          *tool.Service
	Projects       *project.Service
	MCP            *mcp.Service
	Channels       *channel.Service
	Files          *attachment.Service
	Memories       *memory.Service
	Boards         *board.Service
	Usage          *usage.Service
	Limits         *limit.Service
	Prefs          *prefs.Service
	Secrets        *secret.Service
	Danger         *danger.Service
	Skills         *skill.Service
	Web            *web.Service
	Dictation      *dictation.Service
	Nodes          *node.Service
	Hooks          *hook.Service
	// CommandEnv is Settings → Command environment: the variables every
	// agent command gets.
	CommandEnv *cmdenv.Service
	// Timers fire persistent timers (the hooks' "idle for" events; the cron
	// scheduler can move onto it).
	Timers *timer.Service
	// HookEngine turns events into hook runs; the workflows feature
	// subscribes to it (hook.Engine.Subscribe).
	HookEngine *hook.Engine
	// Workflows is the page's API for workflows and their runs; the engine
	// starts runs on the hook engine's events.
	Workflows      *workflow.Service
	WorkflowEngine *workflow.Engine
	// Artifacts is the page's view of the agents' trays; ArtifactFiles
	// streams downloads (artifact.Path, behind the session check).
	Artifacts     *artifact.Service
	ArtifactFiles *artifact.Store
	// NodeHub serves the nodes' connections (wire.Path, before sign-in).
	NodeHub *node.Hub
	// Classifier decides ordinary commands for the runner; the page binds
	// its Owner view.
	Classifier *classifier.Classifier
	// MCPTokens are the MCP access tokens (bound to the page); MCPEndpoint
	// serves MCP clients with them (auth.MCPPaths).
	MCPTokens   *mcpserver.Service
	MCPEndpoint *mcpserver.Server
	mcp         *mcp.Manager
	egress      *egress.Proxy
	// Vault is the passphrase guard (nil without Options.Passphrase).
	Vault *auth.Vault
	// Recall indexes agents' history for history_search (recall.db).
	Recall      *recall.Indexer
	recallStore *recall.Store
	recallStop  context.CancelFunc
	recallWG    sync.WaitGroup
}

// Open opens the database at path (the API key encryption key is kept beside
// it as secret.key), migrates every feature, and wires the runner.
func Open(path string, opts Options) (*Services, error) {
	db, err := sqlitedb.Open(path)
	if err != nil {
		return nil, err
	}
	s, err := assemble(db, filepath.Dir(path), opts)
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func assemble(db *sql.DB, dataDir string, opts Options) (*Services, error) {
	steps := []struct {
		name    string
		migrate func(*sql.DB) error
	}{
		{"workspace", workspace.Migrate},
		{"eventlog", eventlog.Migrate},
		{"idempotency", idempotency.Migrate},
		{"project", project.Migrate},
		{"mcp", mcp.Migrate},
		{"attachment", attachment.Migrate},
		{"artifact", artifact.Migrate},
		{"memory", memory.Migrate},
		{"board", board.Migrate},
		{"usage", usage.Migrate},
		{"prefs", prefs.Migrate},
		{"dictation", dictation.Migrate},
		{"classifier", classifier.Migrate},
		{"mcpserver", mcpserver.Migrate},
		{"timer", timer.Migrate},
		{"cmdenv", cmdenv.Migrate},
		{"hook", hook.Migrate},
		{"limit", limit.Migrate},
		{"workflow", workflow.Migrate},
	}
	for _, step := range steps {
		if err := step.migrate(db); err != nil {
			return nil, fmt.Errorf("migrate %s: %w", step.name, err)
		}
	}
	keyFile := filepath.Join(dataDir, "secret.key")
	var vault *auth.Vault
	var box *secretbox.Keyring // one key per workspace
	var err error
	if opts.Passphrase {
		vault, box, err = auth.Open(db, keyFile)
	} else {
		var shared *secretbox.Box
		if shared, err = secretbox.Open(keyFile); err == nil {
			box = secretbox.Shared(shared)
		}
	}
	if err != nil {
		return nil, err
	}
	adapters := opts.Adapters
	if adapters == nil {
		// Every kind is retried the same way (package retry): a connection
		// that resets, or a provider that is briefly busy, must not end an
		// agent's turn.
		// A Claude subscription provider with its own token keeps its Claude
		// Code login and files in its own folder under claude-cli/.
		claude := claudecli.Adapter{StateDir: filepath.Join(dataDir, "claude-cli")}
		adapters = []llm.Adapter{retry.New(anthropic.Adapter{}), retry.New(openai.Adapter{}), retry.New(claude), retry.New(codexcli.Adapter{}), sim.Adapter{}}
	}
	providers, err := provider.NewStore(db, box, adapters, map[string][]string{anthropic.Kind: anthropic.DefaultModels, claudecli.Kind: claudecli.DefaultModels, codexcli.Kind: codexcli.DefaultModels, sim.Kind: sim.Models})
	if err != nil {
		return nil, err
	}
	// Hooks see the event log through the publisher: every committed event
	// goes to the clients and to the hook engine (package hook).
	timers := timer.NewService(db)
	hooks := hook.NewEngine(db, nil, timers)
	if !opts.DisableRuns {
		next := opts.Publish
		opts.Publish = func(ev eventlog.Event) {
			if next != nil {
				next(ev)
			}
			hooks.Feed(ev)
		}
	}
	agents, err := agent.NewService(db, opts.Publish)
	if err != nil {
		return nil, err
	}
	if err := schedule.Migrate(db); err != nil {
		return nil, fmt.Errorf("migrate schedule: %w", err)
	}
	if err := channel.Migrate(db); err != nil { // its tables refer to agents
		return nil, fmt.Errorf("migrate channel: %w", err)
	}
	if err := secret.Migrate(db); err != nil { // its grants refer to agents
		return nil, fmt.Errorf("migrate secret: %w", err)
	}
	if err := skill.Migrate(db); err != nil {
		return nil, fmt.Errorf("migrate skill: %w", err)
	}
	if err := web.Migrate(db); err != nil {
		return nil, fmt.Errorf("migrate web: %w", err)
	}
	if err := node.Migrate(db); err != nil { // its grants refer to agents
		return nil, fmt.Errorf("migrate node: %w", err)
	}
	// Root, when given, is registered as a project. Nothing is registered
	// implicitly: a server started from a home folder or an empty VPS must
	// not turn that folder into a project.
	if opts.Root != "" {
		root, err := filepath.Abs(opts.Root)
		if err != nil {
			return nil, err
		}
		if err := project.Ensure(db, workspace.DefaultID, root); err != nil {
			return nil, fmt.Errorf("project %s: %w", root, err)
		}
	}
	files, err := attachment.NewStore(db, filepath.Join(dataDir, "attachments"))
	if err != nil {
		return nil, err
	}
	agents.Files = files
	agents.Brief = run.BriefFork
	store := agent.NewStore(db, opts.Publish)
	hooks.SetAgents(store)
	runner := run.New(store, providers, opts.Notify)
	runner.Files = files
	counter := usage.NewRecorder(db)
	runner.Usage = counter
	limits := limit.New(db, timers, hooks.Emit)
	limits.Name = func(ws, id string) string {
		list, err := providers.List(ws)
		if err != nil {
			return ""
		}
		for _, p := range list {
			if p.ID == id {
				return p.Name
			}
		}
		return ""
	}
	counter.Observer = limits
	runner.Limits = limits
	runner.Classifier = classifier.New(db, opts.Classifier)
	if opts.Classifier.URL != "" {
		go func() { // in the background: the model may take a while to load
			if err := runner.Classifier.Warm(context.Background()); err != nil {
				slog.Warn("classifier: warm-up failed", "err", err)
			}
		}()
	}
	tools := mcp.NewManager(db, box, opts.Version)
	channels := channel.NewService(db, agents, store, opts.Publish)
	memories := memory.NewService(db, opts.Publish)
	memories.Emit = hooks.Emit
	memoryTools := memory.NewTools(memories)
	runner.Memories = memoryTools.Index
	runner.Extras = []run.ExternalTools{tools, channels.Tools(), memoryTools}
	side := btw.NewService(agents, providers)
	side.Usage = counter
	side.Context = func(ws string) string {
		return strings.TrimSpace(channels.Digest(ws) + "\n\n## Memories\n" + memories.WorkspaceIndex(ws))
	}
	secrets := secret.NewService(db, box, opts.Publish)
	if vault != nil {
		secrets.Verify = vault.Verify
	}
	// Commands given secrets reach the network only through this proxy.
	out, err := egress.Start()
	if err != nil {
		return nil, fmt.Errorf("egress proxy: %w", err)
	}
	runner.Secrets, runner.Egress = secret.NewSealer(secrets), out
	runner.Extras = append(runner.Extras, secret.NewTools(secrets))
	skills, err := skill.NewService(db, filepath.Join(dataDir, "skills"), opts.Publish)
	if err != nil {
		return nil, err
	}
	runner.Skills = skills
	runner.Extras = append(runner.Extras, skill.NewTools(skills))
	webs := web.NewService(db, box)
	runner.Extras = append(runner.Extras, web.NewTools(webs))
	nodes, nodeHub := node.New(db, opts.Publish, opts.NodeLive, opts.NodeURL)
	nodes.Version = opts.Version
	nodeTools := node.NewTools(nodes, func(ws string, id int64) (string, error) { return runner.ProjectRoot(ws, id) })
	runner.Extras = append(runner.Extras, nodeTools)
	trays, err := artifact.NewStore(db, filepath.Join(dataDir, "artifacts"), opts.Artifacts, opts.Publish)
	if err != nil {
		return nil, err
	}
	// An agent saves a file by path from its project (or its $TMPDIR).
	trayTools := artifact.NewTools(trays, func(a agent.Agent) (string, error) {
		if a.ProjectID == 0 || runner.ProjectRoot == nil {
			return "", fmt.Errorf("agent #%d has no project to read files from", a.ID)
		}
		return runner.ProjectRoot(a.WorkspaceID, a.ProjectID)
	})
	runner.Extras = append(runner.Extras, trayTools)
	boards := board.NewService(db, opts.Publish, opts.BoardLive, filepath.Join(dataDir, "boards"))
	// Agents read images for boards from their project (or its $TMPDIR).
	boardTools := board.NewTools(boards, func(a agent.Agent) (string, error) {
		if a.ProjectID == 0 || runner.ProjectRoot == nil {
			return "", fmt.Errorf("agent #%d has no project to read images from", a.ID)
		}
		return runner.ProjectRoot(a.WorkspaceID, a.ProjectID)
	})
	runner.Extras = append(runner.Extras, boardTools)
	// History search keeps its index in recall.db, beside the database but
	// on a connection of its own (package recall says why).
	var emb recall.Embedder
	if opts.Recall.URL != "" {
		emb = recall.NewClient(opts.Recall.URL, opts.Recall.Model)
	}
	recallStore, err := recall.OpenStore(filepath.Join(dataDir, "recall.db"), opts.Recall.Model)
	if err != nil {
		return nil, fmt.Errorf("open recall.db: %w", err)
	}
	recaller := recall.NewIndexer(db, recallStore, emb, opts.Recall.Backfill)
	recallTools := recall.NewTools(db, store, recaller)
	runner.Extras = append(runner.Extras, recallTools)
	risky := danger.NewService(store, store.Get)
	runner.Guard = risky
	risky.Root = func(a agent.Agent) (string, error) {
		if a.ProjectID == 0 || runner.ProjectRoot == nil {
			return "", nil
		}
		return runner.ProjectRoot(a.WorkspaceID, a.ProjectID)
	}
	if vault != nil {
		risky.Verify = vault.Verify
	}
	catalog := tool.NewService()
	runner.Sandbox = sandbox.Config{Mode: opts.Sandbox, Cache: filepath.Join(dataDir, "sandbox")}
	// The server's own PATH must not reach into a folder commands can write
	// (an older installer put the cache's Flutter there); each command's
	// start checks again for its project.
	projects, err := project.AllPaths(db)
	if err != nil {
		return nil, err
	}
	sandbox.GuardPath(append([]string{dataDir, runner.Sandbox.Cache, sandbox.TempRoot(), sandbox.SealedRoot()}, projects...)...)
	risky.Sandbox = runner.Sandbox
	catalog.Sandbox = runner.Sandbox
	hooks.Sandbox = runner.Sandbox
	commandEnv := cmdenv.NewService(db)
	commandEnv.ProjectCache = runner.Sandbox.ProjectCache
	runner.CommandEnv = commandEnv.For
	hooks.Live = opts.HookLive
	hooks.Actions = agents
	hooks.Models = hookModels{providers: providers, limits: limits}
	flows := workflow.NewEngine(db, hooks, workflow.Lookup{
		Agent: store.Get,
		ProjectName: func(ws string, id int64) string {
			if p, err := project.Get(db, ws, id); err == nil {
				return p.Name
			}
			return ""
		},
	})
	flows.SetTimers(timers)
	flows.Roots = func(ws string) []string {
		list, _ := project.NewService(db).Projects(ws)
		out := make([]string, 0, len(list))
		for _, p := range list {
			out = append(out, p.Path)
		}
		return out
	}
	hooks.BaseURL = opts.NodeURL
	if hooks.Webhook = opts.HookWebhook; hooks.Webhook == nil {
		hooks.Webhook = web.Client(false)
	}
	runner.OnTool = hooks.OnTool
	runner.Worktrees = func(ws string, id int64) []string {
		wt, err := hook.Worktrees(db, ws, id)
		if err != nil {
			slog.Warn("fork: source worktrees", "agent", id, "err", err)
		}
		return wt
	}
	catalog.More = func() []tool.Info {
		all := append(append(append(append(runner.Catalog(), secret.NewTools(secrets).Catalog()...), skill.NewTools(skills).Catalog()...), append(web.NewTools(webs).Catalog(), channels.Tools().Catalog()...)...), append(append(memory.NewTools(memories).Catalog(), boardTools.Catalog()...), append(nodeTools.Catalog(), recallTools.Catalog()...)...)...)
		return append(all, trayTools.Catalog()...)
	}
	runner.OnFinal = channels.OnFinal
	spend := usage.NewService(db)
	channels.Models = func(ws, id string) ([]string, error) {
		list, err := providers.List(ws) // no secrets read
		if err != nil {
			return nil, err
		}
		for _, p := range list {
			if p.ID == id {
				return append([]string(nil), p.Models...), nil
			}
		}
		return nil, fmt.Errorf("provider %q not found", id)
	}
	// An agent switches its own model only with the owner's approval, among
	// the configured models. Limits is the hook for provider usage
	// and limit events (provider.LimitSource): nothing sets it yet, so every
	// provider's limit state reads as unknown.
	runner.ModelSwitch = &run.ModelSwitch{
		Apply: agents.SetModel,
		Price: func(model string) (float64, float64, bool) {
			if p := spend.PriceOf(model); p != nil {
				return p.Input, p.Output, true
			}
			return 0, 0, false
		},
		Limits: opts.Limits,
	}
	channels.Price = func(model string) (float64, float64, bool) {
		if p := spend.PriceOf(model); p != nil {
			return p.Input, p.Output, true
		}
		return 0, 0, false
	}
	runner.ProjectRoot = func(workspaceID string, projectID int64) (string, error) {
		p, err := project.Get(db, workspaceID, projectID)
		return p.Path, err
	}
	hooks.ProjectRoot = runner.ProjectRoot
	// The MCP endpoint's tools also run in-process for the supervisor chat
	// (package supervisor). Its profile is set before any agent resumes.
	schedules := schedule.NewService(db, opts.Publish)
	if vault != nil {
		schedules.Unlocked = func(ws string) bool { return !box.Box(ws).IsLocked() }
	}
	mcpTokens := mcpserver.NewService(db)
	flowService := workflow.NewService(db, flows)
	mcpDeps := mcpserver.Deps{
		Schedules: schedules, Agents: agents, Store: store, Channels: channels, Projects: project.NewService(db), Events: eventlog.NewService(db),
		Artifacts: trays, Providers: providers.List, ProjectRoot: runner.ProjectRoot, Version: opts.Version,
		Workflows: flowService, EmitEvent: flows.EmitCustom,
	}
	if vault != nil {
		mcpTokens.Verify = vault.Verify
		mcpDeps.State = vault.State
	}
	mcpEndpoint := mcpserver.NewServer(mcpTokens, mcpDeps)
	listed := catalog.More
	catalog.More = func() []tool.Info { return append(listed(), mcpEndpoint.Catalog()...) }
	runner.Profiles = map[string]run.Profile{agent.RoleSupervisor: supervisor.Profile(supervisor.NewTools(mcpEndpoint.Local()))}
	// Both need a workspace's secrets: with passphrases, each workspace
	// starts when someone first signs in to it.
	ready := func(ws string) {
		tools.Start(ws) // connect its enabled MCP servers in the background
		if !opts.DisableRuns {
			runner.Resume(ws)
		}
	}
	if !opts.DisableRuns {
		agents.Wake = runner.Kick
		agents.Halt = runner.Stop
		channels.Wake = runner.Kick
		schedules.Wake = runner.Kick
	}
	if vault != nil {
		vault.OnUnlock = ready
		vault.Ready() // the older key file: unlocked already
	} else if list, err := workspace.NewService(db).Workspaces(); err == nil {
		for _, w := range list {
			ready(w.ID)
		}
	}
	services := &Services{
		Schedules:      schedules,
		MCPTokens:      mcpTokens,
		MCPEndpoint:    mcpEndpoint,
		db:             db,
		runner:         runner,
		Workspaces:     workspace.NewService(db),
		Agents:         agents,
		Events:         eventlog.NewService(db),
		Providers:      provider.NewService(providers),
		Btw:            side,
		Tools:          catalog,
		Projects:       project.NewService(db),
		MCP:            mcp.NewService(tools),
		Channels:       channels,
		Files:          attachment.NewService(files),
		Memories:       memories,
		Boards:         boards,
		Usage:          spend,
		Limits:         limits,
		Prefs:          prefs.NewService(db),
		Secrets:        secrets,
		Danger:         risky,
		Skills:         skills,
		Web:            webs,
		Dictation:      dictation.NewService(db, opts.Dictation),
		Nodes:          nodes,
		Hooks:          hook.NewService(db, hooks),
		CommandEnv:     commandEnv,
		HookEngine:     hooks,
		Workflows:      flowService,
		WorkflowEngine: flows,
		Timers:         timers,
		NodeHub:        nodeHub,
		Classifier:     runner.Classifier,
		mcp:            tools,
		egress:         out,
		Vault:          vault,
		Artifacts:      artifact.NewService(trays),
		ArtifactFiles:  trays,
		Recall:         recaller,
		recallStore:    recallStore,
	}
	if !opts.DisableRuns {
		ctx, cancel := context.WithCancel(context.Background())
		services.recallStop = cancel
		services.recallWG.Add(1)
		go func() { defer services.recallWG.Done(); recaller.Run(ctx) }()
	}
	if !opts.DisableRuns {
		ctx, cancel := context.WithCancel(context.Background())
		services.scheduleCancel = cancel
		services.scheduleWG.Add(1)
		go func() { defer services.scheduleWG.Done(); schedules.Run(ctx) }()
		services.scheduleWG.Add(3)
		go func() { defer services.scheduleWG.Done(); hooks.Run(ctx) }()
		go func() { defer services.scheduleWG.Done(); flows.Run(ctx) }()
		go func() { defer services.scheduleWG.Done(); timers.Run(ctx) }()
	}
	return services, nil
}

// Close stops running turns, then closes the database.
func (s *Services) Close() error {
	if s.scheduleCancel != nil {
		s.scheduleCancel()
		s.scheduleWG.Wait()
	}
	s.runner.Close()
	s.NodeHub.Close()
	s.mcp.Close()
	s.egress.Close()
	if s.recallStop != nil {
		s.recallStop()
		s.recallWG.Wait()
	}
	s.recallStore.Close()
	eventlog.Close(s.db)
	return s.db.Close()
}

// MCPManager is the live MCP connections (for tests and the runner).
func (s *Services) MCPManager() *mcp.Manager { return s.mcp }

// Egress is the proxy for commands that hold secrets (tests point it at local servers).
func (s *Services) Egress() *egress.Proxy { return s.egress }

// DB is the shared database handle (for measurements and tests).
func (s *Services) DB() *sql.DB { return s.db }
