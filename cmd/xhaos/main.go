//go:build server

// Command xhaos runs the headless Xhaos backend as a Wails v3 server:
// it serves the frontend over HTTP, exposes Go services through the Wails
// runtime, and pushes live events over WebSocket. Browser tabs are clients;
// closing them does not stop this process.
//
// Run with scripts/server.sh (tag: server; pure Go, cgo off). Release builds
// add the embed tag to build the page in (scripts/release.sh).
package main

import (
	"flag"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/devark28/xhaos/app/artifact"
	"github.com/devark28/xhaos/app/auth"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/board"
	"github.com/devark28/xhaos/app/classifier"
	"github.com/devark28/xhaos/app/dictation"
	"github.com/devark28/xhaos/app/egress"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/health"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/live"
	"github.com/devark28/xhaos/app/llm/claudecli"
	"github.com/devark28/xhaos/app/localhttp"
	"github.com/devark28/xhaos/app/node"
	"github.com/devark28/xhaos/app/recall"
	"github.com/devark28/xhaos/app/run"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/serve"
	"github.com/devark28/xhaos/app/workflow"
	"github.com/devark28/xhaos/frontend"
)

// version is set by release builds (-ldflags -X main.version=…).
var version = "0.1.0-dev"

// EventName is the Wails event carrying every committed eventlog.Event.
const EventName = "xhaos:event"

// DeltaEventName carries live, unpersisted reply text (run.Delta).
const DeltaEventName = "xhaos:delta"

// BoardEventName carries live board saves (board.Notice), not stored.
const BoardEventName = "xhaos:board"

// NodeEventName carries nodes going online and offline and their jobs
// (node.Notice), not stored.
const NodeEventName = "xhaos:node"

// HookEventName carries hook.Notice: a hook run was logged or an event
// stored in a workspace (a few bytes; the page reloads what it shows), not stored and lossy: a missed note leaves a log stale until it is next opened.
const HookEventName = "xhaos:hook"

