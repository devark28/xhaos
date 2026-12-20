package llm

import (
	"math"
	"net/http"
	"testing"
	"time"
)

var now0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func TestClassifyHTTP(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		header http.Header
		body   string
		want   string // "", "credit", "spend", "window"
		reset  time.Time
	}{
		{"deepseek empty balance", 402, nil, `{"error":{"message":"Insufficient Balance","type":"unknown_error"}}`, "credit", time.Time{}},
		{"openrouter no credits", 402, nil, `{"error":{"code":402,"message":"Insufficient credits. Add more using https://openrouter.ai/credits"}}`, "credit", time.Time{}},
		{"openai quota", 429, nil, `{"error":{"message":"You exceeded your current quota, please check your plan","type":"insufficient_quota"}}`, "credit", time.Time{}},
		{"anthropic credit", 400, nil, `{"error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`, "credit", time.Time{}},
		{"anthropic spend cap", 429, nil, `{"type":"error","error":{"type":"rate_limit_error","message":"You have reached your API usage limits: your organization has crossed its monthly API usage threshold. You will regain access on 2027-01-01 at 00:00 UTC.","details":{"error_code":"enforced_spend_limit_reached"}}}`, "spend", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"anthropic own cap", 400, nil, `{"error":{"type":"invalid_request_error","message":"You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC."}}`, "spend", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"rate limit, short wait", 429, http.Header{"Retry-After": {"20"}}, `{"error":{"type":"rate_limit_error"}}`, "", time.Time{}},
		{"rate limit, long wait", 429, http.Header{"Retry-After": {"7200"}}, `{"error":{"type":"rate_limit_error"}}`, "window", now0.Add(2 * time.Hour)},
		{"busy server", 529, nil, `{"error":{"type":"overloaded_error"}}`, "", time.Time{}},
		{"bad request", 400, nil, `{"error":{"message":"model does not exist"}}`, "", time.Time{}},
	} {
		le := ClassifyHTTP(c.status, c.header, c.body, now0)
		got := ""
		switch {
		case le == nil:
		case le.Credit:
			got = "credit"
		case le.Window == WindowSpend:
			got = "spend"
		default:
			got = "window"
		}
		if got != c.want {
			t.Errorf("%s: classified %q, want %q (%+v)", c.name, got, c.want, le)
			continue
		}
		if le != nil && !le.ResetsAt.Equal(c.reset) {
			t.Errorf("%s: resets %v, want %v", c.name, le.ResetsAt, c.reset)
		}
	}
}

func TestHeaderLimitsFromBothFamilies(t *testing.T) {
	l := HeaderLimits(http.Header{
		"Anthropic-Ratelimit-Requests-Limit": {"1000"}, "Anthropic-Ratelimit-Requests-Remaining": {"900"}, "Anthropic-Ratelimit-Requests-Reset": {"2026-12-20T12:00:30Z"},
		"X-Ratelimit-Limit-Tokens": {"100000"}, "X-Ratelimit-Remaining-Tokens": {"25000"}, "X-Ratelimit-Reset-Tokens": {"6m0s"},
	}, now0)
	r, k := l.Window("requests"), l.Window("tokens")
	if r == nil || math.Abs(*r.Utilization-0.1) > 1e-9 || !r.ResetsAt.Equal(now0.Add(30*time.Second)) {
		t.Fatalf("requests %+v", r)
	}
	if k == nil || math.Abs(*k.Utilization-0.75) > 1e-9 || !k.ResetsAt.Equal(now0.Add(6*time.Minute)) {
		t.Fatalf("tokens %+v", k)
	}
	if HeaderLimits(http.Header{"Content-Type": {"x"}}, now0) != nil {
		t.Fatal("no rate-limit headers must give nil")
	}
}
