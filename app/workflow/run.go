package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/hook"
	"github.com/devark28/xhaos/app/policy"
)

// ParseDuration reads 30s, 5m, 2h, 1d and joins of them (1h30m).
func ParseDuration(s string) (time.Duration, error) {
	if !durationPattern.MatchString(s) {
		return 0, fmt.Errorf("%q is not a duration such as 30m", s)
	}
	var total time.Duration
	n := ""
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n += string(r)
			continue
		}
		v, _ := strconv.Atoi(n)
		n = ""
		unit := map[rune]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour}[r]
		total += time.Duration(v) * unit
	}
	return total, nil
}

// launch hands a run to its own goroutine.
func (e *Engine) launch(run Run) {
	e.mu.Lock()
	e.busy++
	e.runs.Add(1)
	ctx, cancel := context.WithCancel(e.ctx)
	e.active[run.ID] = &activeRun{cancel: cancel}
	e.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			e.mu.Lock()
			delete(e.active, run.ID)
			e.mu.Unlock()
			e.done()
			e.runs.Done()
		}()
		e.execute(ctx, run)
	}()
}

// executor walks one run.
type executor struct {
	e     *Engine
	run   Run
	w     *Workflow
	edges *Edges
	// outputs: action → what its newest visit produced (actions.<id>.…).
	outputs map[string]map[string]any
	// last: action → its newest step (newest visit, newest attempt).
	last map[string]Step
	// visits: action → how many times it was entered; state: how its newest
	// visit ended (done, skipped, failed and carried on), "" while it is open.
	visits map[string]int
	state  map[string]string
	// consumed: action → for each thing before it, the visit of it that this
	// action last followed. A loop is new work when a visit is higher.
	consumed map[string]map[string]int
	// pending: actions a restart left open, to resume first.
	pending []string
	count   int           // action visits run, loops included
	stop    func() string // why the run was stopped from outside ("" if not)
	slot    bool          // holds one of the engine's run slots
}

func newExecutor(e *Engine, run Run, w *Workflow) *executor {
	return &executor{e: e, run: run, w: w, edges: w.Edges(), outputs: map[string]map[string]any{}, last: map[string]Step{},
		visits: map[string]int{}, state: map[string]string{}, consumed: map[string]map[string]int{}}
}

// end is how a run ended early, with the sentence that says why.
type end struct{ status, because, action string }

// errStopped is what a wait returns when the run was stopped, ran out of
// time, or the engine is shutting down while it waited.
var errStopped = errors.New("stopped")

func (x *executor) env(extra map[string]any) map[string]any {
	visits := map[string]any{}
	for a, n := range x.visits {
		visits[a] = n
	}
	run := map[string]any{"id": x.run.ID, "started_by": x.run.Info.StartedBy, "visits": visits, "stopped_because": x.run.Info.StoppedBecause, "started_at": x.run.StartedAt}
	event := map[string]any{}
	if x.run.Info.Cause != nil && x.run.Info.Cause.View != nil {
		event = x.run.Info.Cause.View
	}
	actions := map[string]any{}
	for k, v := range x.outputs {
		actions[k] = v
	}
	roots := map[string]any{"event": event, "actions": actions, "vars": x.w.Vars, "run": run}
	for k, v := range extra {
		roots[k] = v
	}
	return roots
}

func (e *Engine) execute(ctx context.Context, run Run) {
	text, err := textOf(e.db, run.TextHash)
	if err != nil {
		e.finish(run, end{RunFailed, "the workflow's text is gone: " + err.Error(), ""}, nil)
		return
	}
	w := e.workflowOf(run.TextHash, text)
	if w == nil {
		e.finish(run, end{RunFailed, "the workflow's text no longer passes the checker", ""}, nil)
		return
	}
	// One slot of MaxActiveRuns: runs beyond them wait here, started. A run
	// gives its slot back while it waits.
	select {
	case e.slots <- struct{}{}:
	case <-ctx.Done():
		e.interrupted(ctx, run, nil)
		return
	}
	x := newExecutor(e, run, w)
	x.slot = true
	defer func() {
		if x.slot {
			<-e.slots
		}
	}()
	x.stop = func() string {
		e.mu.Lock()
		defer e.mu.Unlock()
		if a := e.active[run.ID]; a != nil {
			return a.reason
		}
		return ""
	}
	x.load()
	var ended *end
	if run.Info.Ending == "" {
		ended = x.walk(ctx)
	} else {
		ended = &end{run.Info.Ending, run.Info.StoppedBecause, run.Info.AtAction}
	}
	if ended == nil {
		e.finish(x.run, end{RunSucceeded, "", ""}, x)
		return
	}
	if ended.status == "" { // the engine is shutting down: the next start goes on
		return
	}
	e.finish(x.run, *ended, x)
}

