package limit

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/timer"
	"github.com/devark28/xhaos/app/usage"
)

// 2026-12-20 is a Sunday; the week resets on Tuesday 22nd at 05:00 UTC.
var (
	t0     = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	weekly = time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	fiveH  = t0.Add(3 * time.Hour)
)

type rig struct {
	s      *Service
	timers *timer.Service
	mu     sync.Mutex
	events []hook.Event
	now    time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := sqlitedb.Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := timer.Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	r := &rig{now: t0, timers: timer.NewService(db)}
	r.timers.SetClock(func() time.Time { return r.now })
	r.s = New(db, r.timers, func(ev hook.Event) { r.mu.Lock(); r.events = append(r.events, ev); r.mu.Unlock() })
	r.s.Now = func() time.Time { return r.now }
	r.s.Name = func(ws, id string) string { return "" }
	return r
}

func (r *rig) kinds() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, ev := range r.events {
		out = append(out, ev.Kind)
	}
	return out
}

func (r *rig) take(kind string) []hook.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out, rest []hook.Event
	for _, ev := range r.events {
		if ev.Kind == kind {
			out = append(out, ev)
		} else {
			rest = append(rest, ev)
		}
	}
	r.events = rest
	return out
}

func f(v float64) *float64 { return &v }

func call(res llm.Result, err error) usage.Call {
	return usage.Call{WorkspaceID: "ws", AgentID: 7, Provider: "p1", Kind: "claude-cli", Model: "claude-opus-5-5", Purpose: usage.Turn, Result: res, Err: err}
}

func windows(five, week float64) *llm.Limits {
	return &llm.Limits{Source: "rate_limit_event", Status: llm.StatusAllowed, Windows: []llm.Window{
		{Name: llm.WindowFiveHour, Utilization: f(five), ResetsAt: fiveH, Status: llm.StatusAllowed},
		{Name: llm.WindowSevenDay, Utilization: f(week), ResetsAt: weekly, Status: llm.StatusAllowed},
	}}
}

func TestEveryCallRaisesUsageWithTokensAndCost(t *testing.T) {
	r := newRig(t)
	c := call(llm.Result{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 3}, nil)
	c.Kind, c.Model = "openai", "deepseek-chat"
	c.Cost, c.CostSource = f(0.0042), "yours"
	r.s.Observe(c)
	evs := r.take(hook.ProviderUsage)
	if len(evs) != 1 {
		t.Fatalf("events %v", r.kinds())
	}
	d := evs[0].Data
	if evs[0].AgentID != 7 || d["provider"] != "p1" || d["model"] != "deepseek-chat" || fmt.Sprint(d["inputTokens"], d["outputTokens"], d["cacheReadTokens"]) != "10 5 3" || d["cost"] != 0.0042 || d["costSource"] != "yours" {
		t.Fatalf("usage event %+v", evs[0])
	}
}

func TestWarningOncePerWindowThenAgainAfterReset(t *testing.T) {
	r := newRig(t)
	r.s.Observe(call(llm.Result{Limits: windows(0.14, 0.08)}, nil))
	if k := r.kinds(); len(k) != 1 || k[0] != hook.ProviderUsage {
		t.Fatalf("below the threshold only usage: %v", k)
	}
	r.take(hook.ProviderUsage)

	r.s.Observe(call(llm.Result{Limits: windows(0.83, 0.08)}, nil))
	r.s.Observe(call(llm.Result{Limits: windows(0.91, 0.09)}, nil))
	warns := r.take(hook.ProviderLimitWarning)
	if len(warns) != 1 || warns[0].Data["window"] != llm.WindowFiveHour || warns[0].Data["utilization"] != 0.83 {
		t.Fatalf("warnings %+v", warns)
	}

	// The window resets and fills up again: a new warning.
	r.now = fiveH.Add(time.Minute)
	l := windows(0.85, 0.1)
	l.Windows[0].ResetsAt = fiveH.Add(5 * time.Hour)
	r.s.Observe(call(llm.Result{Limits: l}, nil))
	if n := len(r.take(hook.ProviderLimitWarning)); n != 1 {
		t.Fatalf("want a new warning after the reset, got %d", n)
	}
}

