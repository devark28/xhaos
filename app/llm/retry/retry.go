// Package retry makes model calls survive failures that pass: a connection
// dropped under a request, a provider that is briefly busy, a stream cut in
// the middle. A call is tried again with exponential backoff and full jitter,
// and an attempt that follows a connection-level failure opens a fresh
// connection, so a broken connection shared by every running agent is not
// reused by all of them.
//
// It wraps another adapter, so every call path (an agent's turn, a
// compaction, a title, a side question) gets the same policy without
// repeating it: see [New].
package retry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/devark28/xhaos/app/llm"
)

// The retry policy, in one place.
const (
	// MaxAttempts counts the first call: a model call is made at most this
	// often before its error is given to the caller.
	MaxAttempts = 6
	// Budget bounds the waits between attempts, never a single attempt: a
	// model may legitimately take minutes to answer, and cutting it short
	// would throw the work away.
	Budget = 2 * time.Minute
	// BaseDelay is the longest first wait; every later wait doubles, up to
	// MaxDelay.
	BaseDelay = time.Second
	// Factor is how much each wait grows.
	Factor = 2
	// MaxDelay caps the exponential wait (a Retry-After may ask for longer;
	// Budget is what refuses it).
	MaxDelay = 30 * time.Second
)

// backoffBase is BaseDelay, shortened by tests so they do not wait a second
// for each attempt.
var backoffBase = BaseDelay

// Delay is how long to wait before the attempt after attempt n (1-based):
// exponential, capped, and then reduced by full jitter, so six agents failing
// on one reset do not come back in lockstep. A provider's Retry-After wins.
func Delay(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}
	d := float64(backoffBase) * math.Pow(Factor, float64(max(attempt, 1)-1))
	if d > float64(MaxDelay) {
		d = float64(MaxDelay)
	}
	return time.Duration(rand.Int64N(int64(d) + 1))
}

// StatusError is an error response from a provider: it keeps the HTTP status
// (and how long the provider asked us to wait) so a retry can tell a busy
// server from a rejected request. Its message is the provider's own.
type StatusError struct {
	Code       int
	RetryAfter time.Duration
	Err        error
}

func (e *StatusError) Error() string { return e.Err.Error() }
func (e *StatusError) Unwrap() error { return e.Err }

// ParseRetryAfter reads a Retry-After header: seconds, or an HTTP date.
func ParseRetryAfter(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs * float64(time.Second))
	}
	if at, err := http.ParseTime(v); err == nil {
		if d := time.Until(at); d > 0 {
			return d
		}
	}
	return 0
}

// transientStatus are the answers that say "not now" rather than "not ever".
var transientStatus = map[int]bool{
	http.StatusRequestTimeout:      true,
	http.StatusTooManyRequests:     true,
	http.StatusInternalServerError: true,
	http.StatusBadGateway:          true,
	http.StatusServiceUnavailable:  true,
	http.StatusGatewayTimeout:      true,
}

// fatalHints are what must never be retried, whatever else the message says:
// the request itself is the problem (the harness compacts a too-long prompt).
var fatalHints = []string{
	"prompt is too long", "context_length_exceeded", "maximum context length",
	"context length", "too many tokens", "context window",
	"invalid_request", "invalid api key", "invalid x-api-key",
	"authentication", "permission denied", "not found",
}

// transientHints are connection and stream failures, plus the provider-side
// "try later" messages that arrive without a usable status (a mid-stream
// error event, a proxy's text).
var transientHints = []string{
	"connection reset", "reset by peer", "broken pipe", "connection refused",
	"connection closed", "server closed idle connection", "unexpected eof",
	"transport connection broken", "use of closed network connection",
	"i/o timeout", "tls handshake timeout", "temporarily unavailable",
	"no such host", "http2:", "goaway", "stream error", "overloaded",
	"rate limit", "rate_limit", "internal server error", "bad gateway",
	"service unavailable", "gateway timeout",
	// A provider with no room right now (OpenRouter says it in these words,
	// with no status code to go by).
	"no capacity", "at capacity", "capacity available", "server busy",
	"no healthy upstream", "try again later", "temporarily unable",
}

