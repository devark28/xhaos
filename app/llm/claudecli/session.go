package claudecli

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/devark28/xhaos/app/llm"
)

// cliSession is disposable: the Xhaos log, not this file, owns history. Hash
// frames without shouldQuery, which changes when the last user becomes history.
type cliSession struct {
	ID         string
	Settings   [32]byte
	Prefix     [32]byte
	Count      int
	Transcript string
	Digest     [32]byte
	LastUUID   string
}

func frameHash(in []frame) [32]byte {
	msgs := make([]map[string]any, len(in))
	for i, f := range in {
		msgs[i] = f.Message
	}
	raw, _ := json.Marshal(msgs)
	return sha256.Sum256(raw)
}

func sessionSettings(turn llm.Turn, program string, env []string, self string, login []byte) [32]byte {
	raw, _ := json.Marshal([]any{turn.Model, turn.System, turn.Tools, program, env, self, string(login)})
	return sha256.Sum256(raw)
}

func (s *cliSession) matches(settings [32]byte, in []frame) bool {
	if s.ID == "" || s.Settings != settings || s.Count <= 0 || len(in) <= s.Count || in[s.Count].Type != "user" || frameHash(in[:s.Count]) != s.Prefix {
		return false
	}
	raw, err := os.ReadFile(s.Transcript)
	return err == nil && sha256.Sum256(raw) == s.Digest && s.LastUUID != ""
}

// loginConfig copies only identity metadata. Secure storage stays at its original
// location (including keychain identity); transcripts and settings live privately.
// Claude Code 2.1.341 supports CLAUDE_SECURESTORAGE_CONFIG_DIR independently of
// CLAUDE_CONFIG_DIR. Both were checked locally with network syscalls denied.
func loginConfig(env []string) (config, secure string, login []byte, err error) {
	config = envValue(env, "CLAUDE_CONFIG_DIR")
	global := ""
	if config == "" {
		config = filepath.Join(envValue(env, "HOME"), ".claude")
		global = filepath.Join(envValue(env, "HOME"), ".claude.json")
	} else {
		global = filepath.Join(config, ".claude.json")
	}
	config, err = filepath.Abs(config)
	if err != nil {
		return
	}
	secure = envValue(env, "CLAUDE_SECURESTORAGE_CONFIG_DIR")
	if secure == "" {
		secure = config
	}
	secure, err = filepath.Abs(secure)
	if err != nil {
		return
	}
	raw, readErr := os.ReadFile(global)
	if readErr != nil && !os.IsNotExist(readErr) {
		err = readErr
		return
	}
	var owner map[string]json.RawMessage
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &owner); err != nil {
			return
		}
	}
	identity := map[string]json.RawMessage{}
	for _, k := range []string{"oauthAccount", "userID"} {
		if v, ok := owner[k]; ok {
			identity[k] = v
		}
	}
	login, err = json.Marshal(identity)
	return
}

func prepareSession(dir string, settings [32]byte, in []frame, login []byte) (*cliSession, []frame, bool, error) {
	state := filepath.Join(dir, "session.json")
	s := &cliSession{}
	if raw, err := os.ReadFile(state); err == nil {
		_ = json.Unmarshal(raw, s)
	}
	if s.matches(settings, in) {
		return s, in[s.Count:], true, nil
	}
	// A changed prefix or a missing/damaged transcript starts a fresh session.
	// Keep cwd stable even across replays; it is part of Claude Code's lookup key.
	if err := os.RemoveAll(filepath.Join(dir, "config")); err != nil {
		return nil, nil, false, err
	}
	if err := os.Remove(state); err != nil && !os.IsNotExist(err) {
		return nil, nil, false, err
	}
	for _, name := range []string{"config", "cwd"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			return nil, nil, false, err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "config", ".claude.json"), login, 0o600); err != nil {
		return nil, nil, false, err
	}
	s = &cliSession{ID: sessionID(rand.Text(), in[0]), Settings: settings}
	return s, in, false, nil
}

// conversationHash compares the logical messages in the saved parent chain to
// what Xhaos supplied and accepted. CLI attachments carry its stable reminders;
// extra user messages (including synthesized tool results) cannot pass this check.
func conversationHash(in []frame) [32]byte {
	var merged []frame
	for _, f := range in {
		var content []any
		switch c := f.Message["content"].(type) {
		case string:
			content = []any{map[string]any{"type": "text", "text": c}}
		case []any:
			content = c
		}
		if len(merged) > 0 && merged[len(merged)-1].Type == f.Type {
			last := &merged[len(merged)-1]
			last.Message["content"] = append(last.content(), content...)
		} else {
			merged = append(merged, frame{Type: f.Type, Message: map[string]any{"role": f.Type, "content": slices.Clone(content)}})
		}
	}
	return frameHash(merged)
}

func (s *cliSession) save(dir string, expected []frame) error {
	files, err := filepath.Glob(filepath.Join(dir, "config", "projects", "*", s.ID+".jsonl"))
	if err != nil {
		return err
	}
	if len(files) != 1 || s.LastUUID == "" {
		return fmt.Errorf("Claude Code did not persist an identifiable session")
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		return err
	}
	type row struct {
		Type    string         `json:"type"`
		UUID    string         `json:"uuid"`
		Parent  string         `json:"parentUuid"`
		Message map[string]any `json:"message"`
	}
	rows := map[string]row{}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64<<10), 64<<20)
	for scanner.Scan() {
		var r row
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			return err
		}
		if r.UUID != "" {
			rows[r.UUID] = r
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	var stored []frame
	visited := map[string]bool{}
	for id := s.LastUUID; id != ""; {
		r, ok := rows[id]
		if !ok || visited[id] {
			return fmt.Errorf("Claude Code session has an incomplete parent chain")
		}
		visited[id] = true
		switch r.Type {
		case "user", "assistant":
			stored = append(stored, frame{Type: r.Type, Message: r.Message})
		case "attachment", "system": // native context and bookkeeping
		default:
			return fmt.Errorf("unexpected Claude Code history record %q", r.Type)
		}
		id = r.Parent
	}
	slices.Reverse(stored)
	if conversationHash(stored) != conversationHash(expected) {
		return fmt.Errorf("Claude Code stored different conversation messages")
	}
	s.Count, s.Prefix = len(expected), frameHash(expected)
	s.Transcript, s.Digest = files[0], sha256.Sum256(raw)
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "session.json"), data, 0o600)
}