func defaultDBPath() string {
	dir := os.Getenv("XDG_DATA_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dir, "xhaos", "xhaos.db")
}

func main() {
	sandbox.MaybeRun()        // started as the command sandbox helper: never returns
	egress.MaybeConnect()     // started as ssh's ProxyCommand in a sealed command: never returns
	claudecli.MaybeServeMCP() // started as Claude Code's tool-list server: never returns
	if len(os.Args) > 1 && os.Args[1] == "node" {
		runNode(os.Args[2:]) // xhaos node …: like git, runs xhaos-node …
	}
	pageDir := flag.String("frontend", "", "serve the page from this directory (default: the page built into release binaries, else ./frontend)")
	dbPath := flag.String("db", defaultDBPath(), "SQLite database path")
	verbose := flag.Bool("verbose", false, "log every request and connection")
	root := flag.String("root", "", "register this folder as a project at startup (optional; add projects in the Files tab)")
	sandboxMode := flag.String("sandbox", sandbox.Auto, "confine agents' commands with Landlock: auto (when the kernel supports it), on (refuse commands without it), off")
	publicHosts := flag.String("public-host", "", "domain names a reverse proxy serves this server under (comma-separated, e.g. xhaos.example.com); needed when it listens on localhost behind the proxy")
	trustedProxies := flag.String("trusted-proxy", "", "reverse proxies whose X-Forwarded-For and X-Forwarded-Proto headers are trusted (comma-separated addresses or CIDRs, e.g. 127.0.0.1,::1)")
	dictationURL := flag.String("dictation-url", "", "warm dictation service: a Unix socket, unix:/run/xhaos-dictation/dictation.sock, or a base URL (optional; takes go there, and to -dictation-cmd when it fails)")
	dictationCmd := flag.String("dictation-cmd", "", "speech-to-text sidecar program for voice dictation (optional; dictation is off when empty and no -dictation-url)")
	dictationArgs := flag.String("dictation-args", "", "sidecar argument template, split on spaces: {wav} is the WAV path, {model} is -dictation-model (empty: the WAV path alone)")
	dictationModel := flag.String("dictation-model", "", "sidecar model directory, passed as {model}")
	dictationTimeout := flag.Duration("dictation-timeout", 0, "fixed sidecar time limit per utterance (default: 60 s plus 1.5 times the utterance's length)")
	nodeURL := flag.String("node-url", "", "public HTTPS address nodes connect to, where a reverse proxy passes /xhaos/node to this server (default: https:// and the first -public-host; see docs/nodes.md)")
	classifierURL := flag.String("classifier-url", "", "the local command classifier's llama-server: a Unix socket, unix:/run/xhaos-classifier/classifier.sock, or a base URL (optional; without it only the built-in list of build, test and lint commands is used)")
	classifierTimeout := flag.Duration("classifier-timeout", 15*time.Second, "time limit for one classifier answer; past it the command asks")
	maxArtifact := flag.Int64("artifact-max-file", 0, "largest file one agent can save in its artifact tray, in bytes (default 25 MiB)")
	maxPreview := flag.Int64("artifact-max-preview", 0, "largest picture the artifact tray shows inline, in bytes (default 20 MiB); a bigger one is downloaded")
	maxArtifacts := flag.Int64("artifact-max-agent", 0, "most bytes one agent's artifact tray can hold in all (default 250 MiB); the owner frees space by deleting entries")
	recallURL := flag.String("recall-url", "", "history search's embedding model, a llama-server started with --embedding: a Unix socket, unix:/run/xhaos-recall/recall.sock, or a base URL (optional; without it history_search matches by keyword only)")
	recallModel := flag.String("recall-model", recall.DefaultModel, "the embedding model -recall-url runs; vectors of another model are dropped and made again")
	recallBackfill := flag.Bool("recall-backfill", false, "also embed the history from before history search was first enabled (keyword search covers it anyway; embedding it takes CPU for hours)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	var proxies []netip.Prefix
	for _, p := range strings.Split(*trustedProxies, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if !strings.Contains(p, "/") {
			if a, err := netip.ParseAddr(p); err == nil {
				p = netip.PrefixFrom(a, a.BitLen()).String()
			}
		}
		prefix, err := netip.ParsePrefix(p)
		if err != nil {
			log.Fatalf("-trusted-proxy: %v", err)
		}
		proxies = append(proxies, prefix.Masked())
	}
	auth.TrustProxies(proxies)
	var hosts []string
	for _, h := range strings.Split(*publicHosts, ",") {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	if *nodeURL == "" && len(hosts) > 0 {
		*nodeURL = "https://" + hosts[0]
	}
	if m := *sandboxMode; m != sandbox.Auto && m != sandbox.On && m != sandbox.Off {
		log.Fatalf("-sandbox must be auto, on or off")
	}
	for flagName, u := range map[string]string{"-classifier-url": *classifierURL, "-dictation-url": *dictationURL, "-recall-url": *recallURL} {
		if u != "" && !localhttp.IsUnix(u) {
			log.Printf("%s is a TCP address: while that service is down, a sandboxed command can listen on its port and answer in its place; give it a Unix socket (unix:/path/to.sock, as install.sh sets up)", flagName)
		}
	}

	page, from, err := pageFiles(*pageDir)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o700); err != nil {
		log.Fatal(err)
	}
	// Live events go out on /xhaos/events (behind the session check), not on
	// the Wails event socket, which any local client could open.
	hub := live.NewHub()
	services, err := backend.Open(*dbPath, backend.Options{
		Root:       *root,
		Version:    version,
		Passphrase: true,
		Sandbox:    *sandboxMode,
		Dictation: dictation.Config{
			URL:        *dictationURL,
			Program:    *dictationCmd,
			Args:       *dictationArgs,
			Model:      *dictationModel,
			Timeout:    *dictationTimeout,
			Recordings: filepath.Join(filepath.Dir(*dbPath), "dictation-debug"),
		},
		Classifier: classifier.Config{
			URL:     *classifierURL,
			Timeout: *classifierTimeout,
			Debug:   filepath.Join(filepath.Dir(*dbPath), "classifier-debug"),
		},
		Recall:    backend.RecallConfig{URL: *recallURL, Model: *recallModel, Backfill: *recallBackfill},
		Artifacts: artifact.Limits{MaxFile: *maxArtifact, MaxAgent: *maxArtifacts, MaxPreview: *maxPreview},
		Publish:   func(e eventlog.Event) { hub.Publish(e.WorkspaceID, EventName, e) },
		Notify:    func(d run.Delta) { hub.PublishLossy(d.WorkspaceID, DeltaEventName, d) },
		BoardLive: func(ws string, n board.Notice) { hub.Publish(ws, BoardEventName, n) },
		NodeURL:   *nodeURL,
		NodeLive:  func(ws string, n node.Notice) { hub.Publish(ws, NodeEventName, n) },
		HookLive:  func(n hook.Notice) { hub.PublishLossy(n.WorkspaceID, HookEventName, n) },
	})
	if err != nil {
		log.Fatal(err)
	}
	// A stream carries only its session's workspace.
	hub.Workspace = func(r *http.Request) string { return auth.WorkspaceOf(r.Context()) }
	guarded := http.NewServeMux()
	guarded.Handle("/xhaos/events", hub)
	guarded.Handle(artifact.Path, services.ArtifactFiles.Handler(func(r *http.Request) string { return auth.WorkspaceOf(r.Context()) }))
	// Custom events from scripts: behind the session like the rest of /xhaos/.
	guarded.Handle(workflow.CustomPath, services.WorkflowEngine.CustomHandler(func(r *http.Request) string { return auth.WorkspaceOf(r.Context()) }))
	// Links that carry their own secret instead of a session: published
	// channels, and the inbox links of workflows.
	links := http.NewServeMux()
	links.Handle(auth.LinkPrefix, services.Channels.Links())
	links.Handle(auth.WebhookPrefix, services.WorkflowEngine.Webhooks())

	level := slog.LevelWarn
	if *verbose {
		level = slog.LevelInfo
	}
	wailsApp := application.New(application.Options{
		Name:        "Xhaos",
		Description: "Headless agent orchestration backend",
		LogLevel:    level,
		Logger:      slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})),
		// WAILS_SERVER_HOST / WAILS_SERVER_PORT override these.
		// The Host check on a localhost bind accepts the public names too.
		Server:     application.ServerOptions{Host: "localhost", Port: 5180, WebSocketOriginPatterns: hosts},
		Services:   bindings(services),
		OnShutdown: func() { services.Close() },
		Assets: application.AssetOptions{
			Handler: noCache(application.AssetFileServerFS(page)),
			// Sign-in, and a session for every runtime call and the event
			// stream; responses compressed, static files revalidated by ETag.
			Middleware: middleware(services.Vault.Middleware(guarded, links, services.NodeHub, services.MCPEndpoint)),
		},
	})

	host, port := os.Getenv("WAILS_SERVER_HOST"), os.Getenv("WAILS_SERVER_PORT")
	if host == "" {
		host = "localhost"
	}
	if port == "" {
		port = "5180"
	}
	log.Printf("xhaos %s: http://%s:%s (db %s, page %s)", version, host, port, *dbPath, from)
	if cards := services.Vault.Cards(); len(cards) == 1 && cards[0].State == auth.StateSetup {
		log.Printf("no passphrase yet: open the page to set one (it encrypts API keys and signs browsers in)")
	} else {
		log.Printf("%d workspace(s), locked: each one's agents resume once someone signs in to it", len(cards))
	}
	if err := wailsApp.Run(); err != nil {
		log.Fatal(err)
	}
}

