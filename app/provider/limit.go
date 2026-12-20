package provider

import "time"

// LimitState is what is known about how much of a provider's quota is left.
type LimitState string

const (
	// LimitUnknown: nothing is known, which is what every provider reports
	// until a source of limit events is wired in (Limits below).
	LimitUnknown LimitState = "unknown"
	LimitOK      LimitState = "ok"   // known, with room left
	LimitNear    LimitState = "near" // known, close to its limit
	LimitOut     LimitState = "out"  // known to be out of credit or at its rate or usage limit
)

// Limit is a provider's current limit state, for the owner's approval card
// and for refusing a switch to a provider that cannot answer.
type Limit struct {
	State LimitState `json:"state"`
	// Detail is one plain line for the owner, e.g. "5-hour window used up".
	Detail string `json:"detail,omitempty"`
	// ResetsAt is when the limit lifts, when known (zero otherwise).
	ResetsAt time.Time `json:"resetsAt,omitzero"`
}

// LimitSource reports a provider's limit state. THIS IS THE HOOK POINT for
// provider usage and limit events: whatever tracks them (rate-limit and
// credit errors from model calls, a subscription's usage windows) implements
// it and is set on the runner (run.ModelSwitch.Limits). Limit must be quick
// and must not call the provider; it answers from what was already seen. A
// nil source, or one that knows nothing, answers LimitUnknown, and an
// unknown state never blocks a switch: only LimitOut does.
type LimitSource interface {
	Limit(workspaceID, providerID string) Limit
}
