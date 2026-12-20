package retry_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/llm/openai"
	"github.com/devark28/xhaos/app/llm/retry"
)

// fast shortens the backoff, so a retried call costs milliseconds. The policy
// itself (base, cap, attempts) is unchanged.
func fast(t *testing.T) {
	t.Helper()
	retry.ShortenForTest(t, 5*time.Millisecond)
}

// sse is a minimal OpenAI-compatible streamed reply.
const sse = `data: {"choices":[{"delta":{"content":"Hello"}}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`

// adapter is a scripted inner adapter: it runs f for the attempt it is given
// and records the attempts.
type adapter struct {
	mu       sync.Mutex
	attempts int
	fresh    []bool
	f        func(n int) (llm.Result, error)
}

func (a *adapter) Kind() string { return "fake" }

func (a *adapter) Stream(ctx context.Context, _ llm.Credentials, _ llm.Turn, _ func(string)) (llm.Result, error) {
	a.mu.Lock()
	a.attempts++
	n := a.attempts
	a.fresh = append(a.fresh, retry.FreshConn(ctx))
	a.mu.Unlock()
	return a.f(n)
}

func (a *adapter) Models(context.Context, llm.Credentials) ([]string, error) {
	return []string{"m"}, nil
}

func (a *adapter) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attempts
}

func TestRetriesUntilItSucceeds(t *testing.T) {
	fast(t)
	var notes []retry.Note
	a := &adapter{f: func(n int) (llm.Result, error) {
		if n == 1 {
			return llm.Result{}, fmt.Errorf("Post %q: read tcp 10.0.0.2:53412->10.0.0.3:443: read: connection reset by peer", "https://api.example/v1/chat/completions")
		}
		return llm.Result{Text: "ok"}, nil
	}}
	ctx := retry.WithReporter(context.Background(), func(n retry.Note) { notes = append(notes, n) })
	res, err := retry.New(a).Stream(ctx, llm.Credentials{}, llm.Turn{Model: "m"}, nil)
	if err != nil || res.Text != "ok" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if a.count() != 2 {
		t.Fatalf("attempts = %d, want 2", a.count())
	}
	if len(notes) != 1 || notes[0].Attempt != 1 || notes[0].Max != retry.MaxAttempts || notes[0].Reason != "connection reset" {
		t.Fatalf("notes = %+v", notes)
	}
	// The retry after a broken connection does not reuse one from the pool.
	if a.fresh[0] || !a.fresh[1] {
		t.Fatalf("fresh connections = %v, want the second attempt to open its own", a.fresh)
	}
}

func TestGivesUpAfterMaxAttempts(t *testing.T) {
	fast(t)
	a := &adapter{f: func(int) (llm.Result, error) { return llm.Result{}, io.ErrUnexpectedEOF }}
	_, err := retry.New(a).Stream(context.Background(), llm.Credentials{}, llm.Turn{Model: "m"}, nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("error = %v", err)
	}
	if a.count() != retry.MaxAttempts {
		t.Fatalf("attempts = %d, want %d", a.count(), retry.MaxAttempts)
	}
}

func TestRejectedRequestIsNotRetried(t *testing.T) {
	fast(t)
	for _, code := range []int{400, 401, 403, 404} {
		a := &adapter{f: func(int) (llm.Result, error) {
			return llm.Result{}, &retry.StatusError{Code: code, Err: fmt.Errorf("%d rejected", code)}
		}}
		if _, err := retry.New(a).Stream(context.Background(), llm.Credentials{}, llm.Turn{Model: "m"}, nil); err == nil {
			t.Fatalf("%d: expected an error", code)
		}
		if a.count() != 1 {
			t.Fatalf("%d: attempts = %d, want 1", code, a.count())
		}
	}
}

