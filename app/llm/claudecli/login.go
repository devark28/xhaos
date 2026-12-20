package claudecli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/devark28/xhaos/app/llm"
)

// tokenEnv carries a provider's own Claude Code OAuth token to the child.
const tokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

// tokenPrefix starts every OAuth token `claude setup-token` makes.
const tokenPrefix = "sk-ant-oat"

// login is how one provider signs in. Without a key it is the zero value: the
// server user's own Claude Code login. With one, the key is that provider's
// OAuth token, and dir its private Claude Code config folder, so two
// subscriptions never share a login, settings or session files.
type login struct {
	token string
	dir   string
}

func (l login) own() bool { return l.token != "" }

var (
	errNoAccount  = errors.New("Claude Code: this provider has a token but no name to keep its login apart; save the provider again")
	errNoStateDir = errors.New("Claude Code: the server has no folder for per-provider logins")
	errNotToken   = errors.New("the key of a Claude subscription provider must be a Claude Code OAuth token (starts with " + tokenPrefix + "01-): run `claude setup-token` and paste what it prints, or leave the key empty to use the server's own login")
	errAPIKey     = errors.New("the key of a Claude subscription provider is a Claude Code OAuth token, not an Anthropic API key: run `claude setup-token` and paste what it prints, or add an Anthropic provider for the API key")
)

// ErrTokenLoggedOut says a provider's own token was not accepted. It is also
// ErrLoggedOut, for callers that only ask whether Claude Code can sign in.
var ErrTokenLoggedOut error = tokenLoggedOut{}

type tokenLoggedOut struct{}

func (tokenLoggedOut) Error() string {
	return "Claude Code does not accept this provider's OAuth token. Make a new one with `claude setup-token` and paste it as the provider's key in Settings → Models."
}
func (tokenLoggedOut) Is(target error) bool { return target == ErrLoggedOut }

// checkToken refuses what is clearly not a setup-token. It never quotes the key.
func checkToken(token string) error {
	if strings.HasPrefix(token, "sk-ant-api") {
		return errAPIKey
	}
	if !strings.HasPrefix(token, tokenPrefix) || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return errNotToken
	}
	return nil
}

// loginMu keeps two turns of one provider from preparing its folder at once.
var loginMu sync.Mutex

// login resolves creds to a sign-in, creating the provider's folder (mode
// 700) on first use. A changed token empties the folder: what Claude Code
// kept there belonged to the other account.
func (a Adapter) login(creds llm.Credentials) (login, error) {
	token := strings.TrimSpace(creds.APIKey)
	if token == "" {
		return login{}, nil
	}
	if err := checkToken(token); err != nil {
		return login{}, err
	}
	if a.StateDir == "" {
		return login{}, errNoStateDir
	}
	if creds.Account == "" {
		return login{}, errNoAccount
	}
	dir := providerDir(a.StateDir, creds.Account)
	loginMu.Lock()
	defer loginMu.Unlock()
	if err := os.MkdirAll(a.StateDir, 0o700); err != nil {
		return login{}, fmt.Errorf("Claude Code: per-provider folder: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return login{}, fmt.Errorf("Claude Code: per-provider folder: %w", err)
	}
	if !ours(dir) {
		return login{}, fmt.Errorf("Claude Code: %s is not a private folder of this user (mode 700); remove it and try again", dir)
	}
	sum := sha256.Sum256([]byte(token))
	mark := filepath.Join(dir, ".xhaos-token")
	want := hex.EncodeToString(sum[:])
	if have, err := os.ReadFile(mark); err != nil || string(have) != want {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return login{}, fmt.Errorf("Claude Code: clear the per-provider folder: %w", err)
			}
		}
		if err := os.WriteFile(mark, []byte(want), 0o600); err != nil {
			return login{}, fmt.Errorf("Claude Code: per-provider folder: %w", err)
		}
	}
	return login{token: token, dir: dir}, nil
}

// providerDir is a provider's folder under the state folder, named by a hash
// so any workspace or provider ID makes a plain name.
func providerDir(state, account string) string {
	sum := sha256.Sum256([]byte(account))
	return filepath.Join(state, hex.EncodeToString(sum[:8]))
}

// redact makes sure no error text carries the token, whatever Claude Code
// wrote to stderr. The original stays reachable for errors.Is.
func (l login) redact(err error) error {
	if err == nil || !l.own() || !strings.Contains(err.Error(), l.token) {
		return err
	}
	return redacted{text: scrub(err.Error(), l.token), err: err}
}

type redacted struct {
	text string
	err  error
}

func (r redacted) Error() string { return r.text }
func (r redacted) Unwrap() error { return r.err }