func TestAllowedWarningStatusWarnsBelowTheThreshold(t *testing.T) {
	r := newRig(t)
	l := windows(0.5, 0.1)
	l.Windows[0].Status = llm.StatusWarning
	r.s.Observe(call(llm.Result{Limits: l}, nil))
	if n := len(r.take(hook.ProviderLimitWarning)); n != 1 {
		t.Fatalf("allowed_warning must warn, got %d (%v)", n, r.kinds())
	}
}

func TestWarnThresholdIsTheOwners(t *testing.T) {
	r := newRig(t)
	if _, err := r.s.SetSettings(Settings{WorkspaceID: "ws", WarnAt: 0.5}); err != nil {
		t.Fatal(err)
	}
	r.s.Observe(call(llm.Result{Limits: windows(0.55, 0.1)}, nil))
	if n := len(r.take(hook.ProviderLimitWarning)); n != 1 {
		t.Fatalf("warnings %d", n)
	}
	if _, err := r.s.SetSettings(Settings{WorkspaceID: "ws", WarnAt: 2}); err == nil {
		t.Fatal("a threshold above 99% must be refused")
	}
}

func TestRefusedCallRaisesReachedOnceBlocksAndSchedulesReset(t *testing.T) {
	r := newRig(t)
	le := &llm.LimitError{Window: llm.WindowSevenDay, ResetsAt: weekly}
	r.s.Observe(call(llm.Result{}, le))
	r.s.Observe(call(llm.Result{}, le)) // a second refusal says nothing new
	evs := r.take(hook.ProviderLimitReached)
	if len(evs) != 1 {
		t.Fatalf("limit_reached %d times", len(evs))
	}
	msg, _ := evs[0].Data["message"].(string)
	if msg != "Claude subscription weekly limit reached, resets Tue 05:00 UTC. Send a message after that to continue, or choose another model." {
		t.Fatalf("message %q", msg)
	}
	if b := r.s.Check("ws", "p1", "claude-opus-5-5"); b == nil || !b.ResetsAt.Equal(weekly) {
		t.Fatalf("Check = %+v", b)
	}
	if got, ok := r.s.Blocked("ws", "p1", "claude-cli", "claude-opus-5-5"); !ok || !strings.HasPrefix(got, "Claude subscription weekly limit reached, resets Tue 05:00") {
		t.Fatalf("Blocked = %q %v", got, ok)
	}
	if r.s.Check("ws", "other", "claude-opus-5-5") != nil || r.s.Check("ws2", "p1", "m") != nil {
		t.Fatal("another provider or workspace must not be blocked")
	}

	// The timer fires at the reset: limit_reset once, and the block is gone.
	if n, _ := r.timers.Fire(weekly.Add(-time.Second)); n != 0 {
		t.Fatal("not due yet")
	}
	r.now = weekly
	if n, err := r.timers.Fire(weekly); err != nil || n != 1 {
		t.Fatalf("fired %d, %v", n, err)
	}
	resets := r.take(hook.ProviderLimitReset)
	if len(resets) != 1 || resets[0].Data["window"] != llm.WindowSevenDay || resets[0].Data["provider"] != "p1" {
		t.Fatalf("resets %+v", resets)
	}
	if r.s.Check("ws", "p1", "claude-opus-5-5") != nil {
		t.Fatal("still blocked after the reset")
	}
	r.s.fireReset("ws", resetPayload{Provider: "p1", Window: llm.WindowSevenDay, ResetsAt: weekly.Unix()}) // a repeat
	if n := len(r.take(hook.ProviderLimitReset)); n != 0 {
		t.Fatalf("limit_reset raised again: %d", n)
	}
}

func TestRejectedWindowInAnAllowedCallBlocksToo(t *testing.T) {
	r := newRig(t)
	l := windows(1, 0.3)
	l.Status = llm.StatusRejected
	l.Windows[0].Status = llm.StatusRejected
	r.s.Observe(call(llm.Result{Limits: l}, nil))
	if n := len(r.take(hook.ProviderLimitReached)); n != 1 {
		t.Fatalf("reached %d", n)
	}
	if b := r.s.Check("ws", "p1", "claude-opus-5-5"); b == nil || b.Window != llm.WindowFiveHour {
		t.Fatalf("Check = %+v", b)
	}
	// A call that goes through afterwards (the window rolled) lifts the block.
	r.now = fiveH.Add(time.Second)
	r.s.Observe(call(llm.Result{Limits: windows(0.01, 0.3)}, nil))
	if r.s.Check("ws", "p1", "claude-opus-5-5") != nil {
		t.Fatal("block kept after a call went through")
	}
}

