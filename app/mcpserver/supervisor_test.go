package mcpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/mcpserver"
)

func local(t *testing.T, e *env, name string, args map[string]any) (map[string]any, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	text, err := e.s.MCPEndpoint.Local().Call(context.Background(), ws, name, raw)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s: %v in %s", name, err, text)
	}
	return out, nil
}

// The in-process tools are the endpoint's tools: same names, with a
// schema and a description each.
func TestLocalToolsAreTheEndpointsTools(t *testing.T) {
	e := setup(t, false, false)
	cs := e.connect(t, e.token(t, "all", mcpserver.Scopes...))
	l := e.s.MCPEndpoint.Local()
	// The supervisor has the endpoint's tools plus its own schedule tools,
	// which MCP tokens never see.
	endpoint := toolNames(t, cs)
	for _, n := range endpoint {
		if strings.HasPrefix(n, "schedule_") {
			t.Fatalf("endpoint lists %s", n)
		}
	}
	want := slices.Sorted(slices.Values(append(endpoint, "schedule_create", "schedule_delete", "schedule_list")))
	got := slices.Sorted(slices.Values(l.Names())) // the endpoint lists them by name
	if !slices.Equal(got, want) {
		t.Fatalf("local tools = %v, endpoint = %v", got, want)
	}
	specs, err := l.Specs()
	if err != nil || len(specs) != len(l.Names()) {
		t.Fatalf("specs = %d, %v", len(specs), err)
	}
	for _, s := range specs {
		if s.Description == "" || s.Schema.Properties == nil {
			t.Errorf("%s: description %q, properties %v", s.Name, s.Description, s.Schema.Properties)
		}
	}
	if _, err := l.Call(context.Background(), ws, "no_such_tool", nil); !errors.Is(err, apperr.NotFound) {
		t.Fatalf("unknown tool: err = %v, want NotFound", err)
	}
	if _, err := l.Call(context.Background(), ws, "create_agent", json.RawMessage(`{"task":"x","bogus":1}`)); err == nil || !strings.Contains(err.Error(), "invalid input") {
		t.Fatalf("unknown field: err = %v", err)
	}
}

// What the supervisor does is recorded as "supervisor"; a token cannot take
// that name, so the page never mixes the two up.
func TestSupervisorActionsAreAttributed(t *testing.T) {
	e := setup(t, false, false)
	made, err := local(t, e, "create_agent", map[string]any{"task": "Look at the readme", "title": "Reader"})
	if err != nil {
		t.Fatal(err)
	}
	n := int64(made["agent"].(map[string]any)["number"].(float64))
	if _, err := local(t, e, "send_message", map[string]any{"agent": n, "body": "And the license."}); err != nil {
		t.Fatal(err)
	}
	if _, err := local(t, e, "stop_agent", map[string]any{"agent": n, "terminate": true}); err != nil {
		t.Fatal(err)
	}
	msgs, _ := agentStore(e).Messages(ws, n)
	for _, m := range msgs {
		if m.From != agent.FromAgent && m.Via != mcpserver.Supervisor {
			t.Errorf("message %+v: via %q, want %q", m, m.Via, mcpserver.Supervisor)
		}
	}
	if len(msgs) < 3 {
		t.Fatalf("messages = %+v", msgs)
	}
	for _, name := range []string{"supervisor", "Supervisor"} {
		if _, err := e.s.MCPTokens.Create(mcpserver.CreateRequest{WorkspaceID: ws, Name: name, Scopes: []string{mcpserver.ScopeRead}, Passphrase: "correct horse battery"}); !errors.Is(err, apperr.Invalid) {
			t.Errorf("token named %q: err = %v, want Invalid", name, err)
		}
	}
}

