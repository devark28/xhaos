// Package sandbox runs agents' shell commands under Landlock, the Linux
// kernel's unprivileged access control: no root, no user namespaces (which
// Ubuntu restricts), and it works inside containers.
//
// The server starts itself again as a small helper (Command); the helper
// (MaybeRun, first thing in main) restricts itself and then execs bash. A
// Landlock restriction cannot be lifted and is inherited by every process
// the command starts.
//
// Inside, a command can:
//   - read and write its project folder, a temp folder of its own under
//     /tmp/xhaos-<uid>/sandboxes/ (TMPDIR), and a cache folder of its own
//     beside the database (HOME, Go, npm and other tool caches; never the
//     real home), Cache/projects/<project>-<hash>;
//   - read and run system files (/usr, /etc, …) and the toolchains on PATH;
//   - read the git identity (~/.gitconfig), but not ~/.ssh or credentials.
//
// It cannot read the rest of the home folder (other projects, Xhaos's
// database, transcripts, attachments, the key file), and cannot signal or
// connect to processes outside the sandbox through abstract sockets, nor
// open any Unix socket (the SSH agent, keyring, D-Bus, Docker; seccomp).
// Network access is unchanged for now.
//
// On kernels without Landlock, xhaos-node can enforce the same policy with
// bubblewrap instead (bwrap.go, Config.Enforcer); the server never does.
package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

const helperArg = "__xhaos_sandbox"

// Mode: "auto" sandboxes when the kernel supports Landlock and runs
// commands unsandboxed otherwise (with a note); "on" refuses to run
// commands without it; "off" never sandboxes.
const (
	Auto = "auto"
	On   = "on"
	Off  = "off"
)

// Config is set once at startup.
type Config struct {
	Mode string
	// Cache holds each project's HOME and tool caches (ProjectCache), and
	// the tools commands share (toolFolders).
	Cache string
	// LimitDevices closes /dev except the harmless devices (null, zero,
	// random, tty, shm) and Devices (xhaos-node: hardware is opt-in). Off,
	// commands may use every device the user may (the server's commands).
	LimitDevices bool
	Devices      []string // device files or folders of them, e.g. /dev/video0, /dev/dri
	// Enforcer is what confines commands: Landlock (or "") or Bwrap
	// (bubblewrap; xhaos-node on kernels without Landlock, see Pick).
	Enforcer string
	// ProjectEnv, when set, gives environment variables a project's commands
	// get (the project at root), read when each command starts. Xhaos sets
	// CARGO_TARGET_DIR through it for projects that share a Cargo target.
	ProjectEnv func(root string) []string
}

// commonDevices are open to every command, even with LimitDevices.
var commonDevices = []string{"/dev/null", "/dev/zero", "/dev/random", "/dev/urandom", "/dev/tty", "/dev/ptmx", "/dev/pts"}

// sealedDevices are the only devices a sealed command may open: none that
// another process could read back (no /dev/shm, no other terminals).
var sealedDevices = []string{"/dev/null", "/dev/zero", "/dev/random", "/dev/urandom", "/dev/tty"}

// Status describes the sandbox for the Tools panel.
type Status struct {
	Mode   string `json:"mode"`
	Active bool   `json:"active"` // commands actually run sandboxed
	ABI    int    `json:"abi"`    // Landlock ABI version; 0 when unavailable
	NoNet  bool   `json:"noNet"`  // commands the classifier allows cannot connect over TCP
	Note   string `json:"note"`
}

// NoNetPossible reports whether commands the classifier allows can be given
// no network connections: the sandbox is on, and the kernel's Landlock can
// restrict TCP. Where it cannot, such commands must not run on the model's
// say-so alone. Under bubblewrap it cannot: the helper applies only the
// seccomp filter, and bubblewrap shares the network.
func (c Config) NoNetPossible() bool {
	return c.Mode != Off && c.Mode != "" && c.Enforcer != Bwrap && ABI() >= NetABI
}

// ABI is the kernel's Landlock ABI version, 0 when Landlock is unavailable.
func ABI() int {
	v, err := llsys.LandlockGetABIVersion()
	if err != nil {
		return 0
	}
	return v
}