func TestModelFamilyWindowBlocksOnlyThatFamily(t *testing.T) {
	r := newRig(t)
	r.s.Observe(call(llm.Result{}, &llm.LimitError{Window: "seven_day_opus", ResetsAt: weekly}))
	if r.s.Check("ws", "p1", "claude-opus-5-5") == nil {
		t.Fatal("opus must be blocked")
	}
	if r.s.Check("ws", "p1", "claude-sonnet-5-5") != nil {
		t.Fatal("sonnet must not be blocked by the opus window")
	}
}

func TestOutOfCreditIsReportedButNotHeldBack(t *testing.T) {
	r := newRig(t)
	c := call(llm.Result{}, &llm.LimitError{Credit: true, Detail: "Insufficient Balance"})
	c.Kind = "openai"
	r.s.Observe(c)
	evs := r.take(hook.ProviderLimitReached)
	if len(evs) != 1 || evs[0].Data["credit"] != true || !strings.Contains(evs[0].Data["message"].(string), "out of credit") {
		t.Fatalf("events %+v", evs)
	}
	if r.s.Check("ws", "p1", "m") != nil {
		t.Fatal("with no reset time nothing says when to try again: the next call finds out")
	}
}

func TestStatesDropWindowsThatHaveReset(t *testing.T) {
	r := newRig(t)
	// The name lookup reads the database, which has one connection: States must not hold it.
	r.s.Name = func(ws, id string) string {
		var n int
		_ = r.s.db.QueryRow(`SELECT COUNT(*) FROM provider_limits`).Scan(&n)
		return "Claude Code"
	}
	r.s.Observe(call(llm.Result{Limits: windows(0.14, 0.08)}, nil))
	st, err := r.s.States("ws")
	if err != nil || len(st) != 1 || len(st[0].Windows) != 2 || st[0].Name != "Claude Code" {
		t.Fatalf("states %+v %v", st, err)
	}
	r.now = fiveH.Add(time.Minute)
	st, _ = r.s.States("ws")
	if len(st[0].Windows) != 1 || st[0].Windows[0].Name != llm.WindowSevenDay {
		t.Fatalf("the 5-hour window is stale: %+v", st[0].Windows)
	}
	if other, _ := r.s.States("ws2"); len(other) != 0 {
		t.Fatal("another workspace sees this state")
	}
}

func TestMessagesNameTheOwnerSWords(t *testing.T) {
	now := t0
	for _, c := range []struct {
		kind, name string
		le         llm.LimitError
		want       string
	}{
		{"claude-cli", "", llm.LimitError{Window: llm.WindowFiveHour, ResetsAt: fiveH}, "Claude subscription 5-hour limit reached, resets Sun 15:00 UTC."},
		{"codex-cli", "", llm.LimitError{Window: llm.WindowSevenDay, ResetsAt: weekly}, "ChatGPT (Codex) plan weekly limit reached, resets Tue 05:00 UTC."},
		{"openai", "DeepSeek", llm.LimitError{Credit: true}, "DeepSeek is out of credit."},
		{"openai", "OpenRouter", llm.LimitError{Window: llm.WindowRequests}, "OpenRouter request-rate usage limit reached. It did not say when it resets"},
	} {
		if got := Message(c.kind, c.name, &c.le, now); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, want prefix %q", c.kind, got, c.want)
		}
	}
}

// A call that began before the limit was recorded (a title still in flight
// when the turn was refused) succeeds afterwards: that does not lift the
// block. A call that began after it does.
func TestSuccessOfACallStartedBeforeTheBlockDoesNotLiftIt(t *testing.T) {
	r := newRig(t)
	began := r.now
	r.now = r.now.Add(time.Second)
	r.s.Observe(call(llm.Result{}, &llm.LimitError{Window: llm.WindowSevenDay, ResetsAt: weekly}))

	r.now = r.now.Add(time.Second)
	late := call(llm.Result{InputTokens: 5, OutputTokens: 5}, nil)
	late.Started = began
	r.s.Observe(late)
	if r.s.Check("ws", "p1", "claude-opus-5-5") == nil {
		t.Fatal("a call that began before the block lifted it")
	}

	late.Started = r.now
	r.now = r.now.Add(time.Second)
	r.s.Observe(late)
	if r.s.Check("ws", "p1", "claude-opus-5-5") != nil {
		t.Fatal("a call that began after the block did not lift it")
	}
}
