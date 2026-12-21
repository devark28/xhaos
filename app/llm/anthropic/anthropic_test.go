package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devark28/xhaos/app/llm"
)

const sse = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"cache_read_input_tokens":300,"cache_creation_input_tokens":40,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-abc"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":" world"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":7}}

event: message_stop
data: {"type":"message_stop"}

`

func fakeAPI(t *testing.T) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The SDK sends the key as a bearer token; accept x-api-key too.
		if r.Header.Get("Authorization") != "Bearer sk-test" && r.Header.Get("X-Api-Key") != "sk-test" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
			return
		}
		switch r.URL.Path {
		case "/v1/messages":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(body))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, sse)
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"claude-opus-5-5","type":"model","display_name":"Claude Opus 5.5","created_at":"2026-01-01T00:00:00Z"}],"has_more":false,"first_id":"claude-opus-5-5","last_id":"claude-opus-5-5"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

func TestStreamThenReplayVerbatim(t *testing.T) {
	srv, bodies := fakeAPI(t)
	creds := llm.Credentials{APIKey: "sk-test", BaseURL: srv.URL}
	a := Adapter{}
	var deltas []string
	turn := llm.Turn{Model: "claude-opus-5-5", System: "You are agent #1.", Messages: []llm.Message{{Role: "user", Text: "Hi"}}}
	res, err := a.Stream(context.Background(), creds, turn, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Hello world" || strings.Join(deltas, "") != "Hello world" || res.StopReason != "end_turn" || res.OutputTokens != 7 {
		t.Fatalf("result = %+v, deltas %q", res, deltas)
	}
	if !strings.Contains(string(res.Raw), "sig-abc") {
		t.Fatalf("raw reply lost the thinking signature: %s", res.Raw)
	}
	first := (*bodies)[0]
	for _, want := range []string{`"model":"claude-opus-5-5"`, `"stream":true`, `"effort":"high"`, `You are agent #1.`} {
		if !strings.Contains(first, want) {
			t.Errorf("first request missing %s: %s", want, first)
		}
	}

	turn.Messages = append(turn.Messages,
		llm.Message{Role: "assistant", Text: res.Text, RawKind: Kind, Raw: res.Raw},
		llm.Message{Role: "user", Text: "And then?"})
	if _, err := a.Stream(context.Background(), creds, turn, nil); err != nil {
		t.Fatal(err)
	}
	second := (*bodies)[1]
	if !strings.Contains(second, `"signature":"sig-abc"`) || !strings.Contains(second, `"type":"thinking"`) {
		t.Fatalf("second request did not replay the thinking block: %s", second)
	}
}

func TestModelsChecksKey(t *testing.T) {
	srv, _ := fakeAPI(t)
	ids, err := Adapter{}.Models(context.Background(), llm.Credentials{APIKey: "sk-test", BaseURL: srv.URL})
	if err != nil || len(ids) != 1 || ids[0] != "claude-opus-5-5" {
		t.Fatalf("Models = %v, %v", ids, err)
	}
	if _, err := (Adapter{}).Models(context.Background(), llm.Credentials{APIKey: "wrong", BaseURL: srv.URL}); err == nil {
		t.Fatal("a bad key must fail")
	}
}

