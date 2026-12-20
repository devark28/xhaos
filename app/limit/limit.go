// Package limit keeps what each provider has said about its limits, turns it
// into events, and answers "may this provider be called now?".
//
// # Where the facts come from
//
// Only from what ordinary model calls already return; nothing here calls a
// provider to read usage. Each adapter attaches what its call told it to
// llm.Result.Limits (claude-cli: the rate_limit_event lines; codex-cli: the
// account/rateLimits/updated notifications; anthropic and openai-compatible:
// the rate-limit response headers) or fails with an llm.LimitError when the
// provider refused the call because a limit is used up. The usage recorder
// hands every call to Service.Observe.
//
// # What it does with them
//
//   - provider.usage        every call (tokens and cost)
//   - provider.limit_warning a window crossed the warning threshold (80% unless
//     set otherwise in Settings), or the provider said allowed_warning; once
//     per window per reset
//   - provider.limit_reached a call was refused for a used-up limit or empty balance
//   - provider.limit_reset   a timer at the window's resetsAt (package timer,
//     so it survives a restart and fires late after a downtime)
//
// # The hook point
//
// Check(workspace, provider, model) says whether a limit blocks that
// provider's model right now, and until when. The runner asks it before each
// call and stops the agent with Message when it answers yes; the guardrail
// that switches models (#213) asks the same to pick a model that is free.
package limit

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/sqlitedb"
	"github.com/devark28/xhaos/app/timer"
	"github.com/devark28/xhaos/app/usage"
)

// TimerKind is the timer kind that fires provider.limit_reset.
const TimerKind = "provider.limit_reset"

// DefaultWarnAt is the used share of a window that raises a warning.
const DefaultWarnAt = 0.8

const schema = `
CREATE TABLE IF NOT EXISTS provider_limits (
	workspace_id TEXT NOT NULL,
	provider     TEXT NOT NULL, -- provider config ID
	state        TEXT NOT NULL, -- State as JSON
	updated_at   TEXT NOT NULL,
	PRIMARY KEY (workspace_id, provider)
);
CREATE TABLE IF NOT EXISTS limit_settings (
	workspace_id TEXT PRIMARY KEY,
	warn_at      REAL NOT NULL
);`

func Migrate(db *sql.DB) error { _, err := db.Exec(schema); return err }

// Block says a provider cannot be used until ResetsAt (or, for Credit, until
// the owner adds credit).
type Block struct {
	Window   string    `json:"window"`
	Credit   bool      `json:"credit,omitempty"`
	ResetsAt time.Time `json:"resetsAt,omitzero"`
	Message  string    `json:"message"`
	At       time.Time `json:"at"`
}

// State is the latest known limit state of one provider config.
type State struct {
	Provider string `json:"provider"`
	Kind     string `json:"kind"`
	Name     string `json:"name,omitempty"`
	// Status is allowed, allowed_warning or rejected as the provider last said.
	Status  string       `json:"status,omitempty"`
	Windows []llm.Window `json:"windows"`
	Credits *llm.Credits `json:"credits,omitempty"`
	Plan    string       `json:"plan,omitempty"`
	Source  string       `json:"source,omitempty"`
	Updated time.Time    `json:"updated"`
	Block   *Block       `json:"block,omitempty"`
	// Notified remembers which warnings and resets were already raised.
	Notified map[string]string `json:"-"`
}

// stored is State with its private memory, as kept in the database.
type stored struct {
	State
	Notified map[string]string `json:"notified,omitempty"`
}

// Settings are the owner's limit settings for a workspace.
type Settings struct {
	WorkspaceID string `json:"workspaceId"`
	// WarnAt is the used share (0.05 to 0.99) of a window that raises provider.limit_warning.
	WarnAt float64 `json:"warnAt"`
}

// Service keeps limit state and raises the events.
type Service struct {
	db     *sql.DB
	timers *timer.Service
	emit   func(hook.Event)
	// Now is the clock (tests).
	Now func() time.Time
	// Name gives a provider config's display name; optional.
	Name func(workspaceID, providerID string) string

	mu sync.Mutex
}

// New returns a service. emit receives the provider.* events (hook.Engine.Emit);
// timers fires provider.limit_reset (nil: no reset events).
func New(db *sql.DB, timers *timer.Service, emit func(hook.Event)) *Service {
	s := &Service{db: db, timers: timers, emit: emit, Now: time.Now}
	if timers != nil {
		timers.Handle(TimerKind, func(t timer.Timer) {
			var p resetPayload
			if json.Unmarshal(t.Payload, &p) == nil {
				s.fireReset(t.WorkspaceID, p)
			}
		})
	}
	return s
}

