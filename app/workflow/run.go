package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	steps map[string]map[string]any // card → what it produced
	last  map[string]Step           // card → its newest attempt
	state map[string]string         // card → done, skipped or failed (and carried on)
	count int                       // card executions, loops included
	stop  func() string             // why the run was stopped from outside ("" if not)
}

// end is how a run ended early, with the sentence that says why.
type end struct{ status, because, card string }

func (x *executor) env(extra map[string]any) map[string]any {
	visits := map[string]any{}
	for c, s := range x.last {
		visits[c] = s.Visit
	}
	run := map[string]any{"id": x.run.ID, "visits": visits, "stopped_because": x.run.Info.StoppedBecause, "started_at": x.run.StartedAt}
	start := map[string]any{}
	if x.run.Info.Cause != nil {
		start = x.run.Info.Cause.Start
	}
	steps := map[string]any{}
	for k, v := range x.steps {
		steps[k] = v
	}
	roots := map[string]any{"start": start, "steps": steps, "vars": x.w.Vars, "run": run}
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
	// One slot of MaxActiveRuns: runs beyond them wait here, started.
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	case <-ctx.Done():
		e.interrupted(ctx, run, nil)
		return
	}
	x := &executor{e: e, run: run, w: w, steps: map[string]map[string]any{}, last: map[string]Step{}, state: map[string]string{}}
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
		ended = &end{run.Info.Ending, run.Info.StoppedBecause, run.Info.AtCard}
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
	for _, s := range steps {
		if prev, ok := x.last[s.Card]; !ok || s.Attempt >= prev.Attempt {
			x.last[s.Card] = s
		}
	}
	for card, s := range x.last {
		switch s.Status {
		case StepDone:
			x.state[card] = StepDone
			if out, ok := s.Data.Output.(map[string]any); ok {
				x.steps[card] = out
			}
		case StepSkipped:
			x.state[card] = StepSkipped
		case StepFailed:
			if !s.Data.Interrupted {
				x.state[card] = StepFailed // on_error: continue; a fail ended the run
				if out, ok := s.Data.Output.(map[string]any); ok {
					x.steps[card] = out
				}
			}
		}
		if x.state[card] != "" {
			x.count++
		}
	}
}

// walk runs the cards in the order their `after` lists allow, one at a time
// (the order of the file breaks ties). It returns nil when every card that
// could run did.
func (x *executor) walk(ctx context.Context) *end {
	if x.run.Info.Cause != nil {
		x.markStart()
	}
	for {
		progressed := false
		for i := range x.w.Cards {
			c := x.w.Cards[i]
			if c.Kind != "action" || x.state[c.ID] != "" || c.ID == x.w.OnFail {
				continue
			}
			after := ToList(c.Data["after"])
			ready, skip := x.readiness(c, after)
			if !ready && !skip {
				continue
			}
			if why := x.stopped(ctx); why != nil {
				return why
			}
			progressed = true
			if skip {
				x.record(c, 1, StepSkipped, StepData{Note: "everything it follows was skipped"})
				x.state[c.ID] = StepSkipped
				continue
			}
			if ended := x.card(ctx, c); ended != nil {
				return ended
			}
		}
		if !progressed {
			return nil
		}
	}
}

// markStart writes the starting when card as a step, so the history shows it.
func (x *executor) markStart() {
	c := x.run.Info.Cause
	if _, done := x.last[c.Card]; done {
		x.state[c.Card] = StepDone
		return
	}
	now := x.e.Now()
	s := Step{RunID: x.run.ID, Card: c.Card, Visit: 1, Attempt: 1, Status: StepDone, StartedAt: now, EndedAt: now, Data: StepData{Output: map[string]any{"event": c.Kind}, Note: "started by " + c.Kind}}
	_ = putStep(x.e.db, s)
	x.last[c.Card] = s
	x.state[c.Card] = StepDone
	x.steps[c.Card] = map[string]any{"event": c.Start}
}