// A supervisor chat is the owner's: MCP clients neither list it, read it,
// message it nor see its events or questions.
func TestSupervisorChatIsHiddenFromClients(t *testing.T) {
	e := setup(t, false, false)
	cs := e.connect(t, e.token(t, "cc", mcpserver.ScopeRead, mcpserver.ScopeDrive, mcpserver.ScopeAnswer))
	since := ok(t, cs, "wait_for_events", nil)["seq"].(float64)
	chat, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "chat", WorkspaceID: ws, Title: "Chat", Role: agent.RoleSupervisor, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := e.s.Agents.Create(agent.CreateRequest{IdempotencyKey: "w", WorkspaceID: ws, Title: "Worker", Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	pendingCommit(t, e, chat.ID, "c1", "git commit -m x", false)

	listed := mustJSON(ok(t, cs, "list_agents", nil))
	if strings.Contains(listed, `"Chat"`) || !strings.Contains(listed, `"Worker"`) {
		t.Fatalf("list_agents = %s", listed)
	}
	if q := mustJSON(ok(t, cs, "list_questions", nil)); strings.Contains(q, "Chat") {
		t.Fatalf("list_questions shows the chat: %s", q)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"get_agent", map[string]any{"agent": chat.ID}},
		{"send_message", map[string]any{"agent": chat.ID, "body": "hi"}},
		{"start_agent", map[string]any{"agent": chat.ID}},
		{"stop_agent", map[string]any{"agent": chat.ID, "terminate": true}},
		{"set_model", map[string]any{"agent": chat.ID, "provider": "sim", "model": "scripted-fast"}},
		{"answer_question", map[string]any{"question_id": mustQID(chat.ID, "c1"), "decision": "allow"}},
	} {
		if text, isErr := call(t, cs, c.tool, c.args); !isErr || !strings.Contains(text, "not found") {
			t.Errorf("%s on the chat: err=%v %s, want not found", c.tool, isErr, text)
		}
	}
	events := mustJSON(ok(t, cs, "wait_for_events", map[string]any{"since": since, "timeout_seconds": 1}))
	if strings.Contains(events, `"Chat"`) || !strings.Contains(events, `"Worker"`) {
		t.Fatalf("events = %s", events)
	}
	// The supervisor itself can still use the same call on a worker.
	if _, err := local(t, e, "get_agent", map[string]any{"agent": worker.ID}); err != nil {
		t.Fatal(err)
	}
}

// The supervisor and an MCP client answer the same question at once: one
// answer is taken, the other is told it was answered, and the page shows who.
func TestSupervisorAndClientRaceForAnAnswer(t *testing.T) {
	for round := 0; round < 5; round++ {
		e := setup(t, true, false)
		cs := e.connect(t, e.token(t, "Claude Code", mcpserver.ScopeRead, mcpserver.ScopeDrive, mcpserver.ScopeAnswer))
		made := ok(t, cs, "create_agent", map[string]any{"task": "Please ask me which approach to take"})
		n := int64(made["agent"].(map[string]any)["number"].(float64))
		var qid string
		waitFor(t, "the question", func() bool {
			qs := ok(t, cs, "list_questions", nil)["questions"].([]any)
			if len(qs) == 1 {
				qid = qs[0].(map[string]any)["id"].(string)
			}
			return qid != ""
		})
		args := map[string]any{"question_id": qid, "choice": "the thorough one"}
		raw, _ := json.Marshal(args)
		var wg sync.WaitGroup
		var viaClient, viaChat error
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, err := e.s.MCPEndpoint.Local().Call(context.Background(), ws, "answer_question", raw)
			viaChat = err
		}()
		go func() {
			defer wg.Done()
			<-start
			text, isErr := call(t, cs, "answer_question", args)
			if isErr {
				viaClient = errors.New(text)
			}
		}()
		close(start)
		wg.Wait()
		if (viaChat == nil) == (viaClient == nil) {
			t.Fatalf("round %d: supervisor err = %v, client err = %v; exactly one should win", round, viaChat, viaClient)
		}
		loser := viaChat
		if loser == nil {
			loser = viaClient
		}
		if !strings.Contains(loser.Error(), "already") {
			t.Errorf("round %d: the loser should be told the question was answered, got %v", round, loser)
		}
		winner := mcpserver.Supervisor
		if viaChat != nil {
			winner = "Claude Code"
		}
		states, _ := agentStore(e).Tools(ws, n)
		found := false
		for _, d := range states {
			if d.Name == "ask_user" && d.State != agent.ToolPending {
				found = true
				if d.Via != winner {
					t.Errorf("round %d: answer via %q, want %q", round, d.Via, winner)
				}
			}
		}
		if !found {
			t.Fatalf("round %d: no answered ask_user in %+v", round, states)
		}
	}
}
