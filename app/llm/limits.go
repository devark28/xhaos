package llm

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Window names. A provider may report others; these are the ones with a label.
const (
	WindowFiveHour = "five_hour" // a subscription's rolling five hours
	WindowSevenDay = "seven_day" // a subscription's rolling week
	WindowRequests = "requests"  // an API key's request rate
	WindowTokens   = "tokens"    // an API key's token rate
	WindowCredits  = "credits"   // money left on the account
	WindowSpend    = "spend"     // a monthly spend cap (Anthropic API)
)

// Statuses of a window, as Claude Code names them.
const (
	StatusAllowed  = "allowed"
	StatusWarning  = "allowed_warning"
	StatusRejected = "rejected"
)

// Window is one limit a provider enforces: how much of it is used, and when
// it resets.
type Window struct {
	Name string `json:"name"`
	// Utilization is the used part, 0 to 1; nil when the provider did not say.
	Utilization *float64  `json:"utilization,omitempty"`
	ResetsAt    time.Time `json:"resetsAt,omitzero"`
	// Status is allowed, allowed_warning or rejected; empty when unknown.
	Status string `json:"status,omitempty"`
}

// Credits is money (or credits) left, for providers that bill by balance.
type Credits struct {
	Balance    string `json:"balance,omitempty"`
	HasCredits bool   `json:"hasCredits"`
	Unlimited  bool   `json:"unlimited,omitempty"`
}

// Limits is what one call told about its provider's limits. Fields a provider
// does not report stay empty; nothing is guessed.
type Limits struct {
	// Source says where it came from ("rate_limit_event", "x-ratelimit headers").
	Source  string   `json:"source"`
	Status  string   `json:"status,omitempty"`
	Windows []Window `json:"windows,omitempty"`
	Credits *Credits `json:"credits,omitempty"`
	Plan    string   `json:"plan,omitempty"`
}

// Window returns the named window, or nil.
func (l *Limits) Window(name string) *Window {
	if l == nil {
		return nil
	}
	for i := range l.Windows {
		if l.Windows[i].Name == name {
			return &l.Windows[i]
		}
	}
	return nil
}

// LimitError says a provider refused a call because a limit is used up (a
// subscription window, a quota, an empty balance), not because the call was
// bad or the server busy. It is never retried: the same call fails the same
// way until the window resets or the owner adds credit.
type LimitError struct {
	// Window is the limit that is used up (a Window name), empty if unknown.
	Window string
	// Credit: the account is out of money or credit, not out of a window.
	Credit bool
	// ResetsAt is when it frees up; zero when the provider did not say.
	ResetsAt time.Time
	// Detail is the provider's own words, kept for the log.
	Detail string
	// Limits is what the provider reported with the refusal, if anything.
	Limits *Limits
}

func (e *LimitError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	if e.Credit {
		return "the provider is out of credit"
	}
	return "the provider's usage limit is reached"
}

// AsLimit returns the LimitError in err's chain.
func AsLimit(err error) (*LimitError, bool) {
	var le *LimitError
	if errors.As(err, &le) {
		return le, true
	}
	return nil, false
}

// ParseTime reads a reset time the way providers write it: epoch seconds,
// epoch milliseconds, or an RFC 3339 string. Zero when it is none of them.
func ParseTime(v any) time.Time {
	switch x := v.(type) {
	case float64:
		return epoch(x)
	case int64:
		return epoch(float64(x))
	case int:
		return epoch(float64(x))
	case string:
		x = strings.TrimSpace(x)
		if f, err := strconv.ParseFloat(x, 64); err == nil {
			return epoch(f)
		}
		if t, err := time.Parse(time.RFC3339, x); err == nil {
			return t
		}
	}
	return time.Time{}
}

func epoch(f float64) time.Time {
	if f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return time.Time{}
	}
	if f > 1e11 { // milliseconds
		return time.UnixMilli(int64(f))
	}
	return time.Unix(int64(f), 0)
}

// Fraction reads a used share: 0 to 1, or a percentage above that.
func Fraction(f float64) float64 {
	if f > 1.0000001 {
		f /= 100
	}
	return math.Min(math.Max(f, 0), 1)
}