func TestParamsStripThinkingOnlyWhenAsked(t *testing.T) {
	raw := json.RawMessage(`{"id":"m","type":"message","role":"assistant","model":"x","content":[{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	for _, strip := range []bool{false, true} {
		out, err := params([]llm.Message{{Role: "user", Text: "q"}, {Role: "assistant", Text: "hi", RawKind: Kind, Raw: raw, StripThinking: strip}})
		if err != nil {
			t.Fatal(err)
		}
		blocks := out[1].OfAssistant.Content
		hasThinking := false
		for _, b := range blocks {
			hasThinking = hasThinking || b.OfThinking != nil
		}
		if hasThinking == strip || blocks[len(blocks)-1].OfText == nil {
			t.Fatalf("strip=%v: blocks = %+v", strip, blocks)
		}
	}
}

func TestReplayedToolUseOmitsEmptyToolsetName(t *testing.T) {
	// What a stored reply looks like after the SDK round trip.
	raw := json.RawMessage(`{"id":"m","type":"message","role":"assistant","model":"x","content":[{"type":"tool_use","id":"toolu_1","name":"list_dir","input":{},"toolset_name":"","caller":{"type":"direct"}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`)
	out, err := params([]llm.Message{{Role: "user", Text: "q"}, {Role: "assistant", RawKind: Kind, Raw: raw}})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(out[1])
	if strings.Contains(string(body), "toolset_name") || !strings.Contains(string(body), `"toolu_1"`) {
		t.Fatalf("replayed tool_use = %s", body)
	}
}

func TestFilesBecomeImageAndDocumentBlocks(t *testing.T) {
	ps, err := params([]llm.Message{{Role: "user", Text: "look", Files: []llm.File{
		{Name: "a.png", Type: "image/png", Data: []byte("PNG")}, {Name: "b.pdf", Type: "application/pdf", Data: []byte("%PDF")},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(ps)
	s := string(raw)
	if !strings.Contains(s, `"media_type":"image/png"`) || !strings.Contains(s, `"data":"UE5H"`) || !strings.Contains(s, `"type":"document"`) || !strings.Contains(s, `"data":"JVBERg=="`) {
		t.Fatalf("params = %s", s)
	}
}

// Agent turns ask for automatic prompt caching and count cached prompt
// tokens as input; a small side call (a title) asks for none.
func TestPromptCachingAndCacheCounts(t *testing.T) {
	srv, bodies := fakeAPI(t)
	creds := llm.Credentials{APIKey: "sk-test", BaseURL: srv.URL}
	turn := llm.Turn{Model: "claude-opus-5-5", System: "s", Messages: []llm.Message{{Role: "user", Text: "Hi"}}}
	res, err := Adapter{}.Stream(context.Background(), creds, turn, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*bodies)[0], `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("no automatic cache breakpoint: %s", (*bodies)[0])
	}
	if res.InputTokens != res.CacheReadTokens+res.CacheWriteTokens+12 || res.CacheReadTokens != 300 || res.CacheWriteTokens != 40 {
		t.Fatalf("counts = %+v", res)
	}
	turn.Small = true
	if _, err := (Adapter{}).Stream(context.Background(), creds, turn, func(string) {}); err != nil {
		t.Fatal(err)
	}
	if b := (*bodies)[1]; strings.Contains(b, `"cache_control"`) || !strings.Contains(b, `"effort":"low"`) || !strings.Contains(b, `"max_tokens":1024`) {
		t.Fatalf("small call: %s", b)
	}
}

func TestRateLimitHeadersAreReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("anthropic-ratelimit-requests-limit", "1000")
		w.Header().Set("anthropic-ratelimit-requests-remaining", "999")
		w.Header().Set("anthropic-ratelimit-requests-reset", "2026-12-20T10:00:30Z")
		w.Header().Set("anthropic-ratelimit-input-tokens-limit", "400000")
		w.Header().Set("anthropic-ratelimit-input-tokens-remaining", "100000")
		w.Header().Set("anthropic-ratelimit-input-tokens-reset", "2026-12-20T10:01:00Z")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	defer srv.Close()
	turn := llm.Turn{Model: "claude-opus-5-5", System: "s", Messages: []llm.Message{{Role: "user", Text: "Hi"}}}
	res, err := Adapter{}.Stream(context.Background(), llm.Credentials{APIKey: "k", BaseURL: srv.URL}, turn, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	in := res.Limits.Window("input-tokens")
	if in == nil || *in.Utilization != 0.75 || in.ResetsAt.Format(time.RFC3339) != "2026-12-20T10:01:00Z" || res.Limits.Window("requests") == nil {
		t.Fatalf("limits %+v", res.Limits)
	}
}

// A used-up credit balance is a limit (not retried); an ordinary 429 is left to the retry policy.
func TestCreditBalanceIsALimit(t *testing.T) {
	for _, c := range []struct {
		code  int
		body  string
		limit bool
	}{
		{400, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits."}}`, true},
		{429, `{"type":"error","error":{"type":"rate_limit_error","message":"Number of request tokens has exceeded your per-minute rate limit"}}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("retry-after", "1")
			w.WriteHeader(c.code)
			fmt.Fprint(w, c.body)
		}))
		turn := llm.Turn{Model: "claude-opus-5-5", Messages: []llm.Message{{Role: "user", Text: "Hi"}}}
		_, err := Adapter{}.Stream(context.Background(), llm.Credentials{APIKey: "k", BaseURL: srv.URL}, turn, func(string) {})
		srv.Close()
		le, ok := llm.AsLimit(err)
		if ok != c.limit || (ok && !le.Credit) {
			t.Errorf("%d: err %v, limit %+v", c.code, err, le)
		}
	}
}

// A tool result and the image its call read go in one user message: the
// result first (the API needs tool results first), the image block after it.
func TestToolResultImageGoesOnTheWire(t *testing.T) {
	srv, bodies := fakeAPI(t)
	img := []byte("\x89PNG\r\n\x1a\nfake")
	turn := llm.Turn{Model: "claude-opus-5-5", Messages: []llm.Message{
		{Role: "user", Text: "check the screenshot"},
		{Role: "assistant", Calls: []llm.ToolCall{{ID: "c1", Name: "read_file", Input: json.RawMessage(`{"path":"shot.png"}`)}}},
		{Role: "user", Results: []llm.ToolResult{{CallID: "c1", Content: "Image shot.png is attached."}}, Files: []llm.File{{Name: "shot.png", Type: "image/png", Data: img}}},
	}}
	if _, err := (Adapter{}).Stream(context.Background(), llm.Credentials{APIKey: "sk-test", BaseURL: srv.URL}, turn, nil); err != nil {
		t.Fatal(err)
	}
	var req struct {
		Messages []struct {
			Role    string
			Content []struct {
				Type      string
				ToolUseID string `json:"tool_use_id"`
				Source    struct {
					MediaType string `json:"media_type"`
					Data      string
				}
			}
		}
	}
	if err := json.Unmarshal([]byte((*bodies)[0]), &req); err != nil {
		t.Fatal(err)
	}
	last := req.Messages[len(req.Messages)-1]
	if len(req.Messages) != 3 || last.Role != "user" || len(last.Content) != 2 || last.Content[0].Type != "tool_result" || last.Content[0].ToolUseID != "c1" ||
		last.Content[1].Type != "image" || last.Content[1].Source.MediaType != "image/png" || last.Content[1].Source.Data != base64.StdEncoding.EncodeToString(img) {
		t.Fatalf("request = %s", (*bodies)[0])
	}
}
