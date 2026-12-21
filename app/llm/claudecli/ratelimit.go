package claudecli

import (
	"encoding/json"
	"strings"

	"github.com/devark28/xhaos/app/llm"
)

// readRateLimit reads the rate_limit_event line Claude Code (2.1.x) writes
// into stream-json for a subscription login:
//
//	{"type":"rate_limit_event","rate_limit_info":{"status":"allowed",
//	  "resetsAt":1766275200,"rateLimitType":"five_hour","utilization":0.14,
//	  "unifiedWindows":{"five_hour":{"utilization":0.14,"resetsAt":1766275200,"status":"allowed"},
//	                    "seven_day":{"utilization":0.08,"resetsAt":1766700000,"status":"allowed"}}}}
//
// Only status, resetsAt, rateLimitType and utilization are documented (the
// Agent SDK's SDKRateLimitInfo); unifiedWindows is internal and may change,
// so everything is read defensively: a field that is missing or of another
// type is skipped, and a line with nothing usable gives nil.
func readRateLimit(raw json.RawMessage) *llm.Limits {
	var info map[string]any
	if json.Unmarshal(raw, &info) != nil || len(info) == 0 {
		return nil
	}
	out := &llm.Limits{Source: "rate_limit_event"}
	out.Status, _ = info["status"].(string)
	seen := map[string]bool{}
	if uw, ok := info["unifiedWindows"].(map[string]any); ok {
		for _, name := range sortedKeys(uw) {
			if w, ok := readWindow(name, uw[name]); ok {
				out.Windows = append(out.Windows, w)
				seen[name] = true
			}
		}
	}
	// The documented fields describe the window the event is about.
	if kind, _ := info["rateLimitType"].(string); kind != "" && !seen[kind] {
		w := llm.Window{Name: kind, Status: out.Status, ResetsAt: llm.ParseTime(info["resetsAt"])}
		if f, ok := info["utilization"].(float64); ok {
			u := llm.Fraction(f)
			w.Utilization = &u
		}
		out.Windows = append(out.Windows, w)
	}
	if len(out.Windows) == 0 && out.Status == "" {
		return nil
	}
	return out
}

func readWindow(name string, v any) (llm.Window, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return llm.Window{}, false
	}
	w := llm.Window{Name: name, ResetsAt: llm.ParseTime(m["resetsAt"])}
	w.Status, _ = m["status"].(string)
	if f, ok := m["utilization"].(float64); ok {
		u := llm.Fraction(f)
		w.Utilization = &u
	}
	return w, w.Utilization != nil || !w.ResetsAt.IsZero() || w.Status != ""
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// mergeLimits adds a later event's windows to what an earlier one said (one
// event arrives per API call, and each may name only some windows).
func mergeLimits(into, next *llm.Limits) *llm.Limits {
	if next == nil {
		return into
	}
	if into == nil {
		return next
	}
	into.Status = next.Status
	for _, w := range next.Windows {
		replaced := false
		for i := range into.Windows {
			if into.Windows[i].Name == w.Name {
				into.Windows[i], replaced = w, true
			}
		}
		if !replaced {
			into.Windows = append(into.Windows, w)
		}
	}
	return into
}

// limitError makes the LimitError for a turn Claude Code ended because a
// limit is used up, or nil when this was not one: the event said rejected,
// Claude Code gave the rate_limit error code, or the API answered 429 with
// words about a limit.
func limitError(limits *llm.Limits, code, detail string, apiStatus int) *llm.LimitError {
	rejected := limits != nil && limits.Status == llm.StatusRejected
	words := strings.ToLower(detail)
	byWords := apiStatus == 429 && (strings.Contains(words, "limit") || strings.Contains(words, "usage"))
	if !rejected && code != "rate_limit" && !byWords {
		return nil
	}
	le := &llm.LimitError{Detail: detail, Limits: limits}
	for _, w := range limits.WindowList() {
		if w.Status == llm.StatusRejected {
			le.Window, le.ResetsAt = w.Name, w.ResetsAt
			return le
		}
	}
	if w := limits.WindowList(); rejected && len(w) > 0 {
		le.Window, le.ResetsAt = w[0].Name, w[0].ResetsAt
	}
	return le
}