// interrupted leaves the run for the next start when the engine is shutting
// down, or ends it when the owner stopped it.
func (e *Engine) interrupted(ctx context.Context, run Run, x *executor) {
	e.mu.Lock()
	reason := ""
	if a := e.active[run.ID]; a != nil {
		reason = a.reason
	}
	e.mu.Unlock()
	if reason != "" {
		e.finish(run, end{RunStopped, reason, ""}, x)
	}
}

// load reads the steps a run already has (a restart's leftovers).
func (x *executor) load() {
	steps, err := stepsOf(x.e.db, x.run.ID)
	if err != nil {
		slog.Warn("workflow: load steps", "run", x.run.ID, "err", err)
		return
	}
	counted := map[string]bool{}
	for _, s := range steps {
		if prev, ok := x.last[s.Action]; !ok || s.Visit > prev.Visit || (s.Visit == prev.Visit && s.Attempt >= prev.Attempt) {
			x.last[s.Action] = s
		}
		x.visits[s.Action] = max(x.visits[s.Action], s.Visit)
		if s.Status == StepDone || s.Status == StepFailed {
			if out, ok := s.Data.Output.(map[string]any); ok {
				x.outputs[s.Action] = out
			}
		}
		if x.w.Action(s.Action) != nil && s.Status != StepSkipped && !counted[s.Action+"/"+strconv.Itoa(s.Visit)] {
			counted[s.Action+"/"+strconv.Itoa(s.Visit)] = true
			x.count++
		}
	}
	for id, s := range x.last {
		if s.Data.Consumed != nil {
			x.consumed[id] = s.Data.Consumed
		}
		switch {
		case s.Status == StepDone || s.Status == StepSkipped:
			x.state[id] = s.Status
		case s.Status == StepFailed && !s.Data.Interrupted:
			x.state[id] = StepFailed // on_error: continue; a fail ended the run
		default:
			if x.w.Action(id) != nil {
				x.pending = append(x.pending, id)
			}
		}
	}
}

// verdict is what decide says about an action.
type verdict int

const (
	hold    verdict = iota // not yet
	goRun                  // run a visit
	goSkip                 // record a skipped visit
	consume                // what it followed was skipped on a way back in: note it, do nothing
)

// pred says how far a thing before an action is: the visit it is at, how that
// visit ended, and whether it has ended.
func (x *executor) pred(r Ref) (visit int, state string, resolved bool) {
	if r.Kind == "event" {
		state = StepSkipped
		if x.run.Info.StartedBy == r.String() {
			state = StepDone
		}
		return 1, state, true
	}
	visit, state = x.visits[r.ID], x.state[r.ID]
	return visit, state, visit > 0 && state != ""
}