func (c Config) Status() Status {
	abi := ABI()
	s := Status{Mode: c.Mode, ABI: abi, Active: c.Mode != Off && (abi > 0 || c.Enforcer == Bwrap)}
	s.NoNet = c.NoNetPossible()
	switch {
	case c.Mode == Off:
		s.Note = "Off: agents' commands run with the server user's full access."
	case c.Enforcer == Bwrap:
		s.Note = "Commands run under bubblewrap: they see only their project folder (plus a cache of its own), system files and toolchains, and their own processes."
	case abi == 0 && c.Mode == On:
		s.Note = "Required, but this kernel has no Landlock: commands are refused."
	case abi == 0:
		s.Note = "This kernel has no Landlock: commands run with the server user's full access."
	default:
		s.Note = "Commands can read and write only their project folder (plus a cache of its own), read system files and toolchains, and cannot see the rest of the home folder or Xhaos's data."
		if s.NoNet {
			s.Note += " Commands the classifier allows cannot open network connections."
		} else {
			s.Note += " This kernel's Landlock cannot block network connections (ABI 4 or newer is needed), so commands the classifier allows keep network access."
		}
	}
	return s
}

// policy is what the helper restricts itself to.
type policy struct {
	Read  []string `json:"read"`  // directories: read and execute
	Files []string `json:"files"` // single files: read
	Write []string `json:"write"` // directories: read, write, execute
	// Devices: device files (or folders of them) to read, write and ioctl,
	// when /dev itself is not in Write; /dev can then only be listed.
	Devices []string `json:"devices,omitempty"`
	// Sealed commands: the only TCP port they may connect to (the egress
	// proxy), and no UDP (DNS lookups could carry a secret out).
	Port    int  `json:"port,omitempty"`
	DenyUDP bool `json:"denyUdp,omitempty"`
	// NoNet: no TCP connections and no UDP (commands the classifier allows).
	NoNet bool `json:"noNet,omitempty"`
	// Bwrap: bubblewrap confines the helper already (its mounts are this
	// policy); the helper only adds the seccomp filter.
	Bwrap bool `json:"bwrap,omitempty"`
}

// Command builds the command that runs `bash -c command` in root, inside
// the sandbox when it is active. The error says why a command cannot run.
// Extra is more for one command: folders it may read (skills' files),
// environment variables, and the folder it starts in when not root.
type Extra struct {
	Read []string
	Env  []string
	// NoNet: the command may not connect over TCP. Ignored where Landlock
	// cannot restrict the network (ABI below NetABI): it runs as before.
	NoNet bool
	Dir   string
}

func (x Extra) apply(env []string, p *policy) []string {
	p.Read = append(p.Read, x.Read...)
	if x.NoNet && ABI() >= NetABI {
		// No TCP, and no UDP either: a datagram (a DNS lookup) could carry data out.
		p.NoNet, p.DenyUDP = true, true
	}
	return append(env, x.Env...)
}

