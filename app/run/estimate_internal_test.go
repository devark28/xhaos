package run

import (
	"strings"
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/llm"
)

func reply(tokens int64) agent.MessageData {
	return agent.MessageData{From: agent.FromAgent, InputTokens: tokens, Calls: []llm.ToolCall{{ID: "c", Name: "bash", Input: []byte(`{}`)}}}
}

func result(chars int) agent.MessageData {
	return agent.MessageData{From: agent.FromTool, Results: []llm.ToolResult{{CallID: "c", Content: strings.Repeat("x", chars)}}}
}

// Agent 197, messages 2513-2519: the provider reported 122,478 for a reply whose
// predecessor was 58,418 and which followed a 4k result. The context was about
// 59k; the compaction trigger (80% of 200k = 160k) must not see 122k, let alone
// the 256k that followed in the same session.
func TestEstimateDoesNotTrustASingleDoubledCount(t *testing.T) {
	conv := []agent.MessageData{reply(58_418), result(4_000), reply(122_478)}
	got := estimate(conv, nil)
	if got > 62_000 {
		t.Fatalf("estimate = %d, want about 59k (the doubled 122,478 must not stand)", got)
	}
}

// 2545 to 2547: 83,006 then 256,863 on the same kind of reply.
func TestEstimateDoesNotCompactOnATripledCount(t *testing.T) {
	conv := []agent.MessageData{reply(83_006), result(5_000), reply(256_863)}
	if got, trigger := estimate(conv, nil), int64(float64(200_000)*compactAt); got > trigger {
		t.Fatalf("estimate = %d is over the %d trigger", got, trigger)
	}
}

// A real jump is believed one reply later: the next reply repeats it.
func TestEstimateBelievesARealJumpOnTheNextReply(t *testing.T) {
	conv := []agent.MessageData{reply(60_000), result(4_000), reply(170_000), result(100), reply(170_500)}
	if got := estimate(conv, nil); got < 170_000 {
		t.Fatalf("estimate = %d, want the confirmed 170k", got)
	}
}

// Normal growth is never doubted, nor is a big result that the new text explains.
func TestEstimateKeepsHonestGrowth(t *testing.T) {
	conv := []agent.MessageData{reply(40_000), result(30_000), reply(48_500)}
	if got := estimate(conv, nil); got < 48_500 {
		t.Fatalf("estimate = %d, want 48,500 as reported", got)
	}
	conv = []agent.MessageData{reply(40_000), result(120_000), reply(70_000)}
	if got := estimate(conv, nil); got < 70_000 {
		t.Fatalf("estimate = %d, want 70,000 as reported", got)
	}
}