// HeaderLimits reads the rate-limit headers a response carries: Anthropic's
// anthropic-ratelimit-<what>-{limit,remaining,reset} (reset is RFC 3339) and
// the x-ratelimit-<limit|remaining|reset>-<what> of OpenAI-compatible
// endpoints (reset is a duration such as "1s" or "6m0s"). nil when there are none.
func HeaderLimits(h http.Header, now time.Time) *Limits {
	byName := map[string]*struct {
		limit, remaining float64
		hasL, hasR       bool
		reset            time.Time
	}{}
	get := func(what string) *struct {
		limit, remaining float64
		hasL, hasR       bool
		reset            time.Time
	} {
		if byName[what] == nil {
			byName[what] = &struct {
				limit, remaining float64
				hasL, hasR       bool
				reset            time.Time
			}{}
		}
		return byName[what]
	}
	var order []string
	seen := map[string]bool{}
	note := func(what string) {
		if !seen[what] {
			seen[what] = true
			order = append(order, what)
		}
	}
	for key, vals := range h {
		k := strings.ToLower(key)
		v := strings.TrimSpace(strings.Join(vals, ""))
		var field, what string
		switch {
		case strings.HasPrefix(k, "anthropic-ratelimit-"):
			rest := strings.TrimPrefix(k, "anthropic-ratelimit-")
			i := strings.LastIndex(rest, "-")
			if i < 0 {
				continue
			}
			what, field = rest[:i], rest[i+1:]
		case strings.HasPrefix(k, "x-ratelimit-"):
			rest := strings.TrimPrefix(k, "x-ratelimit-")
			i := strings.Index(rest, "-")
			if i < 0 {
				continue
			}
			field, what = rest[:i], rest[i+1:]
		default:
			continue
		}
		w := get(what)
		switch field {
		case "limit":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				w.limit, w.hasL = f, true
				note(what)
			}
		case "remaining":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				w.remaining, w.hasR = f, true
				note(what)
			}
		case "reset":
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				w.reset = t
			} else if d, err := parseDuration(v); err == nil {
				w.reset = now.Add(d)
			}
			note(what)
		}
	}
	if len(order) == 0 {
		return nil
	}
	// Stable order: requests first, then tokens, then the rest by name.
	rank := func(s string) int {
		switch s {
		case "requests":
			return 0
		case "tokens":
			return 1
		}
		return 2
	}
	for i := 1; i < len(order); i++ {
		for j := i; j > 0 && (rank(order[j]) < rank(order[j-1]) || rank(order[j]) == rank(order[j-1]) && order[j] < order[j-1]); j-- {
			order[j], order[j-1] = order[j-1], order[j]
		}
	}
	out := &Limits{Source: "rate-limit headers"}
	for _, what := range order {
		w := byName[what]
		win := Window{Name: what, ResetsAt: w.reset}
		if w.hasL && w.hasR && w.limit > 0 {
			u := Fraction(1 - w.remaining/w.limit)
			win.Utilization = &u
		}
		if win.Utilization == nil && win.ResetsAt.IsZero() {
			continue
		}
		out.Windows = append(out.Windows, win)
	}
	if len(out.Windows) == 0 {
		return nil
	}
	return out
}

var durationPart = regexp.MustCompile(`^(\d+(?:\.\d+)?)(ms|s|m|h|d)`)

// parseDuration reads "1s", "6m0s", "20ms", "1h2m", "2d" (and bare seconds).
func parseDuration(s string) (time.Duration, error) {
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Duration(f * float64(time.Second)), nil
	}
	var total time.Duration
	rest := s
	for rest != "" {
		m := durationPart.FindStringSubmatch(rest)
		if m == nil {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		f, _ := strconv.ParseFloat(m[1], 64)
		unit := map[string]time.Duration{"ms": time.Millisecond, "s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
		total += time.Duration(f * float64(unit))
		rest = rest[len(m[0]):]
	}
	return total, nil
}

// LongWait is a Retry-After so long that waiting for it in the retry loop
// would hold an agent for good: it is a limit, not a hiccup.
const LongWait = 2 * time.Minute

var regainRe = regexp.MustCompile(`(?i)regain access on (\d{4}-\d{2}-\d{2})(?: at (\d{2}:\d{2}))?`)

// ClassifyHTTP says whether an error response means a limit is used up: an
// empty balance (402; Anthropic's 400 "credit balance is too low"; OpenAI's
// 429 insufficient_quota), or a rate limit whose Retry-After is too long to
// wait out. It returns nil for a busy server or a bad request.
func ClassifyHTTP(status int, h http.Header, body string, now time.Time) *LimitError {
	b := strings.ToLower(body)
	credit := false
	switch {
	case status == http.StatusPaymentRequired:
		credit = true
	case strings.Contains(b, "insufficient_quota"), strings.Contains(b, "exceeded your current quota"),
		strings.Contains(b, "credit balance is too low"), strings.Contains(b, "insufficient balance"),
		strings.Contains(b, "insufficient credits"), strings.Contains(b, "requires more credits"):
		credit = status == 0 || status == http.StatusBadRequest || status == http.StatusTooManyRequests || status == http.StatusForbidden || status == http.StatusUnauthorized
	}
	// Anthropic's monthly spend cap: a 429 (error_code enforced_spend_limit_reached,
	// no Retry-After) or, for a cap the owner set, a 400, both saying when access returns.
	if strings.Contains(b, "enforced_spend_limit_reached") || strings.Contains(b, "you have reached your api usage limits") ||
		strings.Contains(b, "you have reached your specified") {
		le := &LimitError{Window: WindowSpend, Detail: strings.TrimSpace(body), Limits: HeaderLimits(h, now)}
		if m := regainRe.FindStringSubmatch(body); m != nil {
			at := m[1] + " " + "00:00"
			if m[2] != "" {
				at = m[1] + " " + m[2]
			}
			if t, err := time.Parse("2006-01-02 15:04", at); err == nil && t.After(now) {
				le.ResetsAt = t
			}
		}
		return le
	}
	if credit {
		return &LimitError{Credit: true, Window: WindowCredits, Detail: strings.TrimSpace(body), Limits: HeaderLimits(h, now)}
	}
	if status == http.StatusTooManyRequests {
		if wait := retryAfter(h, now); wait > LongWait {
			return &LimitError{Window: WindowRequests, ResetsAt: now.Add(wait), Detail: strings.TrimSpace(body), Limits: HeaderLimits(h, now)}
		}
	}
	return nil
}

func retryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
		return time.Duration(f * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

// WindowList is l.Windows, safe on nil.
func (l *Limits) WindowList() []Window {
	if l == nil {
		return nil
	}
	return l.Windows
}

// CreditsOf is l.Credits, safe on nil.
func (l *Limits) CreditsOf() *Credits {
	if l == nil {
		return nil
	}
	return l.Credits
}
