package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/retry"
	"github.com/devark28/xhaos/app/provider"
)

// The provider kinds an agent can be switched between. The first two make a
// native reply (Raw) that only their own adapter can replay; the others rebuild
// history from the text and tool calls.
var kinds = []struct {
	name   string
	native bool
}{{"anthropic", true}, {"claude-cli", true}, {"codex-cli", false}, {"openai", false}}

// kindFake stands in for the adapter of one provider kind and records the
// turns it is given. It answers a task with one tool call, then with text.
type kindFake struct {
	kind   string
	native bool
	log    *turnLog
}

type turnLog struct {
	mu    sync.Mutex
	turns []loggedTurn
}

type loggedTurn struct {
	kind string
	turn llm.Turn
}

func (l *turnLog) of(kind string) []llm.Turn {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []llm.Turn
	for _, t := range l.turns {
		if t.kind == kind {
			out = append(out, t.turn)
		}
	}
	return out
}

func (k *kindFake) Kind() string { return k.kind }
func (k *kindFake) Models(context.Context, llm.Credentials) ([]string, error) {
	return []string{"m"}, nil
}
func (k *kindFake) Stream(_ context.Context, _ llm.Credentials, t llm.Turn, onDelta func(string)) (llm.Result, error) {
	if t.Purpose == "title" {
		return llm.Result{InputTokens: 10, OutputTokens: 1}, nil
	}
	k.log.mu.Lock()
	k.log.turns = append(k.log.turns, loggedTurn{k.kind, t})
	k.log.mu.Unlock()
	raw := func(text string) json.RawMessage {
		if !k.native {
			return nil
		}
		return json.RawMessage(fmt.Sprintf(`{"made_by":%q,"model":%q,"text":%q,"thinking":"signed"}`, k.kind, t.Model, text))
	}
	last := t.Messages[len(t.Messages)-1]
	if len(last.Results) == 0 && last.Text != "" && !strings.HasPrefix(last.Text, "again") {
		// A task: look at a file first.
		call := tc("call-"+k.kind, "read_file", map[string]any{"path": "a.txt"})
		return llm.Result{Text: "looking", Calls: []llm.ToolCall{call}, StopReason: "tool_use", Raw: raw("looking")}, nil
	}
	text := fmt.Sprintf("%s on %s", k.kind, t.Model)
	onDelta(text)
	return llm.Result{Text: text, StopReason: "end_turn", Raw: raw(text)}, nil
}

func setupKinds(t *testing.T, log *turnLog) *harness {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello\n"), 0o644)
	h := setupIn(t, root, nil, func(o *backend.Options) {
		o.Adapters = nil
		for _, k := range kinds {
			o.Adapters = append(o.Adapters, retry.New(&kindFake{kind: k.name, native: k.native, log: log}))
		}
	})
	for _, k := range kinds {
		if _, err := h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: k.name, Kind: k.name, APIKey: "k", Models: []string{"m1", "m2"}}); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h *harness) say(t *testing.T, id int64, key, text string) {
	t.Helper()
	h.mu.Lock()
	h.events = nil
	h.mu.Unlock()
	if _, err := h.s.Agents.Message(agent.MessageRequest{IdempotencyKey: key, WorkspaceID: ws, AgentIDs: []int64{id}, Body: text}); err != nil {
		t.Fatal(err)
	}
	h.waitStatus(t, id, agent.StatusComplete)
}

func (h *harness) switchTo(t *testing.T, id int64, key, prov, model string) {
	t.Helper()
	if _, err := h.s.Agents.SetModel(agent.ModelRequest{IdempotencyKey: key, WorkspaceID: ws, AgentID: id, Provider: prov, Model: model}); err != nil {
		t.Fatal(err)
	}
}

// An agent that has made a tool call on one provider kind goes on after a
// switch to every other kind, and comes back, with its history intact: the new
// adapter gets the whole conversation (text, tool calls and their results) and
// is never handed a native reply made by another kind; the old kind, when the
// agent returns to it on the same model, gets its own native replies back,
// thinking included.
func TestSwitchBetweenEveryPairOfProviderKinds(t *testing.T) {
	for _, from := range kinds {
		for _, to := range kinds {
			if from.name == to.name {
				continue
			}
			t.Run(from.name+" to "+to.name, func(t *testing.T) {
				log := &turnLog{}
				h := setupKinds(t, log)
				a, err := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "first", Provider: from.name, Model: "m1"})
				if err != nil {
					t.Fatal(err)
				}
				h.waitStatus(t, a.ID, agent.StatusComplete)

				h.switchTo(t, a.ID, "to", to.name, "m2")
				h.say(t, a.ID, "second", "again, please")
				if h.lastReply(t) != to.name+" on m2" {
					t.Fatalf("after the switch the reply was %q", h.lastReply(t))
				}
				turns := log.of(to.name)
				if len(turns) != 1 {
					t.Fatalf("%s got %d turns, want 1", to.name, len(turns))
				}
				got := turns[0]
				if got.Model != "m2" {
					t.Fatalf("model = %q", got.Model)
				}
				// first (user), looking+call (assistant), result (user), answer, second.
				roles := ""
				for _, m := range got.Messages {
					roles += m.Role[:1]
				}
				if roles != "uauau" {
					t.Fatalf("history roles = %q: %+v", roles, got.Messages)
				}
				m := got.Messages
				if m[0].Text != "first" || m[1].Text != "looking" || len(m[1].Calls) != 1 || m[1].Calls[0].ID != "call-"+from.name ||
					m[1].Calls[0].Name != "read_file" || len(m[2].Results) != 1 || m[2].Results[0].CallID != "call-"+from.name ||
					!strings.Contains(m[2].Results[0].Content, "hello") || m[3].Text != from.name+" on m1" || m[4].Text != "again, please" {
					t.Fatalf("history lost something: %+v", m)
				}
				for _, i := range []int{1, 3} {
					if m[i].RawKind != from.name {
						t.Fatalf("message %d says it was made by %q, want %q: %s would replay it", i, m[i].RawKind, from.name, to.name)
					}
				}

				// Back on the first kind and model: its own replies replay as made.
				h.switchTo(t, a.ID, "back", from.name, "m1")
				h.say(t, a.ID, "third", "again, once more")
				back := log.of(from.name)
				last := back[len(back)-1]
				for i, m := range last.Messages {
					if m.Role != "assistant" {
						continue
					}
					switch m.RawKind {
					case from.name:
						if m.StripThinking {
							t.Errorf("message %d: a reply made by this model lost its thinking", i)
						}
						if from.native && !strings.Contains(string(m.Raw), `"made_by":"`+from.name+`"`) {
							t.Errorf("message %d: native reply not replayed: %s", i, m.Raw)
						}
					case to.name:
						if len(m.Calls) == 0 && m.Text != to.name+" on m2" {
							t.Errorf("message %d: reply of the other kind lost its text: %+v", i, m)
						}
					default:
						t.Errorf("message %d: unexpected kind %q", i, m.RawKind)
					}
				}
			})
		}
	}
}

