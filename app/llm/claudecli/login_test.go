package claudecli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/llm"
)

// Made-up tokens in the shape `claude setup-token` prints.
var (
	tokenA = "sk-ant-oat01-good-" + strings.Repeat("A", 90)
	tokenB = "sk-ant-oat01-good-" + strings.Repeat("B", 90)
	tokenX = "sk-ant-oat01-revoked-" + strings.Repeat("X", 87)
)

func keyed(token, account string) llm.Credentials {
	return llm.Credentials{APIKey: token, Account: account}
}

// inherited is a server environment carrying the server's own login and
// secrets that a provider with its own token must not see.
var inherited = []string{"CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-server", "CLAUDE_CONFIG_DIR=/home/server/.claude",
	"CLAUDE_SECURESTORAGE_CONFIG_DIR=/home/server/.claude", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN=sk-ant-ort01-server",
	"ANTHROPIC_API_KEY=sk-ant-api03-server", "HOME=/home/server", "USER=server", "PATH=/usr/bin"}

func values(env []string, key string) []string {
	var out []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

func TestChildEnvWithOwnToken(t *testing.T) {
	env, err := childEnv(inherited, login{token: tokenA, dir: "/state/claude-cli/a"}, "DISABLE_AUTO_COMPACT=1")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{tokenEnv: tokenA, "CLAUDE_CONFIG_DIR": "/state/claude-cli/a", "HOME": "/home/server", "DISABLE_AUTO_COMPACT": "1"} {
		if got := values(env, key); len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q, want exactly %q", key, got, want)
		}
	}
	for _, key := range []string{"CLAUDE_SECURESTORAGE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "ANTHROPIC_API_KEY"} {
		if got := values(env, key); len(got) != 0 {
			t.Errorf("%s was inherited: %q", key, got)
		}
	}
	if strings.Contains(strings.Join(env, "\n"), "server/.claude") || strings.Contains(strings.Join(env, "\n"), "oat01-server") {
		t.Errorf("the server's login reached the child: %q", env)
	}
}

