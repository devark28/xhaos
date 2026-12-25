package workflow

import (
	"log/slog"
)

// recover picks up what a restart left (docs section 8): a command step that
// was running is marked failed, "interrupted by a restart", and its on_error
// decides; a step that is safe to run again is run again; runs that waited on
// a key are looked at again.
func (e *Engine) recover() {
	runs, err := listRuns(e.db, `status IN ('running','waiting')`)
	if err != nil {
		slog.Warn("workflow: recover", "err", err)
		return
	}
	for _, run := range runs {
		w := e.workflowOfRun(run)
		steps, _ := stepsOf(e.db, run.ID)
		for _, s := range steps {
			if s.Status != StepRunning {
				continue
			}
			if w != nil {
				if c := w.Action(s.Action); c != nil && retrySafe(c.Type) {
					continue
				}
			}
			s.Status, s.EndedAt = StepFailed, e.Now()
			s.Data.Error, s.Data.Note, s.Data.Interrupted = "interrupted by a restart", "interrupted by a restart", true
			if err := putStep(e.db, s); err != nil {
				slog.Warn("workflow: recover step", "run", run.ID, "err", err)
			}
		}
		e.mu.Lock()
		_, going := e.active[run.ID]
		e.mu.Unlock()
		if !going {
			e.launch(run)
		}
	}
	e.releaseQueued()
}