// readiness: ready when its `after` allow it; skip when everything it
// follows was skipped (or, with join any, nothing it follows ran).
func (x *executor) readiness(c Card, after []string) (ready, skip bool) {
	first := c.Data["join"] == "any"
	resolved, ran := 0, 0
	for _, a := range after {
		switch x.state[a] {
		case StepDone, StepFailed:
			resolved++
			ran++
		case StepSkipped:
			resolved++
		}
	}
	switch {
	case first && ran > 0:
		return true, false
	case resolved < len(after):
		return false, false
	case ran == 0:
		return false, true
	}
	return true, false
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

func (x *executor) record(c Card, attempt int, status string, data StepData) {
	now := x.e.Now()
	s := Step{RunID: x.run.ID, Card: c.ID, Visit: 1, Attempt: attempt, Status: status, StartedAt: now, EndedAt: now, Data: data}
	if err := putStep(x.e.db, s); err != nil {
		slog.Warn("workflow: write step", "run", x.run.ID, "card", c.ID, "err", err)
	}
	x.last[c.ID] = s
}

// card runs one action card: its `if`, its attempts, its on_error.
func (x *executor) card(ctx context.Context, c Card) *end {
	roots := x.env(nil)
	if cond := strString(c.Data["if"]); cond != "" {
		ok, err := Condition(cond, roots)
		if err != nil {
			return x.failed(c, 1, StepData{Error: "the `if` could not be read: " + err.Error()})
		}
		if !ok {
			x.record(c, 1, StepSkipped, StepData{Note: "its `if` is false"})
			x.state[c.ID] = StepSkipped
			return nil
		}
	}
	_, resumed := x.last[c.ID]
	if !resumed {
		if x.count >= limit(x.w, "steps") {
			return &end{RunStopped, fmt.Sprintf("limit steps (%d) reached at %s", limit(x.w, "steps"), c.ID), c.ID}
		}
		x.count++
	}
	attempt := 1
	retries := DefaultRetries
	if n, ok := number(c.Data["retries"]); ok {
		retries = int(n)
	}
	onError := strString(c.Data["on_error"])
	if prev, ok := x.last[c.ID]; ok {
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
			return x.failed(c, attempt, StepData{Error: "a template could not be read: " + err.Error()})
		}
		in, _ := input.(map[string]any)
		s := Step{RunID: x.run.ID, Card: c.ID, Visit: 1, Attempt: attempt, Status: StepRunning, StartedAt: start, Data: StepData{Input: in}}
		_ = putStep(x.e.db, s)
		x.last[c.ID] = s
		out, note, runErr := x.do(ctx, c, in)
		s.EndedAt = x.e.Now()
		s.Data.Output, s.Data.Note = out, note
		if runErr == nil {
			s.Status = StepDone
			_ = putStep(x.e.db, s)
			x.last[c.ID] = s
			x.state[c.ID] = StepDone
			x.steps[c.ID] = out
			return nil
		}
		if ctx.Err() != nil { // stopped from outside, or shutting down: not a step's failure
			shutdown := x.stop() == ""
			if !(shutdown && retrySafe(c.Type)) { // that one stays `running`: the next start runs it again
				s.Status, s.Data.Error, s.Data.Interrupted = StepFailed, "stopped", shutdown
				_ = putStep(x.e.db, s)
			}
			return x.stopped(ctx)
		}
		s.Status, s.Data.Error = StepFailed, runErr.Error()
		_ = putStep(x.e.db, s)
		x.last[c.ID] = s
		if onError == "retry" && attempt <= retries {
			attempt++
			continue
		}
		x.steps[c.ID] = out
		return x.settle(c, attempt, onError, s.Data)
	}
}

