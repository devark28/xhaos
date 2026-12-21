package openai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/llm"
)

func turn() llm.Turn {
	return llm.Turn{Model: "m", Messages: []llm.Message{{Role: "user", Text: "hi"}}}
}

// OpenAI-style answer: x-ratelimit headers on the response, usage in the last chunk.
func TestRateLimitHeadersAndUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-ratelimit-limit-requests", "500")
		w.Header().Set("x-ratelimit-remaining-requests", "490")
		w.Header().Set("x-ratelimit-reset-requests", "120ms")
		w.Header().Set("x-ratelimit-limit-tokens", "200000")
		w.Header().Set("x-ratelimit-remaining-tokens", "50000")
		w.Header().Set("x-ratelimit-reset-tokens", "6m0s")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":60}}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	before := time.Now()
	res, err := Adapter{}.Stream(context.Background(), llm.Credentials{APIKey: "k", BaseURL: srv.URL}, turn(), func(string) {})
	if err != nil || res.InputTokens != 100 || res.CacheReadTokens != 60 || res.OutputTokens != 5 {
		t.Fatalf("%+v %v", res, err)
	}
	req, tok := res.Limits.Window(llm.WindowRequests), res.Limits.Window(llm.WindowTokens)
	if req == nil || tok == nil || *req.Utilization < 0.0199 || *req.Utilization > 0.0201 || *tok.Utilization != 0.75 {
		t.Fatalf("limits %+v", res.Limits)
	}
	if d := tok.ResetsAt.Sub(before); d < 5*time.Minute+50*time.Second || d > 6*time.Minute+10*time.Second {
		t.Fatalf("tokens reset in %v", d)
	}
}

// OpenRouter reports what the call cost, and cache writes, in usage.
func TestOpenRouterUsageCost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":50,\"cost\":0.00123,\"prompt_tokens_details\":{\"cached_tokens\":400,\"cache_write_tokens\":100}}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	res, err := Adapter{}.Stream(context.Background(), llm.Credentials{BaseURL: srv.URL}, turn(), func(string) {})
	if err != nil || res.CostUSD == nil || *res.CostUSD != 0.00123 || res.CacheReadTokens != 400 || res.CacheWriteTokens != 100 {
		t.Fatalf("%+v %v", res, err)
	}
	if res.Limits != nil {
		t.Fatalf("limits from no headers: %+v", res.Limits)
	}
}

// DeepSeek: 402 Insufficient Balance is a used-up limit, not retried.
func TestDeepSeekInsufficientBalance(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusPaymentRequired)
		fmt.Fprint(w, `{"error":{"message":"Insufficient Balance","type":"unknown_error","param":null,"code":"invalid_request_error"}}`)
	}))
	defer srv.Close()
	_, err := Adapter{}.Stream(context.Background(), llm.Credentials{APIKey: "k", BaseURL: srv.URL}, turn(), func(string) {})
	le, ok := llm.AsLimit(err)
	if !ok || !le.Credit || calls != 1 {
		t.Fatalf("err %v, limit %+v, calls %d", err, le, calls)
	}
}

// OpenAI: 429 insufficient_quota is out of credit; a plain 429 is a rate limit
// to retry; a 429 that asks for a long wait is a limit.
func TestQuotaAnd429(t *testing.T) {
	for _, c := range []struct {
		name, body, retryAfter string
		limit, credit          bool
	}{
		{"quota", `{"error":{"message":"You exceeded your current quota, please check your plan and billing details.","type":"insufficient_quota","code":"insufficient_quota"}}`, "", true, true},
		{"daily", `{"error":{"message":"Rate limit reached for requests per day"}}`, "7200", true, false},
		{"openrouter credits", `{"error":{"message":"This request requires more credits, or fewer max_tokens.","code":402}}`, "", true, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.retryAfter != "" {
				w.Header().Set("Retry-After", c.retryAfter)
			}
			code := http.StatusTooManyRequests
			if c.name == "openrouter credits" {
				code = http.StatusPaymentRequired
			}
			w.WriteHeader(code)
			fmt.Fprint(w, c.body)
		}))
		_, err := Adapter{}.Stream(context.Background(), llm.Credentials{BaseURL: srv.URL}, turn(), func(string) {})
		srv.Close()
		le, ok := llm.AsLimit(err)
		if ok != c.limit || (ok && le.Credit != c.credit) {
			t.Errorf("%s: err %v, limit %+v", c.name, err, le)
		}
		if c.name == "daily" && ok && time.Until(le.ResetsAt) < time.Hour {
			t.Errorf("daily resets %v", le.ResetsAt)
		}
	}
}

// The same words inside an SSE error event (OpenRouter sends errors that way
// once the stream has started).
func TestQuotaErrorInsideTheStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"error\":{\"message\":\"Insufficient credits\",\"code\":402}}\n\n")
	}))
	defer srv.Close()
	_, err := Adapter{}.Stream(context.Background(), llm.Credentials{BaseURL: srv.URL}, turn(), func(string) {})
	if le, ok := llm.AsLimit(err); !ok || !le.Credit {
		t.Fatalf("err %v", err)
	}
}