// Transient reports whether err is worth another attempt, and how long the
// provider asked us to wait first.
func Transient(err error) (time.Duration, bool) {
	if err == nil {
		return 0, false
	}
	// The owner stopped the turn, or a caller's own limit ran out: never
	// retried.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 0, false
	}
	// A used-up limit does not pass in a few seconds: waiting here would only
	// hold the agent. The runner stops it with a message and the reset time.
	if _, ok := llm.AsLimit(err); ok {
		return 0, false
	}
	var se *StatusError
	if errors.As(err, &se) {
		if transientStatus[se.Code] {
			return se.RetryAfter, true
		}
		// A rejected request is not retried even if its text looks transient.
		return 0, false
	}
	// A connection that failed under the request: there was no answer.
	for _, target := range []error{syscall.ECONNRESET, syscall.ECONNREFUSED, syscall.ECONNABORTED, syscall.EPIPE, io.EOF, io.ErrUnexpectedEOF} {
		if errors.Is(err, target) {
			return 0, true
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return 0, true
	}
	return 0, byMessage(err.Error())
}

// byMessage classifies an error by what it says, for the failures that reach
// us as text: a wrapped socket error, a stream cut by a proxy, a provider's
// own "overloaded" event.
func byMessage(msg string) bool {
	s := strings.ToLower(msg)
	for _, hint := range fatalHints {
		if strings.Contains(s, hint) {
			return false
		}
	}
	for _, hint := range transientHints {
		if strings.Contains(s, hint) {
			return true
		}
	}
	return false
}

// ShortReason names err in a few words, for a note the owner reads while a
// call is being retried.
func ShortReason(err error) string {
	var se *StatusError
	if errors.As(err, &se) {
		switch {
		case se.Code == http.StatusTooManyRequests:
			return "rate limited"
		case transientStatus[se.Code]:
			return fmt.Sprintf("server error %d", se.Code)
		}
	}
	s := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, syscall.ECONNRESET) || strings.Contains(s, "connection reset") || strings.Contains(s, "reset by peer"):
		return "connection reset"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), strings.Contains(s, "unexpected eof"), strings.Contains(s, "connection closed"):
		return "connection closed"
	case strings.Contains(s, "goaway"), strings.Contains(s, "http2:"):
		return "connection closed (HTTP/2)"
	case strings.Contains(s, "overloaded"):
		return "provider overloaded"
	case strings.Contains(s, "rate limit"), strings.Contains(s, "rate_limit"):
		return "rate limited"
	case strings.Contains(s, "timeout"), strings.Contains(s, "timed out"):
		return "timed out"
	case strings.Contains(s, "connection refused"):
		return "connection refused"
	case strings.Contains(s, "no such host"):
		return "host not found"
	}
	text := strings.TrimSpace(err.Error())
	for _, prefix := range []string{"Post ", "Get ", "stream ended early: "} {
		text = strings.TrimPrefix(text, prefix)
	}
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	if len(text) > 60 {
		text = text[:60] + "…"
	}
	return text
}

// Note is one attempt that failed and will be tried again.
type Note struct {
	Attempt int           // the attempt that failed (1-based)
	Max     int           // the attempts allowed in all
	Wait    time.Duration // how long the next attempt waits
	Reason  string        // ShortReason of the failure
	// Restarted says the call had already shown part of its reply, so what
	// the owner sees must be cleared before the new attempt streams.
	Restarted bool
}

// Reporter receives a Note for every retry of a call made with its context.
type Reporter func(Note)

// WithReporter attaches fn to ctx, so a call made with it reports its retries
// (the harness turns them into a short system note).
func WithReporter(ctx context.Context, fn Reporter) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, reporterKey, fn)
}

type ctxKey int

const (
	attemptKey ctxKey = iota
	reporterKey
)

// attempt is what one attempt of a call needs to know.
type attempt struct {
	n     int
	fresh bool // do not reuse a pooled connection
}

func withAttempt(ctx context.Context, n int, fresh bool) context.Context {
	return context.WithValue(ctx, attemptKey, attempt{n: n, fresh: fresh})
}

// FreshConn reports whether this attempt should open a new connection instead
// of reusing a pooled one. It is set for the attempt after a connection-level
// failure: a connection that broke under one agent's call is broken for the
// others sharing it too, so it must not be handed out again.
func FreshConn(ctx context.Context) bool {
	a, _ := ctx.Value(attemptKey).(attempt)
	return a.fresh
}