type resetPayload struct {
	Provider string `json:"provider"`
	Window   string `json:"window"`
	ResetsAt int64  `json:"resetsAt"`
}

func timerKey(ws, provider, window string) string { return ws + "/" + provider + "/" + window }

// ---- settings ---------------------------------------------------------------

// Settings returns the workspace's limit settings.
func (s *Service) Settings(workspaceID string) (Settings, error) {
	return s.settings(workspaceID), nil
}

func (s *Service) settings(ws string) Settings {
	out := Settings{WorkspaceID: ws, WarnAt: DefaultWarnAt}
	var v float64
	if s.db.QueryRow(`SELECT warn_at FROM limit_settings WHERE workspace_id = ?`, ws).Scan(&v) == nil && v > 0 {
		out.WarnAt = v
	}
	return out
}

// SetSettings changes the warning threshold.
func (s *Service) SetSettings(req Settings) (Settings, error) {
	if req.WorkspaceID == "" || req.WarnAt < 0.05 || req.WarnAt > 0.99 {
		return Settings{}, fmt.Errorf("%w: the warning threshold is between 5%% and 99%%", apperr.Invalid)
	}
	_, err := s.db.Exec(`INSERT INTO limit_settings (workspace_id, warn_at) VALUES (?, ?)
		ON CONFLICT (workspace_id) DO UPDATE SET warn_at = excluded.warn_at`, req.WorkspaceID, req.WarnAt)
	if err != nil {
		return Settings{}, err
	}
	return req, nil
}

// ---- reading ----------------------------------------------------------------

func (s *Service) load(ws, provider string) (stored, bool) {
	var raw string
	if err := s.db.QueryRow(`SELECT state FROM provider_limits WHERE workspace_id = ? AND provider = ?`, ws, provider).Scan(&raw); err != nil {
		return stored{}, false
	}
	var st stored
	if json.Unmarshal([]byte(raw), &st) != nil {
		return stored{}, false
	}
	return st, true
}

func (s *Service) save(ws string, st stored) {
	raw, _ := json.Marshal(st)
	if _, err := s.db.Exec(`INSERT INTO provider_limits (workspace_id, provider, state, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (workspace_id, provider) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`,
		ws, st.Provider, string(raw), sqlitedb.Stamp(s.Now())); err != nil {
		slog.Warn("limit: save state", "provider", st.Provider, "err", err)
	}
}

// fresh drops what time has made stale: windows whose reset passed (their
// utilization is no longer true) and a block that has ended.
func fresh(st State, now time.Time) State {
	var keep []llm.Window
	for _, w := range st.Windows {
		if !w.ResetsAt.IsZero() && !w.ResetsAt.After(now) {
			continue
		}
		keep = append(keep, w)
	}
	st.Windows = keep
	if st.Windows == nil {
		st.Windows = []llm.Window{}
	}
	if b := st.Block; b != nil && !b.Credit && !b.ResetsAt.IsZero() && !b.ResetsAt.After(now) {
		st.Block = nil
	}
	return st
}

// States lists the limit state of every provider of the workspace that has
// reported anything, newest first.
func (s *Service) States(workspaceID string) ([]State, error) {
	rows, err := s.db.Query(`SELECT state FROM provider_limits WHERE workspace_id = ? ORDER BY updated_at DESC`, workspaceID)
	if err != nil {
		return nil, err
	}
	out := []State{}
	now := s.Now()
	for rows.Next() {
		var raw string
		var st stored
		if rows.Scan(&raw) != nil || json.Unmarshal([]byte(raw), &st) != nil {
			continue
		}
		out = append(out, fresh(st.State, now))
	}
	err = rows.Err()
	rows.Close() // the names below read the database too, and it has one connection
	if err != nil {
		return nil, err
	}
	if s.Name != nil {
		for i := range out {
			out[i].Name = s.Name(workspaceID, out[i].Provider)
		}
	}
	return out, nil
}