func TestChildEnvWithoutKeyIsUnchanged(t *testing.T) {
	env, err := childEnv(inherited, login{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-server", "CLAUDE_CONFIG_DIR=/home/server/.claude",
		"CLAUDE_SECURESTORAGE_CONFIG_DIR=/home/server/.claude", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN=sk-ant-ort01-server",
		"HOME=/home/server", "USER=server", "PATH=/usr/bin"}
	if strings.Join(env, "\n") != strings.Join(want, "\n") {
		t.Fatalf("env = %q\nwant %q", env, want)
	}
}

func TestEachProviderHasItsOwnFolder(t *testing.T) {
	state := filepath.Join(t.TempDir(), "claude-cli")
	a := Adapter{StateDir: state}
	one, err := a.login(keyed(tokenA, "default/claude"))
	if err != nil {
		t.Fatal(err)
	}
	two, err := a.login(keyed(tokenB, "default/claude-2"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.login(keyed(tokenA, "team/claude")) // same ID, another workspace
	if err != nil {
		t.Fatal(err)
	}
	if one.dir == two.dir || one.dir == other.dir || filepath.Dir(one.dir) != state {
		t.Fatalf("folders %s %s %s", one.dir, two.dir, other.dir)
	}
	for _, dir := range []string{state, one.dir, two.dir} {
		if !ours(dir) {
			t.Errorf("%s is not a private folder", dir)
		}
	}
	// The same provider keeps its folder and what Claude Code left there.
	kept := filepath.Join(one.dir, ".claude.json")
	if err := os.WriteFile(kept, []byte(`{"oauthAccount":{"emailAddress":"a@example.invalid"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := a.login(keyed(tokenA, "default/claude"))
	if err != nil || again.dir != one.dir {
		t.Fatalf("%v %s", err, again.dir)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatal("the provider's own files were removed")
	}
	// A new token is another account: nothing of the old one stays.
	if _, err := a.login(keyed(tokenB, "default/claude")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Fatal("the old account's files survived a token change")
	}
	for _, file := range []string{".xhaos-token"} {
		raw, _ := os.ReadFile(filepath.Join(one.dir, file))
		if strings.Contains(string(raw), tokenB) {
			t.Fatal("the token was written to disk")
		}
	}
	// No key: the server's login, no folder.
	if l, err := a.login(llm.Credentials{Account: "default/plain"}); err != nil || l.own() || l.dir != "" {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := os.Stat(providerDir(state, "default/plain")); !os.IsNotExist(err) {
		t.Fatal("a keyless provider got a folder")
	}
}

func TestBadKeysAreRefusedWithoutQuotingThem(t *testing.T) {
	a := Adapter{StateDir: t.TempDir()}
	for _, c := range []struct {
		creds llm.Credentials
		want  string
	}{
		{keyed("sk-ant-api03-"+strings.Repeat("k", 40), "default/c"), "not an Anthropic API key"},
		{keyed("sk-ant-ort01-"+strings.Repeat("r", 40), "default/c"), "claude setup-token"},
		{keyed("sk-ant-oat01-has space"+strings.Repeat("s", 40), "default/c"), "claude setup-token"},
		{keyed(tokenA, ""), "no name"},
	} {
		_, err := a.login(c.creds)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v, want %q", err, c.want)
			continue
		}
		if strings.Contains(err.Error(), c.creds.APIKey) || strings.Contains(err.Error(), c.creds.APIKey[len(c.creds.APIKey)-12:]) {
			t.Errorf("the key is in the error: %v", err)
		}
	}
	if _, err := (Adapter{}).login(keyed(tokenA, "default/c")); !errors.Is(err, errNoStateDir) {
		t.Errorf("no state folder: %v", err)
	}
}

func TestTurnRunsWithTheProvidersToken(t *testing.T) {
	a, dir := adapter(t, "text", inherited...)
	a.StateDir = filepath.Join(t.TempDir(), "claude-cli")
	var dirs []string
	for _, c := range []llm.Credentials{keyed(tokenA, "default/claude"), keyed(tokenB, "default/claude-2")} {
		if _, err := a.Stream(context.Background(), c, ask("hi"), nil); err != nil {
			t.Fatal(err)
		}
		got := read(t, dir)
		if v, _ := got.env(tokenEnv); v != c.APIKey {
			t.Errorf("token %q, want the provider's", v)
		}
		config, _ := got.env("CLAUDE_CONFIG_DIR")
		if config != providerDir(a.StateDir, c.Account) {
			t.Errorf("config folder %q", config)
		}
		for _, k := range []string{"CLAUDE_SECURESTORAGE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "ANTHROPIC_API_KEY"} {
			if _, ok := got.env(k); ok {
				t.Errorf("%s reached Claude Code", k)
			}
		}
		dirs = append(dirs, config)
	}
	if dirs[0] == dirs[1] {
		t.Fatal("two providers share a folder")
	}
	// No key: the server's login, as before.
	if _, err := a.Stream(context.Background(), llm.Credentials{Account: "default/plain"}, ask("hi"), nil); err != nil {
		t.Fatal(err)
	}
	got := read(t, dir)
	if v, _ := got.env(tokenEnv); v != "sk-ant-oat01-server" {
		t.Errorf("keyless token %q", v)
	}
	if v, _ := got.env("CLAUDE_CONFIG_DIR"); v != "/home/server/.claude" {
		t.Errorf("keyless config %q", v)
	}
}

func TestResumedSessionStaysOnItsProvider(t *testing.T) {
	a, log := adapter(t, "text", inherited...)
	a.StateDir = filepath.Join(t.TempDir(), "claude-cli")
	s := &llm.Session{}
	t.Cleanup(func() { _ = s.Close() })
	creds := keyed(tokenA, "default/claude")
	turn := ask("first")
	turn.Session = s
	res, err := a.Stream(context.Background(), creds, turn, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := read(t, log)
	home := providerDir(a.StateDir, creds.Account)
	check := func(got seen, token string) {
		t.Helper()
		if v, _ := got.env(tokenEnv); v != token {
			t.Errorf("token %q", v)
		}
		if v, _ := got.env("CLAUDE_SECURESTORAGE_CONFIG_DIR"); v != providerDir(a.StateDir, map[string]string{tokenA: "default/claude", tokenB: "default/claude-2"}[token]) {
			t.Errorf("secure storage %q, want the provider's folder", v)
		}
		if v, _ := got.env("CLAUDE_CONFIG_DIR"); strings.HasPrefix(v, "/home/server") || !ours(v) {
			t.Errorf("session config %q", v)
		}
	}
	check(first, tokenA)
	if v, _ := first.env("CLAUDE_SECURESTORAGE_CONFIG_DIR"); v != home {
		t.Fatalf("secure storage %q", v)
	}
	turn = extend(turn, res, "second")
	if res, err = a.Stream(context.Background(), creds, turn, nil); err != nil {
		t.Fatal(err)
	}
	second := read(t, log)
	check(second, tokenA)
	if second.flag("--resume") != first.flag("--session-id") {
		t.Fatal("the same provider did not resume its session")
	}
	// The agent moved to another subscription: its session is not resumed there.
	turn = extend(turn, res, "third")
	if _, err = a.Stream(context.Background(), keyed(tokenB, "default/claude-2"), turn, nil); err != nil {
		t.Fatal(err)
	}
	third := read(t, log)
	check(third, tokenB)
	if third.flag("--resume") != "\x00missing" || third.flag("--session-id") == first.flag("--session-id") {
		t.Fatalf("another provider resumed the session: %q", third.Args)
	}
}

func TestTestChecksTheProvidersToken(t *testing.T) {
	a, log := adapter(t, "token", inherited...)
	a.StateDir = filepath.Join(t.TempDir(), "claude-cli")
	models, err := a.Models(context.Background(), keyed(tokenA, "default/claude"))
	if err != nil || len(models) != len(DefaultModels) {
		t.Fatalf("%v %v", models, err)
	}
	got := read(t, log)
	if v, _ := got.env(tokenEnv); v != tokenA {
		t.Errorf("auth status ran with token %q", v)
	}
	if v, _ := got.env("CLAUDE_CONFIG_DIR"); v != providerDir(a.StateDir, "default/claude") {
		t.Errorf("auth status ran in %q", v)
	}
	_, err = a.Models(context.Background(), keyed(tokenX, "default/claude-2"))
	if !errors.Is(err, ErrTokenLoggedOut) || !errors.Is(err, ErrLoggedOut) {
		t.Fatalf("a refused token: %v", err)
	}
	if strings.Contains(err.Error(), "claude auth login") || strings.Contains(err.Error(), tokenX[len(tokenX)-12:]) {
		t.Errorf("error %q", err)
	}
	if v := a.Verified(keyed(tokenA, "default/claude")); !strings.Contains(v, "own token") || strings.Contains(v, tokenA[len(tokenA)-12:]) {
		t.Errorf("Verified %q", v)
	}
	if v := a.Verified(llm.Credentials{}); !strings.Contains(v, "server's user") {
		t.Errorf("Verified %q", v)
	}
}

func TestNoTokenInErrors(t *testing.T) {
	tail := tokenA[len(tokenA)-12:]
	for _, scenario := range []string{"leak", "loggedout", "crash", "failed"} {
		a, _ := adapter(t, scenario, inherited...)
		a.StateDir = filepath.Join(t.TempDir(), "claude-cli")
		_, err := a.Stream(context.Background(), keyed(tokenA, "default/claude"), ask("hi"), nil)
		if err == nil {
			t.Fatalf("%s: no error", scenario)
		}
		if strings.Contains(err.Error(), tail) || strings.Contains(err.Error(), "oat01-good") {
			t.Errorf("%s: the token is in %q", scenario, err)
		}
		if scenario == "leak" && !strings.Contains(err.Error(), "token=[token]") {
			t.Errorf("leak: %q", err)
		}
		if scenario == "loggedout" && !errors.Is(err, ErrTokenLoggedOut) {
			t.Errorf("loggedout: %v", err)
		}
	}
	// The server's own token is kept out of errors too.
	a, _ := adapter(t, "leak", "CLAUDE_CODE_OAUTH_TOKEN="+tokenB)
	_, err := a.Stream(context.Background(), llm.Credentials{}, ask("hi"), nil)
	if err == nil || strings.Contains(err.Error(), tokenB[len(tokenB)-12:]) {
		t.Errorf("server token: %v", err)
	}
}
