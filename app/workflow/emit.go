package workflow

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/apperr"
	"github.com/devark28/xhaos/app/hook"
)

// Custom events (docs/workflows-design.md section 4.4): `custom.<name>`, which
// nobody had to build into Xhaos. An agent, a script, the owner or another
// workflow emits one; every enabled workflow with an entry of that name whose
// `where` passes starts a run, and a run waiting for it is offered it.

// Who fired a custom event: the values of `event.emitted_by`.
const (
	ByAgent    = "agent"    // an agent, through its event_emit tool (Emitter.Agent is its number)
	ByMCP      = "mcp"      // an MCP client, through its token (Emitter.Token is the token's name)
	ByHTTP     = "http"     // a script or CI job, through POST /xhaos/events/custom/<name>
	ByOwner    = "owner"    // the Fire button (and the Run button: manual.run's `by`)
	ByWorkflow = "workflow" // an event.emit action (Emitter.Workflow and Emitter.Run)
)

// Emitter says who fired a custom event.
type Emitter struct {
	Kind     string `json:"kind"`
	Agent    int64  `json:"agent,omitempty"`
	Token    string `json:"token,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	Run      int64  `json:"run,omitempty"`
}

// view is `event.emitter`: the details that go with `event.emitted_by`.
func (m Emitter) view() map[string]any {
	out := map[string]any{}
	switch m.Kind {
	case ByAgent:
		out["agent"] = m.Agent
	case ByMCP:
		out["token"] = m.Token
	case ByWorkflow:
		out["workflow"], out["run"] = m.Workflow, m.Run
	}
	return out
}

// EmitRequest is one custom event to emit.
type EmitRequest struct {
	WorkspaceID string `json:"workspaceId"`
	// Name is custom.<name>; the bare <name> is taken too.
	Name string `json:"name"`
	// Data is the payload: any JSON, read as event.data.…
	Data any `json:"data,omitempty"`
	// Project is the project it is emitted for (a name). Empty: the emitting
	// agent's project, or the project of the event a workflow's run started on.
	Project string  `json:"project,omitempty"`
	By      Emitter `json:"by"`
	// Depth and Chain say how many workflow starts led to the emitter: the
	// event carries them, and a run it starts is one level deeper (section 9).
	// An agent's are read from the agent.
	Depth int      `json:"depth,omitempty"`
	Chain []string `json:"chain,omitempty"`
}

// EmitResult is what the emitter gets back.
type EmitResult struct {
	// EventID is the event's id in the event log.
	EventID string `json:"eventId"`
	Name    string `json:"name"`
	// Runs are the runs it started (or queued), by number.
	Runs []int64 `json:"runs"`
	// Refused counts the starts a limit, the loop guard or a concurrency key
	// said no to (each is written as a refused run, so the owner sees it).
	Refused int `json:"refused"`
	// Message says it in a sentence: "logged, 0 runs started".
	Message string `json:"message"`
}

// ErrTooMany is the error of an emit over MaxEmitsPerMinute for its name.
var ErrTooMany = fmt.Errorf("%w: too many emits", apperr.Conflict)

// CustomName returns the full name custom.<name> of a name, or says why it is not one.
func CustomName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !strings.HasPrefix(name, "custom.") {
		name = "custom." + name
	}
	if !IsCustom(name) {
		return "", fmt.Errorf("%w: %q is not an event name: custom. then lowercase letters, digits and _, starting with a letter, at most 40 characters after the dot", apperr.Invalid, name)
	}
	return name, nil
}

// payload checks and normalises the payload of a custom event: any JSON, at
// most MaxEmitBytes once written. No payload is an empty object.
func payload(v any) (any, error) {
	if v == nil {
		return map[string]any{}, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("%w: the payload is not JSON: %v", apperr.Invalid, err)
	}
	if len(b) > MaxEmitBytes {
		return nil, fmt.Errorf("%w: the payload is %d bytes; at most %d KB", apperr.Invalid, len(b), MaxEmitBytes>>10)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%w: %v", apperr.Invalid, err)
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// emitAllowed counts one emit of name against MaxEmitsPerMinute.
func (e *Engine) emitAllowed(ws, name string) bool {
	e.emitMu.Lock()
	defer e.emitMu.Unlock()
	if e.emitted == nil {
		e.emitted = map[string][]time.Time{}
	}
	now := e.Now()
	key := ws + "/" + name
	recent := e.emitted[key][:0]
	for _, t := range e.emitted[key] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= MaxEmitsPerMinute {
		e.emitted[key] = recent
		return false
	}
	e.emitted[key] = append(recent, now)
	return true
}

// EmitCustom checks the name and the payload, writes the event to the event
// log, and starts a run in every enabled workflow whose entry of that name
// matches (docs 4.4). Whoever emits learns the event's id and the runs.
func (e *Engine) EmitCustom(req EmitRequest) (EmitResult, error) {
	name, err := CustomName(req.Name)
	if err != nil {
		return EmitResult{}, err
	}
	data, err := payload(req.Data)
	if err != nil {
		return EmitResult{}, err
	}
	switch req.By.Kind {
	case ByAgent, ByMCP, ByHTTP, ByOwner, ByWorkflow:
	default:
		return EmitResult{}, fmt.Errorf("%w: who emits?", apperr.Invalid)
	}
	if !e.emitAllowed(req.WorkspaceID, name) {
		return EmitResult{}, fmt.Errorf("%w: %s was emitted %d times in the last minute; the limit is %d a minute for one name", ErrTooMany, name, MaxEmitsPerMinute, MaxEmitsPerMinute)
	}
	depth, chain, project := req.Depth, req.Chain, strings.TrimSpace(req.Project)
	if req.By.Kind == ByAgent && e.Lookup.Agent != nil {
		if a, err := e.Lookup.Agent(req.WorkspaceID, req.By.Agent); err == nil {
			if a.StartedByHook != 0 {
				depth = a.HookDepth
				if a.HookChain != "" {
					chain = strings.Split(a.HookChain, " → ")
				}
			}
			if project == "" && e.Lookup.ProjectName != nil && a.ProjectID != 0 {
				project = e.Lookup.ProjectName(req.WorkspaceID, a.ProjectID)
			}
		}
	}
	ev := hook.Event{Kind: name, WorkspaceID: req.WorkspaceID, At: e.Now(), Data: map[string]any{
		"name": strings.TrimPrefix(name, "custom."), "data": data, "emitted_by": req.By.Kind, "emitter": req.By.view(),
		"project": project, "depth": depth, "chain": chain,
	}}
	ev.ID = newEventID()
	if e.hooks != nil {
		ev = e.hooks.RecordAlways(ev)
	}
	res := EmitResult{EventID: ev.ID, Name: name, Runs: []int64{}}
	started := e.dispatchEvent(ev, nil)
	res.Runs, res.Refused = started.Runs, started.Refused
	if res.Runs == nil {
		res.Runs = []int64{}
	}
	res.Message = startedMessage(res.Runs, res.Refused)
	return res, nil
}

// RunManual is the Run button: it starts the workflow's runs on its manual.run
// entries, as the owner, and nothing else. A workflow with no such entry, or
// one that is switched off, is told so.
func (e *Engine) RunManual(row Row, data any) (EmitResult, error) {
	w := e.workflowOf(row.Hash, row.Text)
	if w == nil {
		return EmitResult{}, fmt.Errorf("%w: the workflow cannot be read", apperr.Invalid)
	}
	has := false
	for _, c := range w.Parts {
		if c.Kind == "event" && c.Type == ManualRun {
			has = true
		}
	}
	switch {
	case !has:
		return EmitResult{}, fmt.Errorf("%w: %s has no manual.run event entry; add one to events: to run it by hand", apperr.Invalid, row.Slug)
	case !row.Enabled:
		return EmitResult{}, fmt.Errorf("%w: %s is switched off; switch it on to run it", apperr.Conflict, row.Slug)
	case unsupported(w) != "":
		return EmitResult{}, fmt.Errorf("%w: %s", apperr.Invalid, unsupported(w))
	}
	d, err := payload(data)
	if err != nil {
		return EmitResult{}, err
	}
	if !e.emitAllowed(row.WorkspaceID, ManualRun+"/"+row.Slug) {
		return EmitResult{}, fmt.Errorf("%w: %s was run by hand %d times in the last minute; the limit is %d a minute", ErrTooMany, row.Slug, MaxEmitsPerMinute, MaxEmitsPerMinute)
	}
	ev := hook.Event{ID: newEventID(), Kind: ManualRun, WorkspaceID: row.WorkspaceID, At: e.Now(), Data: map[string]any{"by": ByOwner, "data": d, "workflow": row.Slug}}
	if e.hooks != nil {
		ev = e.hooks.RecordAlways(ev)
	}
	started := e.dispatchEvent(ev, func(r Row, _ *Part) bool { return r.ID == row.ID })
	res := EmitResult{EventID: ev.ID, Name: ManualRun, Runs: started.Runs, Refused: started.Refused}
	if res.Runs == nil {
		res.Runs = []int64{}
	}
	res.Message = startedMessage(res.Runs, res.Refused)
	return res, nil
}

// startedMessage says what an event started, in a sentence.
func startedMessage(runs []int64, refused int) string {
	msg := fmt.Sprintf("logged, %d runs started", len(runs))
	if len(runs) == 1 {
		msg = "logged, 1 run started"
	}
	if refused > 0 {
		msg += fmt.Sprintf(" (%d refused: see the runs)", refused)
	}
	return msg
}

// newEventID is the id of an event the workflow engine makes.
func newEventID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// emit is the `event.emit` action: it emits custom.<name> as the run, one
// level deeper in the loop guard, so another workflow can start on it.
func (x *executor) emit(in map[string]any) (map[string]any, string, error) {
	project := strString(in["project"])
	if project == "" && x.run.Info.Cause != nil {
		view := x.run.Info.Cause.View
		if a, ok := view["agent"].(map[string]any); ok {
			project, _ = a["project"].(string)
		} else {
			project, _ = view["project"].(string)
		}
	}
	res, err := x.e.EmitCustom(EmitRequest{WorkspaceID: x.run.WorkspaceID, Name: strString(in["name"]), Data: in["data"], Project: project,
		By: Emitter{Kind: ByWorkflow, Workflow: x.run.Slug, Run: x.run.ID}, Depth: x.run.Info.Depth, Chain: x.run.Info.Chain})
	if err != nil {
		return nil, "", err
	}
	return map[string]any{"event_id": res.EventID, "runs": len(res.Runs)}, res.Name + ": " + res.Message, nil
}

// raiseFinished tells the workflows that start on workflow.run_finished that
// a run ended. The event carries the run's depth and chain: a run it starts is
// one level deeper (docs 4.4).
func (e *Engine) raiseFinished(run Run) {
	ev := hook.Event{ID: newEventID(), Kind: RunFinished, At: e.Now(), WorkspaceID: run.WorkspaceID, Data: map[string]any{
		"workflow": run.Slug, "run": run.ID, "status": run.Status, "depth": run.Info.Depth, "chain": run.Info.Chain,
	}}
	if e.hooks != nil {
		e.hooks.RecordEvent(ev)
	}
	e.enqueue(ev)
}