func (c Config) Command(ctx context.Context, root, command string, extra ...Extra) (*exec.Cmd, error) {
	dir := root
	for _, x := range extra {
		if x.Dir != "" {
			dir = x.Dir
		}
	}
	plain := func() (*exec.Cmd, error) {
		cmd := exec.CommandContext(ctx, "bash", "-c", command)
		cmd.Dir = dir
		var more []string
		if c.ProjectEnv != nil {
			more = append(more, c.ProjectEnv(root)...)
		}
		for _, x := range extra {
			more = append(more, x.Env...)
		}
		if len(more) > 0 {
			cmd.Env = append(os.Environ(), more...)
		}
		return cmd, nil
	}
	if c.Mode == Off || c.Mode == "" {
		return plain()
	}
	bwrap := c.Enforcer == Bwrap
	if !bwrap && ABI() == 0 {
		if c.Mode == On {
			return nil, errors.New("commands must run sandboxed, and this kernel has no Landlock")
		}
		return plain()
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	env, p, err := c.prepare(root)
	if err != nil {
		return nil, err
	}
	for _, x := range extra {
		env = x.apply(env, &p)
	}
	p.Bwrap = bwrap
	raw, _ := json.Marshal(p)
	var cmd *exec.Cmd
	if bwrap {
		if cmd, err = bwrapCommand(ctx, self, p, raw, dir, command); err != nil {
			return nil, err
		}
	} else {
		cmd = exec.CommandContext(ctx, self, helperArg, string(raw), command)
	}
	cmd.Dir = dir
	cmd.Env = env
	return cmd, nil
}

// Sealed describes a command that holds secrets (a "sealed environment").
type Sealed struct {
	Env       []string // NAME=value: the secrets and the proxy settings
	ProxyPort int      // the one TCP port it may connect to (127.0.0.1)
	// Setup, when set, prepares the scratch folder before the command runs
	// (SSH keys and config) and returns more environment; its values win.
	Setup func(scratch string) ([]string, error)
	// Done, when set, runs after the command, before the scratch folder is
	// deleted (to keep SSH host keys it accepted).
	Done func(scratch string)
	// Extra adds read-only folders and variables (skills).
	Extra Extra
}

// NetABI is the first Landlock ABI that restricts TCP connections.
const NetABI = 4

// CommandSealed is Command for a command that holds secrets. On top of the
// usual sandbox: the project is read-only (except .git, so git can push and
// update its refs); HOME, TMPDIR and the tool caches are a throwaway folder,
// deleted by the returned cleanup, so nothing it writes outlives it; it may
// connect only to the proxy's port, and cannot open UDP sockets. Secrets
// need the sandbox: without it, or on a kernel whose Landlock cannot
// restrict the network, this refuses.
func (c Config) CommandSealed(ctx context.Context, root, command string, s Sealed) (*exec.Cmd, func(), error) {
	if c.Mode == Off || c.Mode == "" {
		return nil, nil, errors.New("secrets are only given to sandboxed commands, and the sandbox is off (start the server with -sandbox auto)")
	}
	if c.Enforcer == Bwrap {
		return nil, nil, errors.New("secrets need Landlock, and commands here run under bubblewrap")
	}
	if abi := ABI(); abi < NetABI {
		return nil, nil, fmt.Errorf("secrets need a kernel whose Landlock can restrict the network (ABI %d+, Linux 6.7+); this one has ABI %d", NetABI, abi)
	}
	if s.ProxyPort <= 0 {
		return nil, nil, errors.New("sandbox: sealed command without a proxy")
	}
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	env, p, err := c.prepare(root)
	if err != nil {
		return nil, nil, err
	}
	// The scratch folder (HOME, TMPDIR: the SSH key goes there) is outside
	// every other command's reach, the project's own TMPDIR included.
	sealedRoot, err := privateDir(SealedRoot())
	if err != nil {
		return nil, nil, err
	}
	scratch, err := os.MkdirTemp(sealedRoot, "sealed-")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		if s.Done != nil {
			s.Done(scratch)
		}
		os.RemoveAll(scratch)
	}
	for _, d := range []string{"home", "tmp", "cache", "go-build"} {
		os.MkdirAll(filepath.Join(scratch, d), 0o700)
	}
	// The project and its cache become read-only; only the scratch
	// folder, a few devices and the project's .git stay writable. Not all of
	// /dev: /dev/shm and terminals are places other commands read.
	p.Read = append(p.Read, root, c.ProjectCache(root))
	p.Read = append(p.Read, c.toolDirs()...)
	p.Write = append([]string{scratch}, GitDirs(root)...)
	p.Devices = slices.Clone(sealedDevices)
	p.Port, p.DenyUDP = s.ProxyPort, true
	over := map[string]string{
		"HOME": filepath.Join(scratch, "home"), "TMPDIR": filepath.Join(scratch, "tmp"),
		"XDG_CACHE_HOME": filepath.Join(scratch, "cache"), "GOCACHE": filepath.Join(scratch, "go-build"),
		"npm_config_cache": filepath.Join(scratch, "cache", "npm"),
	}
	out := env[:0:0]
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if _, replaced := over[k]; !replaced {
			out = append(out, kv)
		}
	}
	for k, v := range over {
		out = append(out, k+"="+v)
	}
	out = append(out, s.Env...)
	if s.Setup != nil {
		more, err := s.Setup(scratch)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		for _, kv := range more {
			k, _, _ := strings.Cut(kv, "=")
			out = slices.DeleteFunc(out, func(e string) bool { return strings.HasPrefix(e, k+"=") })
			out = append(out, kv)
		}
	}
	// The command may start the server's binary as ssh's ProxyCommand.
	p.Files = append(p.Files, self)
	out = s.Extra.apply(out, &p)
	raw, _ := json.Marshal(p)
	cmd := exec.CommandContext(ctx, self, helperArg, string(raw), command)
	cmd.Dir = root
	cmd.Env = out
	return cmd, cleanup, nil
}

