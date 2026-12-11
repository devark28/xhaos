package supervisor_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/egress"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/sim"
	"github.com/devark28/xhaos/app/mcpserver"
	"github.com/devark28/xhaos/app/policy"
	"github.com/devark28/xhaos/app/provider"
	"github.com/devark28/xhaos/app/sandbox"
	"github.com/devark28/xhaos/app/supervisor"
	"github.com/devark28/xhaos/app/workspace"
)

const ws = workspace.DefaultID

func TestMain(m *testing.M) {
	sandbox.MaybeRun()
	egress.MaybeConnect()
	os.Exit(m.Run())
}

func open(t *testing.T) *backend.Services {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := backend.Open(filepath.Join(t.TempDir(), "x.db"), backend.Options{Root: root, Adapters: []llm.Adapter{sim.Adapter{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.Providers.Save(provider.SaveRequest{WorkspaceID: ws, ID: "sim", Kind: sim.Kind, Models: []string{"scripted-fast"}}); err != nil {
		t.Fatal(err)
	}
	return s
}

func chat(t *testing.T, s *backend.Services, review string) agent.Agent {
	t.Helper()
	p := policy.Policy{Access: "rw", Review: review, Commit: "review"}
	a, err := s.Agents.Create(agent.CreateRequest{IdempotencyKey: "chat-" + review, WorkspaceID: ws, Title: "Chat", Role: agent.RoleSupervisor, Provider: "sim", Model: "scripted-fast", Policy: &p})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func say(t *testing.T, s *backend.Services, a agent.Agent, body string) {
	t.Helper()
	if _, err := s.Agents.Message(agent.MessageRequest{IdempotencyKey: body, WorkspaceID: ws, AgentIDs: []int64{a.ID}, Body: body}); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func store(s *backend.Services) *agent.Store { return agent.NewStore(s.DB(), nil) }

func workers(t *testing.T, s *backend.Services) []agent.Agent {
	t.Helper()
	snap, err := s.Agents.Snapshot(ws)
	if err != nil {
		t.Fatal(err)
	}
	var out []agent.Agent
	for _, a := range snap.Agents {
		if a.Role != agent.RoleSupervisor {
			out = append(out, a)
		}
	}
	return out
}

func lastReply(t *testing.T, s *backend.Services, a agent.Agent) string {
	t.Helper()
	msgs, _ := store(s).Messages(ws, a.ID)
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].From == agent.FromAgent && msgs[i].Body != "" {
			return msgs[i].Body
		}
	}
	return ""
}

// Under auto review the supervisor starts an agent on a task, tells it
// something, and the page can see who did both.
func TestSupervisorStartsAndMessagesAnAgent(t *testing.T) {
	s := open(t)
	c := chat(t, s, "auto")
	say(t, s, c, "Please start an agent: Please ask me which approach to take")
	waitFor(t, "the agent", func() bool { return len(workers(t, s)) == 1 })
	w := workers(t, s)[0]
	waitFor(t, "the chat's reply", func() bool { return strings.Contains(lastReply(t, s, c), "Started an agent") })
	first, _ := store(s).Messages(ws, w.ID)
	if first[0].From != agent.FromOwner || first[0].Via != mcpserver.Supervisor || !strings.Contains(first[0].Body, "which approach") {
		t.Fatalf("first message = %+v", first[0])
	}
	// The chat's own history holds its tool call, run through the gate.
	states, _ := store(s).Tools(ws, c.ID)
	var saw bool
	for _, d := range states {
		if d.Name == "create_agent" {
			saw = d.State == agent.ToolDone && d.By == ""
		}
	}
	if !saw {
		t.Fatalf("create_agent states = %+v", states)
	}

	// The agent asks; the supervisor answers it, as "supervisor".
	waitFor(t, "the question", func() bool { a, _ := store(s).Get(ws, w.ID); return a.Status == agent.StatusAttention })
	say(t, s, c, "Answer the questions that are waiting")
	for i := 0; i < 200 && !strings.Contains(lastReply(t, s, c), "Answered"); i++ {
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(lastReply(t, s, c), "Answered") {
		st, _ := store(s).Tools(ws, c.ID)
		t.Fatalf("no answer: %+v | reply %q", st, lastReply(t, s, c))
	}
	waitFor(t, "the agent to finish", func() bool { a, _ := store(s).Get(ws, w.ID); return a.Status == agent.StatusComplete })
	st, _ := store(s).Tools(ws, w.ID)
	for _, d := range st {
		if d.Name == "ask_user" && d.Via != mcpserver.Supervisor {
			t.Fatalf("answer via %q, want %q", d.Via, mcpserver.Supervisor)
		}
	}

	say(t, s, c, "tell #"+itoa(w.ID)+" one more look please")
	waitFor(t, "the message", func() bool { return strings.Contains(lastReply(t, s, c), "Told #") })
	msgs, _ := store(s).Messages(ws, w.ID)
	var told bool
	for _, m := range msgs {
		told = told || m.From == agent.FromOwner && m.Via == mcpserver.Supervisor && strings.Contains(m.Body, "one more look")
	}
	if !told {
		t.Fatalf("no message via the supervisor in %+v", msgs)
	}
}

// Under manual review its acting calls wait for the owner, like any agent's;
// a denial is what the chat sees; reads need no one.
func TestSupervisorActionsFollowThePolicy(t *testing.T) {
	s := open(t)
	c := chat(t, s, "manual")
	say(t, s, c, "Show me the agents")
	waitFor(t, "a read to run", func() bool { return strings.Contains(lastReply(t, s, c), "no agents yet") })

	say(t, s, c, "Please start an agent: Look at the readme")
	var callID string
	waitFor(t, "the approval", func() bool {
		st, _ := store(s).Tools(ws, c.ID)
		for _, d := range st {
			if d.Name == "create_agent" && d.State == agent.ToolPending {
				callID = d.CallID
			}
		}
		return callID != ""
	})
	if n := len(workers(t, s)); n != 0 {
		t.Fatalf("%d agents before the owner allowed it", n)
	}
	if _, err := s.Agents.Decide(agent.DecideRequest{IdempotencyKey: "deny", WorkspaceID: ws, AgentID: c.ID, CallID: callID, Allow: false}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the chat to take the denial", func() bool { return strings.Contains(lastReply(t, s, c), "could not start") })
	if n := len(workers(t, s)); n != 0 {
		t.Fatalf("%d agents after a denial", n)
	}
}

// The chat has no file or shell tools; the MCP tools and ask_user are there.
func TestSupervisorHasOnlyItsTools(t *testing.T) {
	tools := supervisor.NewTools(open(t).MCPEndpoint.Local())
	have := map[string]bool{}
	for _, spec := range tools.Specs(ws) {
		have[spec.Name] = true
	}
	for _, name := range []string{"list_agents", "create_agent", "answer_question", "wait_for_events"} {
		if !have[name] {
			t.Errorf("missing %s", name)
		}
	}
	for _, name := range []string{"bash", "write_file", "read_file"} {
		if have[name] || tools.Owns(name) {
			t.Errorf("has %s", name)
		}
	}
	if supervisor.Effect("list_agents") != "read" || supervisor.Effect("create_agent") != "write" || supervisor.Effect("answer_question") != "write" {
		t.Error("effects")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestScheduledPromptWakesSupervisor(t *testing.T) {
	s := open(t)
	c := chat(t, s, "auto")
	job, err := s.Schedules.Create(ws, c.ID, "* * * * *", "What are the agents doing?", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Schedules.Tick(job.NextFire); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "scheduled reply", func() bool { return lastReply(t, s, c) != "" })
	msgs, _ := store(s).Messages(ws, c.ID)
	scheduled := 0
	for _, m := range msgs {
		if m.From == agent.FromSchedule {
			scheduled++
		}
		if m.From == agent.FromOwner {
			t.Fatal("schedule impersonated owner")
		}
	}
	if scheduled != 1 {
		t.Fatalf("scheduled messages: %d", scheduled)
	}
}