func TestCancelledContextIsNotRetried(t *testing.T) {
	fast(t)
	ctx, cancel := context.WithCancel(context.Background())
	a := &adapter{f: func(int) (llm.Result, error) {
		cancel() // the owner stops the turn
		return llm.Result{}, context.Canceled
	}}
	if _, err := retry.New(a).Stream(ctx, llm.Credentials{}, llm.Turn{Model: "m"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
	if a.count() != 1 {
		t.Fatalf("attempts = %d, want 1", a.count())
	}
}

func TestStatusClassification(t *testing.T) {
	busy := []int{429, 500, 502, 503, 504, 408}
	for _, code := range busy {
		if _, ok := retry.Transient(&retry.StatusError{Code: code, Err: errors.New("x")}); !ok {
			t.Errorf("%d should be retried", code)
		}
	}
	texts := []string{"read tcp: connection reset by peer", "unexpected EOF", "http2: server sent GOAWAY and closed",
		"stream error: stream ID 3; INTERNAL_ERROR", "i/o timeout", "connection refused", "overloaded_error",
		"no capacity available", "503: No capacity available for model"}
	for _, text := range texts {
		if _, ok := retry.Transient(errors.New(text)); !ok {
			t.Errorf("%q should be retried", text)
		}
	}
	// Neither a rejected request whose text looks transient, nor a prompt the
	// harness has to compact, is retried.
	for _, text := range []string{"400: invalid_request_error: connection reset", "prompt is too long: 210000 tokens", "401 invalid x-api-key"} {
		if _, ok := retry.Transient(errors.New(text)); ok {
			t.Errorf("%q must not be retried", text)
		}
	}
}

func TestDelayIsExponentialCappedAndJittered(t *testing.T) {
	for attempt, ceiling := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 9: retry.MaxDelay} {
		seen := map[time.Duration]bool{}
		for range 200 {
			d := retry.Delay(attempt, 0)
			if d < 0 || d > ceiling {
				t.Fatalf("attempt %d: delay %s outside [0, %s]", attempt, d, ceiling)
			}
			seen[d] = true
		}
		if len(seen) < 2 {
			t.Fatalf("attempt %d: jitter produced one value only", attempt)
		}
	}
	if got := retry.Delay(1, 7*time.Second); got != 7*time.Second {
		t.Fatalf("Retry-After was ignored: %s", got)
	}
}

func TestParseRetryAfter(t *testing.T) {
	h := http.Header{}
	if got := retry.ParseRetryAfter(h); got != 0 {
		t.Fatalf("absent header = %s", got)
	}
	h.Set("Retry-After", "3")
	if got := retry.ParseRetryAfter(h); got != 3*time.Second {
		t.Fatalf("seconds = %s", got)
	}
	h.Set("Retry-After", time.Now().Add(4*time.Second).UTC().Format(http.TimeFormat))
	if got := retry.ParseRetryAfter(h); got <= 2*time.Second || got > 4*time.Second {
		t.Fatalf("http date = %s", got)
	}
	h.Set("Retry-After", "later")
	if got := retry.ParseRetryAfter(h); got != 0 {
		t.Fatalf("garbage = %s", got)
	}
}

// resetServer answers the first request by resetting the connection, then
// behaves like a provider.
func resetServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if hits.Add(1) == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				if tcp, ok := conn.(*net.TCPConn); ok {
					_ = tcp.SetLinger(0) // RST, as a reset peer sends
				}
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// openaiAdapter is the real HTTP adapter, so a test covers the transport, the
// status mapping and the retry together.
func openaiAdapter() llm.Adapter { return retry.New(openai.Adapter{}) }

func TestConnectionResetIsRetriedOnAFreshConnection(t *testing.T) {
	fast(t)
	srv, hits := resetServer(t)
	var deltas []string
	res, err := openaiAdapter().Stream(context.Background(), llm.Credentials{BaseURL: srv.URL + "/v1"},
		llm.Turn{Model: "m", Messages: []llm.Message{{Role: "user", Text: "hi"}}},
		func(s string) { deltas = append(deltas, s) })
	if err != nil || res.Text != "Hello" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("requests = %d, want 2", hits.Load())
	}
	if strings.Join(deltas, "") != "Hello" {
		t.Fatalf("deltas = %v", deltas)
	}
}

func TestServiceUnavailableThenOK(t *testing.T) {
	fast(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":{"message":"overloaded"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	t.Cleanup(srv.Close)
	res, err := openaiAdapter().Stream(context.Background(), llm.Credentials{BaseURL: srv.URL + "/v1"}, llm.Turn{Model: "m"}, nil)
	if err != nil || res.Text != "Hello" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("requests = %d, want 2", hits.Load())
	}
}

func TestRateLimitHonoursRetryAfter(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "0") // "0" is no wait at all: no header, no delay
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"slow down"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	t.Cleanup(srv.Close)
	start := time.Now()
	res, err := openaiAdapter().Stream(context.Background(), llm.Credentials{BaseURL: srv.URL + "/v1"}, llm.Turn{Model: "m"}, nil)
	if err != nil || res.Text != "Hello" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("requests = %d, want 2", hits.Load())
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("a Retry-After of 0 waited %s", took)
	}
}