// Check says whether a limit blocks provider's model right now: it returns
// the Block, or nil when the call may go ahead. It is the hook point for the
// guardrail that switches models. It knows only what earlier calls told it:
// a provider that never reported a limit is never blocked here, and a block
// without a known reset (or an empty balance) is not held back, because
// nothing says when to try again; the next call finds out.
//
// A window named for a model family ("seven_day_opus") blocks only models
// whose name contains that family.
func (s *Service) Check(workspaceID, provider, model string) *Block {
	if s == nil {
		return nil
	}
	st, ok := s.load(workspaceID, provider)
	if !ok {
		return nil
	}
	now := s.Now()
	b := st.Block
	if b == nil || b.Credit || b.ResetsAt.IsZero() || !b.ResetsAt.After(now) {
		return nil
	}
	if !windowAppliesTo(b.Window, model) {
		return nil
	}
	cp := *b
	return &cp
}

// windowAppliesTo: a window with a model family in its name ("seven_day_opus")
// limits only that family; every other window limits the whole provider.
func windowAppliesTo(window, model string) bool {
	for _, family := range []string{"opus", "sonnet", "haiku", "fable", "mythos"} {
		if strings.HasSuffix(window, "_"+family) {
			return strings.Contains(strings.ToLower(model), family)
		}
	}
	return true
}

// ---- observing --------------------------------------------------------------

// Observe is told of every model call (see usage.Recorder.Observer).
func (s *Service) Observe(c usage.Call) {
	if s == nil {
		return
	}
	now := s.Now()
	if c.Err == nil || c.Result.InputTokens+c.Result.OutputTokens > 0 {
		s.emitUsage(c, now)
	}
	le, refused := llm.AsLimit(c.Err)
	lim := c.Result.Limits
	if refused && le.Limits != nil {
		lim = le.Limits
	}
	if lim == nil && !refused {
		s.mu.Lock()
		s.clearBlockOnSuccess(c)
		s.mu.Unlock()
		return
	}
	var events []hook.Event
	s.mu.Lock()
	events = s.update(c, lim, le, now)
	s.mu.Unlock()
	for _, ev := range events {
		s.emit(ev)
	}
}

// beganBefore reports whether the call started before b was recorded: such a
// call (a title still in flight when the turn hit the limit) is no proof the
// limit is gone, so its success does not lift the block.
func beganBefore(c usage.Call, b *Block) bool {
	return !c.Started.IsZero() && c.Started.Before(b.At)
}

func (s *Service) clearBlockOnSuccess(c usage.Call) {
	if c.Err != nil {
		return
	}
	st, ok := s.load(c.WorkspaceID, c.Provider)
	if !ok || st.Block == nil || beganBefore(c, st.Block) {
		return
	}
	st.Block = nil
	s.save(c.WorkspaceID, st)
}

func (s *Service) name(c usage.Call) string {
	if c.ProviderName != "" {
		return c.ProviderName
	}
	if s.Name != nil {
		return s.Name(c.WorkspaceID, c.Provider)
	}
	return ""
}

func (s *Service) event(kind string, c usage.Call, now time.Time, data map[string]any) hook.Event {
	data["provider"], data["kind"] = c.Provider, c.Kind
	if n := s.name(c); n != "" {
		data["providerName"] = n
	}
	return hook.Event{Kind: kind, At: now, WorkspaceID: c.WorkspaceID, AgentID: c.AgentID, Data: data}
}

func (s *Service) emitUsage(c usage.Call, now time.Time) {
	if s.emit == nil {
		return
	}
	data := map[string]any{
		"model": c.Model, "purpose": c.Purpose, "ok": c.Err == nil,
		"inputTokens": c.Result.InputTokens, "cacheReadTokens": c.Result.CacheReadTokens,
		"cacheWriteTokens": c.Result.CacheWriteTokens, "outputTokens": c.Result.OutputTokens,
	}
	if c.Cost != nil {
		data["cost"], data["costSource"] = *c.Cost, c.CostSource
	}
	s.emit(s.event(hook.ProviderUsage, c, now, data))
}

