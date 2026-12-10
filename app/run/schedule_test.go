package run_test

import (
	"testing"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/run"
)

func TestScheduleQueuedBehindBusyReply(t *testing.T) {
	history := []agent.MessageData{
		{From: agent.FromOwner, Body: "first"},
		{From: agent.FromSchedule, Body: "[Schedule #1] check"},
		{From: agent.FromAgent, Body: "first reply", Seen: 1},
	}
	conv := run.Conversation(history)
	if len(conv) != 3 || conv[1].Body != "first reply" || conv[2].From != agent.FromSchedule {
		t.Fatalf("queued schedule lost or answered by old turn: %+v", conv)
	}
	history = append(history, agent.MessageData{From: agent.FromAgent, Body: "scheduled reply", Seen: 3})
	conv = run.Conversation(history)
	if conv[len(conv)-1].Body != "scheduled reply" {
		t.Fatal(conv)
	}
}