func TestBadRequestIsNotRetried(t *testing.T) {
	fast(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"model does not exist"}}`)
	}))
	t.Cleanup(srv.Close)
	_, err := openaiAdapter().Stream(context.Background(), llm.Credentials{BaseURL: srv.URL + "/v1"}, llm.Turn{Model: "m"}, nil)
	if err == nil || !strings.Contains(err.Error(), "model does not exist") {
		t.Fatalf("error = %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("requests = %d, want 1 (a 400 must not be retried)", hits.Load())
	}
}

// A stream cut off without its final chunk is a dropped connection, not a
// short answer: it is retried, and the restart is reported so the owner's
// draft of the first attempt can be cleared.
func TestStreamCutMidReplyIsRetriedAndReported(t *testing.T) {
	fast(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if hits.Add(1) == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
			w.(http.Flusher).Flush() // the half-reply must reach the client before the drop
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close() // the reply stops mid-word, no [DONE]
			}
			return
		}
		fmt.Fprint(w, sse)
	}))
	t.Cleanup(srv.Close)
	var notes []retry.Note
	ctx := retry.WithReporter(context.Background(), func(n retry.Note) { notes = append(notes, n) })
	res, err := openaiAdapter().Stream(ctx, llm.Credentials{BaseURL: srv.URL + "/v1"}, llm.Turn{Model: "m"}, nil)
	if err != nil || res.Text != "Hello" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if hits.Load() != 2 || len(notes) != 1 || !notes[0].Restarted {
		t.Fatalf("requests = %d, notes = %+v", hits.Load(), notes)
	}
	if notes[0].Reason != "connection closed" {
		t.Fatalf("reason = %q", notes[0].Reason)
	}
}

// "no capacity available" arrives as text, with no status to go by: it is a
// busy provider, so the call is tried again instead of ending the turn.
func TestNoCapacityIsRetried(t *testing.T) {
	fast(t)
	a := &adapter{f: func(n int) (llm.Result, error) {
		if n < 3 {
			return llm.Result{}, errors.New("no capacity available")
		}
		return llm.Result{Text: "ok"}, nil
	}}
	res, err := retry.New(a).Stream(context.Background(), llm.Credentials{}, llm.Turn{Model: "m"}, nil)
	if err != nil || res.Text != "ok" || a.count() != 3 {
		t.Fatalf("result = %+v, %v after %d attempts", res, err, a.count())
	}
}

func TestModelsIsRetriedToo(t *testing.T) {
	fast(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
	}))
	t.Cleanup(srv.Close)
	ids, err := openaiAdapter().Models(context.Background(), llm.Credentials{BaseURL: srv.URL + "/v1"})
	if err != nil || len(ids) != 1 || ids[0] != "m" {
		t.Fatalf("models = %v, %v", ids, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("requests = %d, want 2", hits.Load())
	}
}

// The wrapper keeps a keyless kind and a verified login visible to the
// provider store, which decides whether a key is needed.
func TestWrapperKeepsOptionalBehaviour(t *testing.T) {
	wrapped := retry.New(keyless{})
	k, ok := wrapped.(interface{ KeyOptional() bool })
	if !ok || !k.KeyOptional() {
		t.Fatal("KeyOptional was lost by the wrapper")
	}
	if _, ok := wrapped.(interface{ Verified(llm.Credentials) string }); ok {
		t.Fatal("an adapter without Verified gained one")
	}
	v, ok := retry.New(verifiedOnly{}).(interface{ Verified(llm.Credentials) string })
	if !ok || v.Verified(llm.Credentials{}) != "signed in" {
		t.Fatal("Verified was lost by the wrapper")
	}
}

type keyless struct{}

func (keyless) Kind() string      { return "local" }
func (keyless) KeyOptional() bool { return true }
func (keyless) Stream(context.Context, llm.Credentials, llm.Turn, func(string)) (llm.Result, error) {
	return llm.Result{}, nil
}
func (keyless) Models(context.Context, llm.Credentials) ([]string, error) { return nil, nil }

type verifiedOnly struct{ keyless }

func (verifiedOnly) Verified(llm.Credentials) string { return "signed in" }

// The retry after a broken connection must not land on the connection that
// broke: every agent shares one pool, so reusing it would fail them together.
func TestRetryUsesADifferentConnection(t *testing.T) {
	fast(t)
	var mu sync.Mutex
	var addrs []string
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		hits++
		n := hits
		addrs = append(addrs, r.RemoteAddr)
		mu.Unlock()
		if n == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	t.Cleanup(srv.Close)
	if _, err := openaiAdapter().Stream(context.Background(), llm.Credentials{BaseURL: srv.URL + "/v1"}, llm.Turn{Model: "m"}, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(addrs) != 2 || addrs[0] == addrs[1] {
		t.Fatalf("requests came from %v; the retry reused the broken connection", addrs)
	}
}

// An answer that says "busy" leaves the connection good, so the retry keeps
// using it: a fresh connection per attempt would cost a handshake every time.
func TestRetryAfter503KeepsTheConnection(t *testing.T) {
	fast(t)
	var mu sync.Mutex
	var addrs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		addrs = append(addrs, r.RemoteAddr)
		n := len(addrs)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	t.Cleanup(srv.Close)
	if _, err := openaiAdapter().Stream(context.Background(), llm.Credentials{BaseURL: srv.URL + "/v1"}, llm.Turn{Model: "m"}, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(addrs) != 2 || addrs[0] != addrs[1] {
		t.Fatalf("requests came from %v; a 503 opened a new connection", addrs)
	}
}