// decide says whether an action may run now (docs section 4.7): what comes
// before it has produced something it has not yet followed. `join: any` takes
// the first such thing, `join: all` needs every one. Skipped counts as done
// for a join; an action whose `after` all skipped is skipped too, and so is
// what depends only on it.
func (x *executor) decide(c *Part) (verdict, map[string]int) {
	preds := x.edges.Before[c.ID]
	n := x.visits[c.ID]
	if len(preds) == 0 {
		if n == 0 {
			return goRun, nil
		}
		return hold, nil
	}
	seen := x.consumed[c.ID]
	now := map[string]int{}
	fresh, ran, skipped, open := 0, 0, 0, 0
	for _, r := range preds {
		visit, state, ok := x.pred(r)
		if !ok {
			open++
			continue
		}
		now[r.String()] = visit
		if visit > seen[r.String()] {
			fresh++
			if state == StepSkipped {
				skipped++
			} else {
				ran++
			}
		}
	}
	off := func() verdict {
		if n == 0 {
			return goSkip
		}
		return consume // a way back in that carried nothing: not a visit
	}
	if c.Data["join"] == "any" {
		switch {
		case ran > 0:
			return goRun, now
		case fresh > 0 && open == 0:
			return off(), now
		}
		return hold, nil
	}
	switch {
	case open > 0 || fresh < len(preds):
		return hold, nil
	case ran > 0:
		return goRun, now
	}
	return off(), now
}

// walk runs the actions in the order the edges allow, one at a time (the
// order of the file breaks ties). It returns nil when every action that could
// run did.
func (x *executor) walk(ctx context.Context) *end {
	if x.run.Info.Cause != nil {
		x.markStart()
		if by, ok := ParseRef(x.run.Info.StartedBy); ok && x.run.Info.Ending == "" {
			x.armAfter(by)
		}
	}
	for _, id := range x.pending {
		if why := x.stopped(ctx); why != nil {
			return why
		}
		if ended := x.visit(ctx, x.w.Action(id), x.visits[id], true); ended != nil {
			return ended
		}
	}
	x.pending = nil
	for {
		progressed := false
		for i := range x.w.Parts {
			c := &x.w.Parts[i]
			if c.Kind != "action" || c.ID == x.w.OnFail {
				continue
			}
			v, now := x.decide(c)
			if v == hold {
				continue
			}
			if why := x.stopped(ctx); why != nil {
				return why
			}
			progressed = true
			if x.consumed[c.ID] == nil {
				x.consumed[c.ID] = map[string]int{}
			}
			for k, n := range now {
				x.consumed[c.ID][k] = n
			}
			switch v {
			case consume:
			case goSkip:
				visit := x.visits[c.ID] + 1
				x.visits[c.ID] = visit
				x.record(c, visit, 1, StepSkipped, StepData{Note: "everything it follows was skipped"})
				x.state[c.ID] = StepSkipped
			case goRun:
				if n := x.visits[c.ID]; n > 0 {
					if mv, ok := number(c.Data["max_visits"]); ok && n >= int(mv) {
						return &end{RunFailed, fmt.Sprintf("actions.%s: max_visits %d", c.ID, int(mv)), c.ID}
					}
				}
				x.visits[c.ID]++
				if ended := x.visit(ctx, c, x.visits[c.ID], false); ended != nil {
					return ended
				}
			}
		}
		if !progressed {
			return nil
		}
	}
}

// markStart writes the entry that started the run as a step, so the history shows it.
func (x *executor) markStart() {
	c := x.run.Info.Cause
	if _, done := x.last[c.Entry]; done {
		return
	}
	now := x.e.Now()
	s := Step{RunID: x.run.ID, Action: c.Entry, Visit: 1, Attempt: 1, Status: StepDone, StartedAt: now, EndedAt: now, Data: StepData{Output: map[string]any{"event": c.Kind}, Note: "started by " + c.Kind}}
	_ = putStep(x.e.db, s)
	x.last[c.Entry] = s
}

// stopped says whether the run must end now: the owner, the runtime limit.
func (x *executor) stopped(ctx context.Context) *end {
	if why := x.stop(); why != "" {
		return &end{RunStopped, why, ""}
	}
	if ctx.Err() != nil {
		return &end{} // shutting down
	}
	if d := x.run.Info.Deadline; !d.IsZero() && x.e.Now().After(d) {
		return &end{RunStopped, fmt.Sprintf("limit runtime (%s) reached", runtimeLimit(x.w)), ""}
	}
	return nil
}

