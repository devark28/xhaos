package codexcli

import (
	"encoding/json"
	"fmt"

	"github.com/devark28/xhaos/app/llm"
)

// rateLimitUpdate is the params of the account/rateLimits/updated
// notification (AccountRateLimitsUpdatedNotification in the app-server
// schema): a sparse snapshot with a primary and a secondary window, each with
// usedPercent (0-100), resetsAt (epoch seconds) and windowDurationMins, plus
// credits and the reason a limit was reached. Codex sends it by itself as a
// turn runs; Xhaos never asks for it (account/rateLimits/read is a request to
// the account endpoint, which it does not make just to read usage).
type rateLimitUpdate struct {
	RateLimits struct {
		LimitID   string       `json:"limitId"`
		Primary   *codexWindow `json:"primary"`
		Secondary *codexWindow `json:"secondary"`
		Credits   *struct {
			Balance    *string `json:"balance"`
			HasCredits bool    `json:"hasCredits"`
			Unlimited  bool    `json:"unlimited"`
		} `json:"credits"`
		PlanType             string `json:"planType"`
		RateLimitReachedType string `json:"rateLimitReachedType"`
	} `json:"rateLimits"`
}

type codexWindow struct {
	UsedPercent        float64  `json:"usedPercent"`
	ResetsAt           *float64 `json:"resetsAt"`
	WindowDurationMins *float64 `json:"windowDurationMins"`
}

// windowName names a Codex window by its length: five hours and a week are the
// plan's two windows; any other length keeps its minutes.
func windowName(w *codexWindow, fallback string) string {
	if w.WindowDurationMins == nil {
		return fallback
	}
	switch m := int64(*w.WindowDurationMins); m {
	case 300:
		return llm.WindowFiveHour
	case 10080:
		return llm.WindowSevenDay
	default:
		return fmt.Sprintf("window_%dm", m)
	}
}

// readRateLimits turns a notification into Limits. Windows are merged by
// name into into (an update may name only one of them).
func readRateLimits(into *llm.Limits, params json.RawMessage) *llm.Limits {
	var n rateLimitUpdate
	if json.Unmarshal(params, &n) != nil {
		return into
	}
	r := n.RateLimits
	if into == nil {
		into = &llm.Limits{Source: "account/rateLimits/updated"}
	}
	reached := r.RateLimitReachedType != ""
	for i, w := range []*codexWindow{r.Primary, r.Secondary} {
		if w == nil {
			continue
		}
		win := llm.Window{Name: windowName(w, []string{"primary", "secondary"}[i])}
		u := llm.Fraction(w.UsedPercent / 100)
		win.Utilization = &u
		if w.ResetsAt != nil {
			win.ResetsAt = llm.ParseTime(*w.ResetsAt)
		}
		win.Status = llm.StatusAllowed
		if u >= 1 {
			win.Status = llm.StatusRejected
		}
		replaced := false
		for j := range into.Windows {
			if into.Windows[j].Name == win.Name {
				into.Windows[j], replaced = win, true
			}
		}
		if !replaced {
			into.Windows = append(into.Windows, win)
		}
	}
	if r.PlanType != "" && r.PlanType != "unknown" {
		into.Plan = r.PlanType
	}
	if r.Credits != nil {
		c := &llm.Credits{HasCredits: r.Credits.HasCredits, Unlimited: r.Credits.Unlimited}
		if r.Credits.Balance != nil {
			c.Balance = *r.Credits.Balance
		}
		into.Credits = c
	}
	into.Status = llm.StatusAllowed
	for _, w := range into.Windows {
		if w.Status == llm.StatusRejected {
			into.Status = llm.StatusRejected
		}
	}
	if reached {
		into.Status = llm.StatusRejected
	}
	return into
}

// limitFor makes the LimitError for a Codex turn that failed with a usage or
// rate limit, with the reset time of the window that is used up.
func limitFor(limits *llm.Limits, detail string) *llm.LimitError {
	le := &llm.LimitError{Detail: detail, Limits: limits}
	for _, w := range limits.WindowList() {
		if w.Status == llm.StatusRejected {
			le.Window, le.ResetsAt = w.Name, w.ResetsAt
			return le
		}
	}
	if c := limits.CreditsOf(); c != nil && !c.HasCredits && !c.Unlimited {
		le.Credit = true
	}
	return le
}
