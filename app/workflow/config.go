package workflow

import "time"

// The numbers the engine is tuned by, in one place. The first block is
// settled by the design; the second is guesses nobody has confirmed (marked
// in docs/workflows-design.md section 12.1), so change them here.
const (
	// MaxRunsKept: the newest finished runs of a workspace that are kept.
	MaxRunsKept = 1000
	// StepOutputBytes: how much of a command's output a step keeps.
	StepOutputBytes = 4 << 10
	// DefaultCommandTimeout is a run_command action's `timeout` when it has none.
	DefaultCommandTimeout = 10 * time.Minute
	// DefaultStepTimeout is any other action's.
	DefaultStepTimeout = 2 * time.Minute
	// DefaultRetries is what `on_error: retry` does without `retries`.
	DefaultRetries = 2
	// MaxEmitBytes: the largest payload of custom.<name> (owner, 25 Dec 2026).
	MaxEmitBytes = 16 << 10
	// MaxEmitsPerMinute: how often one name may be emitted (owner, 25 Dec 2026).
	MaxEmitsPerMinute = 60
)

// Guesses: not confirmed by the owner.
const (
	// MaxActiveRuns: runs executing at once, over all workflows.
	MaxActiveRuns = 8
)