func (x *executor) record(c *Part, visit, attempt int, status string, data StepData) {
	now := x.e.Now()
	if data.Consumed == nil && x.consumed[c.ID] != nil {
		data.Consumed = copyVisits(x.consumed[c.ID])
	}
	s := Step{RunID: x.run.ID, Action: c.ID, Visit: visit, Attempt: attempt, Status: status, StartedAt: now, EndedAt: now, Data: data}
	if err := putStep(x.e.db, s); err != nil {
		slog.Warn("workflow: write step", "run", x.run.ID, "action", c.ID, "err", err)
	}
	x.last[c.ID] = s
}

func copyVisits(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// visit runs one visit of an action: its `if`, its attempts, its on_error.
// resumed: a restart left this visit open.
func (x *executor) visit(ctx context.Context, c *Part, visit int, resumed bool) *end {
	x.state[c.ID] = ""
	roots := x.env(nil)
	if cond := strString(c.Data["if"]); cond != "" && !resumed {
		ok, err := Condition(cond, roots)
		if err != nil {
			return x.failed(c, visit, 1, StepData{Error: "the `if` could not be read: " + err.Error()})
		}
		if !ok {
			x.record(c, visit, 1, StepSkipped, StepData{Note: "its `if` is false"})
			x.state[c.ID] = StepSkipped
			return nil
		}
	}
	if !resumed {
		if x.count >= limit(x.w, "steps") {
			return &end{RunStopped, fmt.Sprintf("limit steps (%d) reached at actions.%s (visit %d)", limit(x.w, "steps"), c.ID, visit), c.ID}
		}
		x.count++
		x.armAfter(Ref{"action", c.ID})
	}
	attempt := 1
	retries := DefaultRetries
	if n, ok := number(c.Data["retries"]); ok {
		retries = int(n)
	}
	onError := strString(c.Data["on_error"])
	if prev, ok := x.last[c.ID]; ok && resumed {
		attempt = prev.Attempt // a step a restart left running is run again, same attempt
		if prev.Status == StepFailed {
			attempt++ // an interrupted one counts as failed; on_error decides here
			if !(onError == "retry" && prev.Attempt <= retries) {
				return x.settle(c, prev.Attempt, onError, prev.Data)
			}
		}
	}
	for {
		start := x.e.Now()
		input, err := ExpandAll(c.Data["with"], roots)
		if err != nil {
			return x.failed(c, visit, attempt, StepData{Error: "a template could not be read: " + err.Error()})
		}
		in, _ := input.(map[string]any)
		s := Step{RunID: x.run.ID, Action: c.ID, Visit: visit, Attempt: attempt, Status: StepRunning, StartedAt: start, Data: StepData{Input: in, Consumed: copyVisits(x.consumed[c.ID])}}
		_ = putStep(x.e.db, s)
		x.last[c.ID] = s
		out, note, runErr := x.do(ctx, c, visit, in)
		s.EndedAt = x.e.Now()
		s.Data.Output, s.Data.Note = out, note
		if runErr == nil {
			s.Status = StepDone
			_ = putStep(x.e.db, s)
			x.last[c.ID] = s
			x.state[c.ID] = StepDone
			x.outputs[c.ID] = out
			return nil
		}
		if ctx.Err() != nil || errors.Is(runErr, errStopped) { // stopped from outside, out of time, or shutting down: not a step's failure
			shutdown := x.stop() == "" && ctx.Err() != nil
			switch {
			case shutdown && c.Type == "wait":
				s.Status = StepWaiting // the next start waits on, from the stored due time
				_ = putStep(x.e.db, s)
			case shutdown && retrySafe(c.Type):
				// stays `running`: the next start runs it again
			default:
				s.Status, s.Data.Error, s.Data.Interrupted = StepFailed, "stopped", shutdown
				_ = putStep(x.e.db, s)
			}
			if ended := x.stopped(ctx); ended != nil {
				return ended
			}
			return &end{RunStopped, "stopped", c.ID}
		}
		s.Status, s.Data.Error = StepFailed, runErr.Error()
		_ = putStep(x.e.db, s)
		x.last[c.ID] = s
		if onError == "retry" && attempt <= retries {
			attempt++
			continue
		}
		x.outputs[c.ID] = out
		return x.settle(c, attempt, onError, s.Data)
	}
}

// settle applies on_error to a step that failed for good.
func (x *executor) settle(c *Part, attempt int, onError string, data StepData) *end {
	if onError == "continue" {
		x.state[c.ID] = StepFailed
		if x.outputs[c.ID] == nil {
			x.outputs[c.ID] = map[string]any{"ok": false, "error": data.Error}
		}
		return nil
	}
	x.state[c.ID] = StepFailed
	if strings.HasPrefix(data.Error, "timed out after") {
		return &end{RunFailed, fmt.Sprintf("actions.%s %s", c.ID, firstLine(data.Error)), c.ID}
	}
	return &end{RunFailed, fmt.Sprintf("actions.%s failed: %s", c.ID, firstLine(data.Error)), c.ID}
}

func (x *executor) failed(c *Part, visit, attempt int, data StepData) *end {
	x.record(c, visit, attempt, StepFailed, data)
	return x.settle(c, attempt, strString(c.Data["on_error"]), data)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// do runs the action. It returns what later actions read as actions.<id>.…, a
// note for the history, and an error when the step failed.
func (x *executor) do(ctx context.Context, c *Part, visit int, in map[string]any) (map[string]any, string, error) {
	if c.Type == "wait" {
		return x.wait(ctx, c, visit, in)
	}
	timeout := DefaultStepTimeout
	if c.Type == "run_command" {
		timeout = DefaultCommandTimeout
	}
	if s := strString(c.Data["timeout"]); s != "" {
		if d, err := ParseDuration(s); err == nil {
			timeout = d
		}
	} else if s := strString(in["timeout"]); s != "" {
		if d, err := ParseDuration(s); err == nil {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ev := x.event()
	switch c.Type {
	case "notify":
		text := strings.TrimSpace(fmt.Sprint(valueOr(in["message"], "")))
		if text == "" {
			return nil, "", errors.New("the message came out empty")
		}
		text = clipText(text, 2000)
		if target := strString(in["webhook"]); target != "" {
			if err := hook.CheckWebhook(target); err != nil {
				return nil, "", err
			}
		}
		if link := in["link"]; link != nil && link != "" {
			if n, ok := number(link); ok && x.e.hooks != nil {
				if l := x.e.hooks.AgentLink(int64(n)); l != "" {
					text += " " + l
				}
			}
		}
		if x.e.hooks == nil {
			return nil, "", errors.New("notifications are not available here")
		}
		status, msg := x.e.hooks.Notify(ctx, ev, text, strString(in["webhook"]))
		if status != hook.RunOK {
			return map[string]any{}, msg, errors.New(msg)
		}
		return map[string]any{}, msg, nil
	case "clean_caches":
		if x.e.hooks == nil {
			return nil, "", errors.New("cleaning is not available here")
		}
		status, msg, freed := x.e.hooks.CleanCaches(ctx, ev)
		out := map[string]any{"freed": freed}
		if status == hook.RunFailed {
			return out, msg, errors.New(msg)
		}
		return out, msg, nil // skipped (nothing to clean) is not a failure
	case "run_command":
		return x.runCommand(ctx, c, in, ev)
	case "event.emit":
		return x.emit(in)
	}
	return nil, "", fmt.Errorf("the engine can not run %s yet", c.Type)
}

// retrySafe: running the action again after a restart does no harm. A command
// may have done half its work, so it is not run again unless on_error says retry.
func retrySafe(typ string) bool { return typ == "notify" || typ == "clean_caches" || typ == "wait" }

func valueOr(v, d any) any {
	if v == nil {
		return d
	}
	return v
}

func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// event is the hook event the run was started by (what the runners read).
func (x *executor) event() hook.Event {
	if c := x.run.Info.Cause; c != nil && c.Event != nil {
		return *c.Event
	}
	return hook.Event{WorkspaceID: x.run.WorkspaceID}
}

var reEnvName = regexp.MustCompile(`[^A-Za-z0-9_]`)

// MaxInputBytes bounds a run_command's `input` once written as JSON.
const MaxInputBytes = 100 << 10

// commandInput turns `input` into the JSON on stdin and one XHAOS_INPUT_<NAME>
// variable per top-level field (text as it is, anything else as JSON).
func commandInput(input map[string]any) (stdin string, env []string, err error) {
	if len(input) == 0 {
		return "", nil, nil
	}
	b, err := json.Marshal(input)
	if err != nil {
		return "", nil, err
	}
	if len(b) > MaxInputBytes {
		return "", nil, fmt.Errorf("`input` is %d KB: the limit is %d KB", len(b)>>10, MaxInputBytes>>10)
	}
	for _, k := range sortedKeys(input) {
		val := ""
		if s, ok := input[k].(string); ok {
			val = s
		} else if jb, err := json.Marshal(input[k]); err == nil {
			val = string(jb)
		}
		env = append(env, "XHAOS_INPUT_"+strings.ToUpper(reEnvName.ReplaceAllString(k, "_"))+"="+val)
	}
	return string(b), env, nil
}

// commandOutput is what a run_command hands on: a JSON object printed on
// stdout becomes the output itself; anything else is the text, cut to 4 KB.
func commandOutput(out string) any {
	trimmed := strings.TrimSpace(out)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			return obj
		}
	}
	if i := strings.LastIndex(trimmed, "\n"); i >= 0 && strings.HasPrefix(strings.TrimSpace(trimmed[i+1:]), "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(trimmed[i+1:])), &obj) == nil {
			return obj
		}
	}
	return tail(out, StepOutputBytes)
}

// runCommand runs a run_command action the owner approved. What runs is what
// is approved now: the workflow must still be on, with the text the run read,
// and the scripts the command names must be as approved.
func (x *executor) runCommand(ctx context.Context, c *Part, in map[string]any, ev hook.Event) (map[string]any, string, error) {
	row, err := getRow(x.e.db, x.run.WorkspaceID, x.run.WorkflowID)
	if err != nil || !row.Enabled || row.Hash != x.run.TextHash {
		return nil, "", errors.New("the workflow was changed, turned off or deleted before the command ran")
	}
	run := strString(plainWith(*c)["run"]) // approved as written: the text is not a template
	if row.Approved.Commands[c.ID] != hook.HashCommand(run) {
		return nil, "", errors.New("the command is not approved: switch the workflow on again and approve it")
	}
	dir := strString(in["in"])
	if dir == "" {
		dir = ev.ProjectRoot
	}
	dir, err = x.e.folder(x.run.WorkspaceID, ev, dir)
	if err != nil {
		return nil, "", err
	}
	if diff := hook.ScriptDiff(row.Approved.Scripts[c.ID][dir], hook.ScriptSet(dir, run)); len(diff) > 0 {
		row.Enabled = false
		_, _ = putRow(x.e.db, row)
		return nil, "", fmt.Errorf("script changed since approval: %s. Not run, and the workflow is switched off: read the script, then switch it on to approve it again", strings.Join(diff, ", "))
	}
	access := strString(in["access"])
	if access == "" {
		access = "ro"
	}
	input, _ := in["input"].(map[string]any)
	stdin, inputEnv, err := commandInput(input)
	if err != nil {
		return nil, "", err
	}
	// Gated as an agent's own command would be; commits and pushes stay blocked [guess].
	pol := policy.Policy{Access: access, Review: "auto", Commit: "blocked"}
	env := append([]string{"XHAOS_WORKFLOW=" + x.run.Slug, "XHAOS_RUN=" + strconv.FormatInt(x.run.ID, 10), "XHAOS_STEP=" + c.ID}, inputEnv...)
	status, out := x.e.hooks.RunCommand(ctx, hook.CommandRun{Event: ev, Dir: dir, Command: run, Policy: pol, ID: fmt.Sprintf("%d-%s", x.run.ID, c.ID), Env: env, Stdin: stdin})
	result := map[string]any{"ok": status == hook.RunOK, "exit_code": 0, "output": commandOutput(out)}
	switch status {
	case hook.RunOK:
		return result, "", nil
	case hook.RunSkipped:
		result["exit_code"] = -1
		return result, "", errors.New(out)
	}
	code, rest := exitCode(out)
	result["exit_code"], result["output"] = code, commandOutput(rest)
	return result, "", fmt.Errorf("exit code %d", code)
}

// exitCode reads "exit code N\n<output>" from the tool's error.
func exitCode(out string) (int, string) {
	if rest, ok := strings.CutPrefix(out, "exit code "); ok {
		num, text, _ := strings.Cut(rest, "\n")
		if n, err := strconv.Atoi(strings.TrimSpace(num)); err == nil {
			return n, text
		}
	}
	return -1, out
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// folder checks a command's folder: it must be one of the workspace's
// project folders, or inside one.
func (e *Engine) folder(ws string, ev hook.Event, dir string) (string, error) {
	if dir == "" {
		return "", errors.New("there is no project folder to run in: the event has no project, and the action has no `in`")
	}
	roots := []string{}
	if e.Roots != nil {
		roots = e.Roots(ws)
	}
	if ev.ProjectRoot != "" {
		roots = append(roots, ev.ProjectRoot)
	}
	if !strings.HasPrefix(dir, "/") && ev.ProjectRoot != "" {
		dir = strings.TrimRight(ev.ProjectRoot, "/") + "/" + dir
	}
	for _, r := range roots {
		r = strings.TrimRight(r, "/")
		if dir == r || strings.HasPrefix(dir, r+"/") {
			if strings.Contains(dir, "/../") || strings.HasSuffix(dir, "/..") {
				break
			}
			return r, nil
		}
	}
	return "", fmt.Errorf("%s is not inside one of this workspace's projects", dir)
}

// finish writes how a run ended, runs on_fail when it did not succeed, and
// lets the next run of the same key go.
func (e *Engine) finish(run Run, ended end, x *executor) {
	run.Status, run.EndedAt = ended.status, e.Now()
	run.Info.StoppedBecause, run.Info.AtAction = ended.because, ended.action
	if x != nil {
		run.Info.Steps = x.count
	}
	cancelWaits(e.db, run.ID)
	e.disarmRun(run.ID)
	if ended.status == RunFailed || ended.status == RunStopped {
		if w := e.workflowOfRun(run); w != nil && w.OnFail != "" && run.Info.Ending == "" {
			run.Info.Ending = ended.status
			run.Status, run.EndedAt = RunRunning, time.Time{}
			_ = updateRun(e.db, run)
			e.runOnFail(run, w, x)
			run.Status, run.EndedAt = ended.status, e.Now()
		}
	}
	if err := updateRun(e.db, run); err != nil {
		slog.Warn("workflow: finish run", "run", run.ID, "err", err)
	}
	e.releaseQueued()
	if err := prune(e.db, run.WorkspaceID); err != nil {
		slog.Warn("workflow: prune", "err", err)
	}
	e.raiseFinished(run)
}

func (e *Engine) workflowOfRun(run Run) *Workflow {
	text, err := textOf(e.db, run.TextHash)
	if err != nil {
		return nil
	}
	return e.workflowOf(run.TextHash, text)
}

// runOnFail runs the on_fail action, once, with the run's own context (the
// run's may be cancelled by Stop).
func (e *Engine) runOnFail(run Run, w *Workflow, x *executor) {
	c := w.Action(w.OnFail)
	if c == nil {
		return
	}
	if x == nil {
		x = newExecutor(e, run, w)
		x.stop = func() string { return "" }
		x.load()
	}
	x.run = run
	if x.state[c.ID] != "" {
		return
	}
	x.stop = func() string { return "" }
	ctx, cancel := context.WithTimeout(e.context(), DefaultCommandTimeout)
	defer cancel()
	x.visits[c.ID]++
	if ended := x.visit(ctx, c, x.visits[c.ID], false); ended != nil && ended.status == RunFailed {
		slog.Warn("workflow: on_fail failed", "run", run.ID, "because", ended.because)
	}
}