// Adapter retries another adapter's calls. It is what the server registers for
// every provider kind, so a dropped connection costs a wait, not a turn.
type Adapter struct{ inner llm.Adapter }

// New wraps inner, keeping whatever optional behaviour it has (a keyless
// kind, a verified login) visible to the provider store.
func New(inner llm.Adapter) llm.Adapter {
	w := Adapter{inner: inner}
	_, keyless := inner.(interface{ KeyOptional() bool })
	_, verifiable := inner.(verifier)
	switch {
	case keyless && verifiable:
		return withBoth{withKeyOptional{w}}
	case keyless:
		return withKeyOptional{w}
	case verifiable:
		return withVerified{w}
	}
	return w
}

// verifier says what a passing Test checked, for these credentials.
type verifier interface {
	Verified(llm.Credentials) string
}

type withKeyOptional struct{ Adapter }

func (a withKeyOptional) KeyOptional() bool {
	return a.inner.(interface{ KeyOptional() bool }).KeyOptional()
}

type withVerified struct{ Adapter }

func (a withVerified) Verified(creds llm.Credentials) string {
	return a.inner.(verifier).Verified(creds)
}

type withBoth struct{ withKeyOptional }

func (a withBoth) Verified(creds llm.Credentials) string {
	return a.inner.(verifier).Verified(creds)
}

func (a Adapter) Kind() string { return a.inner.Kind() }

// Stream runs one model turn, retrying transient failures. A stream that had
// already sent text starts over; nothing of it is kept, and no tool call of a
// finished stream has been run yet, so a restart cannot run one twice.
func (a Adapter) Stream(ctx context.Context, creds llm.Credentials, turn llm.Turn, onDelta func(string)) (llm.Result, error) {
	var res llm.Result
	emitted := false
	err := a.call(ctx, func(ctx context.Context) error {
		emitted = false
		var err error
		res, err = a.inner.Stream(ctx, creds, turn, func(text string) {
			emitted = true
			if onDelta != nil {
				onDelta(text)
			}
		})
		return err
	}, func() bool { return emitted })
	if err != nil {
		return llm.Result{}, err
	}
	return res, nil
}

// Models lists a provider's models, retrying transient failures (it doubles as
// a key check, so "Settings → Providers → Test" survives a busy provider).
func (a Adapter) Models(ctx context.Context, creds llm.Credentials) ([]string, error) {
	var ids []string
	err := a.call(ctx, func(ctx context.Context) error {
		var err error
		ids, err = a.inner.Models(ctx, creds)
		return err
	}, nil)
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// call runs one model call under the policy above: transient failures are
// retried until MaxAttempts or Budget is reached, everything else is returned
// at once.
func (a Adapter) call(ctx context.Context, op func(context.Context) error, emitted func() bool) error {
	start := time.Now()
	fresh := false
	for n := 1; ; n++ {
		if err := ctx.Err(); err != nil {
			return err // the owner stopped the turn
		}
		err := op(withAttempt(ctx, n, fresh))
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
		after, transient := Transient(err)
		if !transient || n >= MaxAttempts {
			return err
		}
		wait := Delay(n, after)
		if time.Since(start)+wait > Budget {
			return err // another attempt would not start in time
		}
		note := Note{Attempt: n, Max: MaxAttempts, Wait: wait, Reason: ShortReason(err)}
		if emitted != nil && emitted() {
			note.Restarted = true
		}
		slog.Warn("model call failed, retrying", "kind", a.inner.Kind(), "reason", note.Reason,
			"attempt", note.Attempt, "of", MaxAttempts, "wait", wait)
		if fn, ok := ctx.Value(reporterKey).(Reporter); ok && fn != nil {
			fn(note)
		}
		if !sleep(ctx, wait) {
			return err
		}
		// A connection that broke is not handed out again, to this attempt
		// or to the other agents waiting on the same pool.
		fresh = !isStatus(err)
	}
}

// isStatus reports whether err is a provider answer, so the connection under
// it is still good.
func isStatus(err error) bool {
	var se *StatusError
	return errors.As(err, &se)
}

// sleep waits d, and reports whether it got there (false: ctx ended first).
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