// Thinking blocks are bound to the model that wrote them: within one provider
// kind, a switch to another model replays earlier replies without them, and
// switching back restores them.
func TestSwitchToAnotherModelOfTheSameKindStripsThinking(t *testing.T) {
	for _, kind := range []string{"anthropic", "claude-cli"} {
		t.Run(kind, func(t *testing.T) {
			log := &turnLog{}
			h := setupKinds(t, log)
			a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "first", Provider: kind, Model: "m1"})
			h.waitStatus(t, a.ID, agent.StatusComplete)

			stripped := func(turn llm.Turn) (strip, keep int) {
				for _, m := range turn.Messages {
					if m.Role == "assistant" && len(m.Raw) > 0 {
						if m.StripThinking {
							strip++
						} else {
							keep++
						}
					}
				}
				return
			}
			h.say(t, a.ID, "same", "again, same model")
			turns := log.of(kind)
			if s, k := stripped(turns[len(turns)-1]); s != 0 || k != 2 {
				t.Fatalf("same model: stripped %d, kept %d, want 0 and 2", s, k)
			}
			h.switchTo(t, a.ID, "m2", kind, "m2")
			h.say(t, a.ID, "other", "again, other model")
			turns = log.of(kind)
			if s, k := stripped(turns[len(turns)-1]); s != 3 || k != 0 {
				t.Fatalf("other model: stripped %d, kept %d, want 3 and 0", s, k)
			}
			h.switchTo(t, a.ID, "m1", kind, "m1")
			h.say(t, a.ID, "back", "again, back")
			turns = log.of(kind)
			// The replies of the first model replay whole again; the one the second model wrote does not.
			s, k := stripped(turns[len(turns)-1])
			if s != 1 || k != 3 {
				t.Fatalf("back on the first model: stripped %d, kept %d, want 1 stripped (the other model's reply) and 3 kept", s, k)
			}
		})
	}
}

// A switch made while a turn is running does not reach into it: the turn's
// remaining calls go to the model it started with, the note says so, and the
// next turn uses the new model.
func TestSwitchDuringATurnWaitsForTheNextTurn(t *testing.T) {
	var mu sync.Mutex
	var models []string
	started, release := make(chan struct{}), make(chan struct{})
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello\n"), 0o644)
	h := setupIn(t, root, func(turn llm.Turn) (llm.Result, error) {
		mu.Lock()
		models = append(models, turn.Model)
		first := len(models) == 1
		mu.Unlock()
		if first {
			close(started)
			<-release
			return llm.Result{Text: "looking", Calls: []llm.ToolCall{tc("c", "read_file", map[string]any{"path": "a.txt"})}, StopReason: "tool_use"}, nil
		}
		return llm.Result{Text: "ok", StopReason: "end_turn"}, nil
	})
	h.s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "f", Kind: "fake", APIKey: "k", Models: []string{"m1", "m2"}})
	a, _ := h.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "a", WorkspaceID: ws, Prompt: "go", Provider: "f", Model: "m1"})
	<-started
	h.switchTo(t, a.ID, "sw", "f", "m2")
	close(release)
	h.waitStatus(t, a.ID, agent.StatusComplete)

	mu.Lock()
	if len(models) != 2 || models[0] != "m1" || models[1] != "m1" {
		t.Fatalf("models of the turn's calls = %v, want m1 twice", models)
	}
	mu.Unlock()
	noted := false
	for _, raw := range transcript(t, h) {
		var m agent.MessageData
		json.Unmarshal([]byte(raw), &m)
		noted = noted || m.From == agent.FromSystem && strings.Contains(m.Body, "The turn in progress finishes on m1; the next turn uses m2.")
	}
	if !noted {
		t.Fatalf("no note about the running turn: %v", transcript(t, h))
	}
	h.say(t, a.ID, "next", "once more")
	mu.Lock()
	defer mu.Unlock()
	if models[len(models)-1] != "m2" {
		t.Fatalf("the next turn ran on %v", models)
	}
}