// prepare makes the cache folders and works out the environment and the
// policy for a command in root.
func (c Config) prepare(root string) ([]string, policy, error) {
	if c.Cache == "" {
		return nil, policy{}, errors.New("sandbox: no cache folder configured")
	}
	// HOME and every tool cache are the project's own: a file one project's
	// command leaves there (usercustomize.py, .npmrc, Go's env file, Cargo's
	// config, a poisoned cache entry) must never run in another project's.
	own := c.ProjectCache(root)
	dirs := map[string]string{}
	for _, d := range []string{"home", "cache", "go-build", "go-mod", "npm"} {
		dirs[d] = filepath.Join(own, d)
		if err := os.MkdirAll(dirs[d], 0o700); err != nil {
			return nil, policy{}, err
		}
	}
	// Temp files go to a folder of the project's own under /tmp, which the
	// system clears: /tmp/xhaos-<uid>/sandboxes/<project>-<hash>.
	tmp, err := TempDir(root)
	if err != nil {
		return nil, policy{}, err
	}
	dirs["tmp"] = tmp
	home, _ := os.UserHomeDir()
	p := policy{
		Read:  []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/etc", "/opt", "/proc", "/sys", "/snap", "/nix", "/run/systemd/resolve", "/var/lib/ca-certificates"},
		Write: []string{root, own, tmp, "/dev"},
	}
	if c.LimitDevices {
		p.Write = []string{root, own, tmp, "/dev/shm"}
		p.Devices = append(slices.Clone(commonDevices), c.Devices...)
	}
	// Tools that write into their own folder (Flutter) are shared by every
	// project: the one part of the cache that is.
	p.Write = append(p.Write, c.toolDirs()...)
	// A submodule's or worktree's git data can live outside the project.
	p.Write = append(p.Write, GitDirs(root)...)
	// DNS: /etc/resolv.conf is often a link into /run (NetworkManager's,
	// systemd-resolved's), which commands do not otherwise see.
	if conf, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil && conf != "/etc/resolv.conf" {
		p.Files = append(p.Files, conf)
	}
	// Toolchains on PATH that live in the home folder (~/.local/go/bin,
	// ~/.cargo/bin, …), with their install folder when the entry is a bin/;
	// never the home folder itself or ~/.local (that holds Xhaos's data).
	// The server's own PATH must not reach into anything a command can
	// write (every project's temp folder included): it would run what a
	// command planted there.
	GuardPath(append(slices.Clone(p.Write), TempRoot(), SealedRoot(), c.Cache)...)
	path := os.Getenv("PATH")
	// Tools for commands only, in the cache: on their PATH, after the
	// system's (a name found earlier wins).
	for _, d := range c.toolDirs() {
		path += string(os.PathListSeparator) + filepath.Join(d, "bin")
	}
	for _, entry := range filepath.SplitList(path) {
		if entry == "" || !filepath.IsAbs(entry) {
			continue
		}
		p.Read = append(p.Read, entry)
		if home != "" && strings.HasPrefix(entry, home+"/") && filepath.Base(entry) == "bin" {
			parent := filepath.Dir(entry)
			if parent != home && parent != filepath.Join(home, ".local") {
				p.Read = append(p.Read, parent)
			}
		}
	}
	env := []string{
		"PATH=" + path,
		"HOME=" + dirs["home"],
		"TMPDIR=" + dirs["tmp"],
		"XDG_CACHE_HOME=" + dirs["cache"],
		"GOCACHE=" + dirs["go-build"],
		"GOMODCACHE=" + dirs["go-mod"],
		"npm_config_cache=" + dirs["npm"],
		"XHAOS_SANDBOX=1",
	}
	// Toolchain settings pass through: a system-wide rustup keeps its
	// toolchains in RUSTUP_HOME (under /opt or /usr, readable here), which its
	// cargo and rustc proxies need. CARGO_HOME does not: cargo's registry
	// cache stays in the command's own home, which it can write.
	for _, k := range []string{"LANG", "LC_ALL", "TERM", "TZ", "USER", "LOGNAME", "GOTOOLCHAIN", "GOROOT", "GOPATH", "GOFLAGS", "CGO_ENABLED", "RUSTUP_HOME", "RUSTUP_TOOLCHAIN"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	// git's global config: the owner's file when there is one, read-only
	// here. Without one, GIT_CONFIG_GLOBAL is /dev/null, so git never reads
	// a config under the sandbox's home, which a command could have written
	// (it would run in every later git command there).
	global := "/dev/null"
	if home != "" {
		for _, f := range []string{".gitconfig", ".config/git/config"} {
			if _, err := os.Stat(filepath.Join(home, f)); err == nil {
				p.Files = append(p.Files, filepath.Join(home, f))
				if global == "/dev/null" {
					global = filepath.Join(home, f)
				}
			}
		}
	}
	env = append(env, "GIT_CONFIG_GLOBAL="+global)
	if c.ProjectEnv != nil {
		env = append(env, c.ProjectEnv(root)...)
	}
	p.Read = slices.Compact(p.Read)
	return env, p, nil
}

// projectKey names root's own folders: <base name>-<hash of the path>.
func projectKey(root string) string {
	sum := sha256.Sum256([]byte(root))
	return fmt.Sprintf("%s-%x", filepath.Base(root), sum[:4])
}

// ProjectCache is the folder in the cache that holds the HOME and tool
// caches of commands in root (Cache/projects/<project>-<hash>).
func (c Config) ProjectCache(root string) string {
	return filepath.Join(c.Cache, "projects", projectKey(root))
}

// CargoTarget is the shared Cargo target folder of commands in root, in the
// project's cache: the one place every worktree of a project can build into
// when the project shares its target.
func (c Config) CargoTarget(root string) string {
	return filepath.Join(c.ProjectCache(root), "cargo-target")
}

// TempDir is the private temp folder for commands in root.
func TempDir(root string) (string, error) {
	return privateDir(filepath.Join(TempRoot(), projectKey(root)))
}

// SealedRoot holds sealed commands' scratch folders, apart from every
// project's TempDir: /tmp/xhaos-<uid>/sealed.
func SealedRoot() string {
	return filepath.Join(filepath.Dir(TempRoot()), "sealed")
}

// privateDir makes dir, under /tmp/xhaos-<uid>, and checks that folder is
// this user's alone.
func privateDir(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// Another user could have made /tmp/xhaos-<uid> first: it must be ours.
	top := filepath.Dir(TempRoot())
	if fi, err := os.Stat(top); err != nil {
		return "", err
	} else if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() || fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("sandbox: %s is not private to this user", top)
	}
	return dir, nil
}