// runNode runs xhaos-node (beside this binary, else on PATH) with args, in
// this process's place. The node program is installed on its own: a Pi
// needs only it.
func runNode(args []string) {
	path := ""
	if self, err := os.Executable(); err == nil {
		if p := filepath.Join(filepath.Dir(self), "xhaos-node"); fileExists(p) {
			path = p
		}
	}
	if path == "" {
		p, err := exec.LookPath("xhaos-node")
		if err != nil {
			fmt.Fprintln(os.Stderr, "xhaos node: xhaos-node is not installed (beside xhaos or on PATH); see docs/nodes.md")
			os.Exit(1)
		}
		path = p
	}
	err := syscall.Exec(path, append([]string{path}, args...), os.Environ())
	fmt.Fprintf(os.Stderr, "xhaos node: %v\n", err)
	os.Exit(1)
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// pageFiles picks where the page comes from: a directory given with
// -frontend, the page built into a release binary, or ./frontend.
func pageFiles(dir string) (fs.FS, string, error) {
	if dir == "" && frontend.Files != nil {
		return frontend.Files, "built in", nil
	}
	if dir == "" {
		dir = "frontend"
	}
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		return nil, "", fmt.Errorf("frontend not found (run from the repo root, pass -frontend, or use a release binary): %v", err)
	}
	return os.DirFS(dir), dir, nil
}

