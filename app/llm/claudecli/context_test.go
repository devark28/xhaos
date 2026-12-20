package claudecli

import (
	"encoding/json"
	"testing"
)

// A turn from a real session (agent 184, message 585): Claude Code made two
// requests, one that answered with thinking and text, one that made the tool
// call. Its result usage is their sum: 232,777 tokens for a context of 116,621.
const twoRequestTurn = `[
 {"id":"msg_a","content":[{"type":"thinking"}],"usage":{"input_tokens":2,"cache_creation_input_tokens":76395,"cache_read_input_tokens":39759,"output_tokens":8}},
 {"id":"msg_a","content":[{"type":"text"}],"usage":{"input_tokens":2,"cache_creation_input_tokens":76395,"cache_read_input_tokens":39759,"output_tokens":8}},
 {"id":"msg_b","content":[{"type":"tool_use"}],"usage":{"input_tokens":4,"cache_creation_input_tokens":463,"cache_read_input_tokens":116154,"output_tokens":28}}]`

func TestContextIsTheLastRequestNotTheSum(t *testing.T) {
	var msgs []map[string]any
	if err := json.Unmarshal([]byte(twoRequestTurn), &msgs); err != nil {
		t.Fatal(err)
	}
	sum := usage{InputTokens: 6, CacheReadInputTokens: 39759 + 116154, CacheCreationInputTokens: 76395 + 463}
	if got := contextTokens(msgs, sum); got != 116621 {
		t.Fatalf("context = %d, want 116621 (the sum is 232,777)", got)
	}
}

func TestContextOfASingleRequestNeedsNoCorrection(t *testing.T) {
	msgs := []map[string]any{{"usage": map[string]any{"input_tokens": 12.0, "cache_read_input_tokens": 300.0, "cache_creation_input_tokens": 40.0}}}
	if got := contextTokens(msgs, usage{InputTokens: 12, CacheReadInputTokens: 300, CacheCreationInputTokens: 40}); got != 0 {
		t.Fatalf("context = %d, want 0 (use the turn's own count)", got)
	}
	if got := contextTokens(nil, usage{InputTokens: 5}); got != 0 {
		t.Fatalf("no messages: context = %d, want 0", got)
	}
}