// MaybeRun is the helper side: when this process was started by Command,
// it restricts itself and execs bash; it never returns then. Call it first
// in main (and in TestMain of packages that run commands).
func MaybeRun() {
	if len(os.Args) != 4 || os.Args[1] != helperArg {
		return
	}
	var p policy
	if err := json.Unmarshal([]byte(os.Args[2]), &p); err != nil {
		fail(err)
	}
	if p.Bwrap {
		// Inside bwrap: its mounts are the policy; only Unix sockets are left.
		if err := denySockets(p.DenyUDP); err != nil {
			fail(err)
		}
	} else if err := restrict(p); err != nil {
		fail(err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		fail(err)
	}
	fail(syscall.Exec(bash, []string{"bash", "-c", os.Args[3]}, os.Environ()))
}

func restrict(p policy) error {
	cfg := landlock.V6.BestEffort()
	rules := []landlock.Rule{
		landlock.RODirs(p.Read...).IgnoreIfMissing(),
		landlock.ROFiles(p.Files...).IgnoreIfMissing(),
		landlock.RWDirs(p.Write...).WithIoctlDev().WithRefer().IgnoreIfMissing(),
	}
	if len(p.Devices) > 0 {
		rules = append(rules, landlock.RWFiles(p.Devices...).WithIoctlDev().IgnoreIfMissing(),
			landlock.PathAccess(llsys.AccessFSReadDir, "/dev").IgnoreIfMissing())
	}
	if err := cfg.RestrictPaths(rules...); err != nil {
		return fmt.Errorf("landlock paths: %w", err)
	}
	// Signals and abstract UNIX sockets only reach processes in the same
	// sandbox (so a command cannot signal the server).
	if err := cfg.RestrictScoped(); err != nil {
		return fmt.Errorf("landlock scope: %w", err)
	}
	if p.Port > 0 {
		// BestEffort would quietly skip this on an older kernel: check.
		if ABI() < NetABI {
			return errors.New("landlock cannot restrict the network on this kernel")
		}
		if err := landlock.V6.RestrictNet(landlock.ConnectTCP(uint16(p.Port))); err != nil {
			return fmt.Errorf("landlock network: %w", err)
		}
	}
	if p.NoNet {
		// Bind and connect, with no rule for any port: no TCP connection
		// (this includes the server's own port on loopback) and no listening
		// socket, which would take in connections.
		if ABI() < NetABI {
			return errors.New("landlock cannot restrict the network on this kernel")
		}
		none := landlock.Config{HandledAccessNet: landlock.AccessNetSet(llsys.AccessNetBindTCP | llsys.AccessNetConnectTCP)}
		if err := none.RestrictNet(); err != nil {
			return fmt.Errorf("landlock network: %w", err)
		}
	}
	return denySockets(p.DenyUDP)
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "xhaos sandbox: %v\n", err)
	os.Exit(126)
}
