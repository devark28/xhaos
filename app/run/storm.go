package run

import (
	"fmt"

	"github.com/devark28/xhaos/app/agent"
)

// A compaction that does not make room is not worth repeating. When the
// context has filled up this many times within stormSpan messages since the
// owner last wrote, the agent stops and tells the owner instead of compacting
// again: something (one huge result, the same read repeated, a window too
// small for the prompt) refills it faster than a summary can free it.
const (
	stormLimit = 3
	stormSpan  = 90
)

// compactionStorm explains why the agent should stop instead of compacting
// once more, or returns "" when it should compact.
func compactionStorm(history, conv []agent.MessageData) string {
	since := len(conv) - stormSpan // conversation index after which compactions count
	for i := len(conv) - 1; i >= 0; i-- {
		if conv[i].From == agent.FromOwner { // the owner has looked at it since
			since = max(since, i)
			break
		}
	}
	n := 0
	for _, m := range history {
		if m.From == agent.FromCompaction && m.Seen > since {
			n++
		}
	}
	if n < stormLimit {
		return ""
	}
	name, size := biggestResult(conv, max(since, 0))
	big := ""
	if size > 0 {
		big = fmt.Sprintf(" The largest result in that time was %d bytes from %s.", size, name)
	}
	return fmt.Sprintf("Stopped: the context filled up %d times within %d messages, and it was full again each time. "+
		"Compacting again would repeat it.%s Send a message to continue (say what to read in smaller parts), or raise this provider's context size in Settings → Providers.",
		n, len(conv)-max(since, 0), big)
}

// biggestResult names the tool whose result was largest among conv[from:].
func biggestResult(conv []agent.MessageData, from int) (string, int) {
	calls := map[string]string{}
	name, size := "", 0
	for i := from; i < len(conv); i++ {
		for _, c := range conv[i].Calls {
			calls[c.ID] = c.Name
		}
		for _, r := range conv[i].Results {
			if len(r.Content) > size {
				name, size = calls[r.CallID], len(r.Content)
			}
		}
	}
	if name == "" {
		name = "a tool"
	}
	return name, size
}