// update merges what a call reported into the state and returns the events
// to raise (outside the lock). The caller holds s.mu.
func (s *Service) update(c usage.Call, lim *llm.Limits, le *llm.LimitError, now time.Time) []hook.Event {
	ws := c.WorkspaceID
	st, ok := s.load(ws, c.Provider)
	if !ok {
		st = stored{State: State{Provider: c.Provider, Kind: c.Kind}}
	}
	st.Kind = c.Kind
	if st.Notified == nil {
		st.Notified = map[string]string{}
	}
	var events []hook.Event
	var reported []llm.Window
	if lim != nil {
		if lim.Status != "" {
			st.Status = lim.Status
		}
		if lim.Plan != "" {
			st.Plan = lim.Plan
		}
		if lim.Credits != nil {
			st.Credits = lim.Credits
		}
		st.Source, st.Updated = lim.Source, now
		for _, w := range lim.Windows {
			replaced := false
			for i := range st.Windows {
				if st.Windows[i].Name == w.Name {
					st.Windows[i], replaced = w, true
				}
			}
			if !replaced {
				st.Windows = append(st.Windows, w)
			}
			reported = append(reported, w)
		}
	}
	warnAt := s.settings(ws).WarnAt
	blocked := false // a reported window is itself at its limit
	for _, w := range reported {
		used := w.Utilization != nil && *w.Utilization >= 1
		if w.Status == llm.StatusRejected || used {
			// A window at its limit blocks the provider until it resets.
			if le == nil && !w.ResetsAt.IsZero() && w.ResetsAt.After(now) {
				ev := s.reach(&st, c, &llm.LimitError{Window: w.Name, ResetsAt: w.ResetsAt, Limits: lim}, now)
				events = append(events, ev...)
				blocked = true
			}
			continue
		}
		warn := w.Status == llm.StatusWarning || (w.Utilization != nil && *w.Utilization >= warnAt)
		token := fmt.Sprint(w.ResetsAt.Unix())
		if warn && st.Notified["warn:"+w.Name] != token {
			st.Notified["warn:"+w.Name] = token
			data := map[string]any{"window": w.Name, "status": w.Status, "threshold": warnAt}
			if w.Utilization != nil {
				data["utilization"] = *w.Utilization
			}
			if !w.ResetsAt.IsZero() {
				data["resetsAt"] = w.ResetsAt
			}
			events = append(events, s.event(hook.ProviderLimitWarning, c, now, data))
		}
	}
	if le != nil {
		events = append(events, s.reach(&st, c, le, now)...)
	} else if c.Err == nil && !blocked && st.Block != nil && !beganBefore(c, st.Block) {
		st.Block = nil // a call went through: nothing blocks it now
	}
	s.save(ws, st)
	return events
}

// reach records a block and returns provider.limit_reached when it is new.
func (s *Service) reach(st *stored, c usage.Call, le *llm.LimitError, now time.Time) []hook.Event {
	window := le.Window
	if window == "" && le.Credit {
		window = llm.WindowCredits
	}
	msg := Message(c.Kind, s.name(c), le, now)
	nb := &Block{Window: window, Credit: le.Credit, ResetsAt: le.ResetsAt, Message: msg, At: now}
	old := st.Block
	st.Block = nb
	if old != nil && old.Window == nb.Window && old.Credit == nb.Credit && old.ResetsAt.Equal(nb.ResetsAt) {
		nb.At = old.At
		return nil // already known: not raised again for every refused call
	}
	if s.timers != nil && !le.ResetsAt.IsZero() && le.ResetsAt.After(now) {
		p, _ := json.Marshal(resetPayload{Provider: c.Provider, Window: window, ResetsAt: le.ResetsAt.Unix()})
		if err := s.timers.Schedule(timer.Timer{WorkspaceID: c.WorkspaceID, Kind: TimerKind, Key: timerKey(c.WorkspaceID, c.Provider, window), Due: le.ResetsAt, Payload: p}); err != nil {
			slog.Warn("limit: schedule reset", "provider", c.Provider, "err", err)
		}
	}
	data := map[string]any{"window": window, "credit": le.Credit, "message": msg}
	if !le.ResetsAt.IsZero() {
		data["resetsAt"] = le.ResetsAt
	}
	return []hook.Event{s.event(hook.ProviderLimitReached, c, now, data)}
}

// fireReset runs when a window's reset time has come. It is safe to run twice.
func (s *Service) fireReset(ws string, p resetPayload) {
	now := s.Now()
	s.mu.Lock()
	st, ok := s.load(ws, p.Provider)
	token := fmt.Sprint(p.ResetsAt)
	if ok {
		if st.Notified == nil {
			st.Notified = map[string]string{}
		}
		if st.Notified["reset:"+p.Window] == token {
			s.mu.Unlock()
			return // a repeat of a timer that already ran
		}
		st.Notified["reset:"+p.Window] = token
		delete(st.Notified, "warn:"+p.Window)
		if st.Block != nil && st.Block.Window == p.Window {
			st.Block = nil
		}
		var keep []llm.Window
		for _, w := range st.Windows {
			if w.Name != p.Window {
				keep = append(keep, w)
			}
		}
		st.Windows = keep
		s.save(ws, st)
	}
	s.mu.Unlock()
	if s.emit == nil {
		return
	}
	kind := ""
	if ok {
		kind = st.Kind
	}
	s.emit(hook.Event{Kind: hook.ProviderLimitReset, At: now, WorkspaceID: ws, Data: map[string]any{
		"provider": p.Provider, "kind": kind, "window": p.Window, "resetsAt": time.Unix(p.ResetsAt, 0).UTC()}})
}