// settle applies on_error to a step that failed for good.
func (x *executor) settle(c Card, attempt int, onError string, data StepData) *end {
	if onError == "continue" {
		x.state[c.ID] = StepFailed
		if x.steps[c.ID] == nil {
			x.steps[c.ID] = map[string]any{"ok": false, "error": data.Error}
		}
		return nil
	}
	x.state[c.ID] = StepFailed
	return &end{RunFailed, fmt.Sprintf("%s failed: %s", c.ID, firstLine(data.Error)), c.ID}
}

func (x *executor) failed(c Card, attempt int, data StepData) *end {
	x.record(c, attempt, StepFailed, data)
	return x.settle(c, attempt, strString(c.Data["on_error"]), data)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// do runs the action. It returns what later cards read as steps.<id>.…, a
// note for the history, and an error when the step failed.
func (x *executor) do(ctx context.Context, c Card, in map[string]any) (map[string]any, string, error) {
	timeout := DefaultStepTimeout
	if c.Type == "command" {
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
	case "command":
		return x.command(ctx, c, in, ev)
	}
	return nil, "", fmt.Errorf("the engine can not run %s yet", c.Type)
}

// retrySafe: running the action again after a restart does no harm. A command
// may have done half its work, so it is not run again unless on_error says retry.
func retrySafe(typ string) bool { return typ == "notify" || typ == "clean_caches" }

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

// command runs a command card the owner approved. What runs is what is
// approved now: the workflow must still be on, with the text the run read,
// and the scripts the command names must be as approved.
func (x *executor) command(ctx context.Context, c Card, in map[string]any, ev hook.Event) (map[string]any, string, error) {
	row, err := getRow(x.e.db, x.run.WorkspaceID, x.run.WorkflowID)
	if err != nil || !row.Enabled || row.Hash != x.run.TextHash {
		return nil, "", errors.New("the workflow was changed, turned off or deleted before the command ran")
	}
	run := strString(plainWith(c)["run"]) // approved as written: the text is not a template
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
	// Gated as an agent's own command would be; commits and pushes stay blocked [guess].
	pol := policy.Policy{Access: access, Review: "auto", Commit: "blocked"}
	status, out := x.e.hooks.RunCommand(ctx, hook.CommandRun{Event: ev, Dir: dir, Command: run, Policy: pol, ID: fmt.Sprintf("%d-%s", x.run.ID, c.ID),
		Env: []string{"XHAOS_WORKFLOW=" + x.run.Slug, "XHAOS_RUN=" + strconv.FormatInt(x.run.ID, 10), "XHAOS_STEP=" + c.ID}})
	result := map[string]any{"ok": status == hook.RunOK, "exit_code": 0, "output": tail(out, StepOutputBytes)}
	switch status {
	case hook.RunOK:
		return result, "", nil
	case hook.RunSkipped:
		result["exit_code"] = -1
		return result, "", errors.New(out)
	}
	code, rest := exitCode(out)
	result["exit_code"], result["output"] = code, tail(rest, StepOutputBytes)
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
		return "", errors.New("there is no project folder to run in: the event has no project, and the card has no `in`")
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
	run.Info.StoppedBecause, run.Info.AtCard = ended.because, ended.card
	if x != nil {
		run.Info.Steps = x.count
	}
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
}

func (e *Engine) workflowOfRun(run Run) *Workflow {
	text, err := textOf(e.db, run.TextHash)
	if err != nil {
		return nil
	}
	return e.workflowOf(run.TextHash, text)
}

// runOnFail runs the on_fail card, once, with the run's own context (the
// run's may be cancelled by Stop).
func (e *Engine) runOnFail(run Run, w *Workflow, x *executor) {
	c := w.Card(w.OnFail)
	if c == nil {
		return
	}
	if x == nil {
		x = &executor{e: e, run: run, w: w, steps: map[string]map[string]any{}, last: map[string]Step{}, state: map[string]string{}}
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
	if ended := x.card(ctx, *c); ended != nil && ended.status == RunFailed {
		slog.Warn("workflow: on_fail failed", "run", run.ID, "because", ended.because)
	}
}