// middleware puts compression around everything (event streams and the
// WebSocket pass through untouched) and ETags on the static files: the page,
// its bundle, fonts, and Wails's runtime script. Calls, live streams and
// per-user data are never tagged.
func middleware(authed func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	dynamic := func(p string) bool {
		return strings.HasPrefix(p, "/xhaos/") || p == "/wails/runtime" || p == "/wails/events" || p == "/health" || p == "/mcp" || p == "/mcp/"
	}
	return func(next http.Handler) http.Handler {
		h := serve.Compress(authed(serve.ETag(dynamic, next)))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Runtime calls may run long (transcribing minutes of speech, a
			// slow model answer): the server's 30-second write timeout would
			// cut their answer off, which the page reads as an empty result.
			if r.URL.Path == "/wails/runtime" {
				_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(callTimeout))
			}
			h.ServeHTTP(w, r)
		})
	}
}

// callTimeout is how long a runtime call may take to answer.
const callTimeout = 10 * time.Minute

// noCache makes browsers revalidate frontend files on every load. They are
// served straight from disk during development, so a heuristically cached
// stylesheet or script would otherwise mix old and new code. With the ETags
// (middleware), revalidating an unchanged file is one 304 with no body.
func noCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

// bindings is every service the page can call: each exported method of these
// is reachable from the browser. Agent-side operations (posting to channels,
// spawning, saving memories as an agent) take the acting agent, so they stay
// off this list; channels are bound through their read-only Owner view.
func bindings(s *backend.Services) []application.Service {
	return []application.Service{
		application.NewService(health.New(version)),
		application.NewService(s.Workspaces),
		application.NewService(s.Agents),
		application.NewService(s.Events),
		application.NewService(s.Providers),
		application.NewService(s.Btw),
		application.NewService(s.Tools),
		application.NewService(s.Projects),
		application.NewService(s.MCP),
		application.NewService(s.Channels.Owner()),
		application.NewService(s.Files),
		application.NewService(s.Memories),
		application.NewService(s.Boards),
		application.NewService(s.Usage),
		application.NewService(s.Limits.Owner()),
		application.NewService(s.Prefs),
		application.NewService(s.Secrets),
		application.NewService(s.Danger),
		application.NewService(s.Skills),
		application.NewService(s.Artifacts),
		application.NewService(s.Web),
		application.NewService(s.Dictation),
		application.NewService(s.Nodes),
		application.NewService(s.Hooks),
		application.NewService(s.Workflows),
		application.NewService(s.CommandEnv),
		application.NewService(s.Classifier.Owner()),
		application.NewService(s.MCPTokens),
		application.NewService(s.Schedules.Owner()),
	}
}