// ---- words ------------------------------------------------------------------

// Who names what a limit belongs to, for a message.
func Who(kind, name string) string {
	switch kind {
	case "claude-cli":
		return "Claude subscription"
	case "codex-cli":
		return "ChatGPT (Codex) plan"
	case "anthropic":
		if name == "" {
			return "Anthropic API"
		}
	}
	if name != "" {
		return name
	}
	return "The provider"
}

// WindowLabel names a window for the owner.
func WindowLabel(w string) string {
	switch w {
	case llm.WindowFiveHour:
		return "5-hour"
	case llm.WindowSevenDay:
		return "weekly"
	case llm.WindowRequests:
		return "request-rate"
	case llm.WindowTokens:
		return "token-rate"
	case "":
		return ""
	}
	if f, ok := strings.CutPrefix(w, "seven_day_"); ok {
		return "weekly " + strings.ReplaceAll(f, "_", " ")
	}
	return strings.ReplaceAll(w, "_", " ")
}

// ResetText says a reset time the way the owner reads it: "Tue 05:00 UTC", or
// with the date when it is a week or more away.
func ResetText(t, now time.Time) string {
	t = t.In(now.Location())
	layout := "Mon 15:04 MST"
	if t.Sub(now) > 6*24*time.Hour {
		layout = "Mon 2 Jan 15:04 MST"
	}
	return t.Format(layout)
}

// Message is what an agent on a limited provider says when it stops.
func Message(kind, name string, le *llm.LimitError, now time.Time) string {
	who := Who(kind, name)
	if le.Credit {
		return fmt.Sprintf("%s is out of credit. Add credit with the provider, then send a message to continue.", who)
	}
	label := WindowLabel(le.Window)
	if label != "" {
		label += " "
	}
	if le.ResetsAt.IsZero() {
		return fmt.Sprintf("%s %susage limit reached. It did not say when it resets: send a message to try again later, or choose another model.", who, label)
	}
	return fmt.Sprintf("%s %slimit reached, resets %s. Send a message after that to continue, or choose another model.", who, label, ResetText(le.ResetsAt, now))
}

// BlockMessage is Message for a block already on record (the call is not made).
func BlockMessage(kind, name string, b *Block, now time.Time) string {
	return Message(kind, name, &llm.LimitError{Window: b.Window, Credit: b.Credit, ResetsAt: b.ResetsAt}, now)
}

// Blocked implements run.LimitGate: the words to stop an agent with when
// provider's model is out of limit until a known time.
func (s *Service) Blocked(ws, provider, kind, model string) (string, bool) {
	b := s.Check(ws, provider, model)
	if b == nil {
		return "", false
	}
	return BlockMessage(kind, s.nameOf(ws, provider), b, s.Now()), true
}

// Stopped implements run.LimitGate: the words for a call the provider refused.
func (s *Service) Stopped(ws, provider, kind string, le *llm.LimitError) string {
	return Message(kind, s.nameOf(ws, provider), le, s.Now())
}

func (s *Service) nameOf(ws, provider string) string {
	if s.Name != nil {
		return s.Name(ws, provider)
	}
	return ""
}

// Owner is what the page may call: the limit state and its settings.
// (The full Service has methods only the server may use, such as Observe.)
type Owner struct{ s *Service }

// Owner is the page's view of the service.
func (s *Service) Owner() *Owner { return &Owner{s} }

// States lists the limit state of each provider that has reported one.
func (o *Owner) States(workspaceID string) ([]State, error) { return o.s.States(workspaceID) }

// Settings returns the warning threshold.
func (o *Owner) Settings(workspaceID string) (Settings, error) { return o.s.Settings(workspaceID) }

// SetSettings changes the warning threshold.
func (o *Owner) SetSettings(req Settings) (Settings, error) { return o.s.SetSettings(req) }
