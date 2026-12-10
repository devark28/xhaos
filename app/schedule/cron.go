// Package schedule owns the supervisor's persistent cron jobs.
package schedule

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Cron is a five-field cron expression. Both restricted day fields use OR,
// as in Unix cron. Names, lists, ranges and positive steps are supported.
type Cron struct {
	fields [5]map[int]bool
	wild   [5]bool
}

func Parse(expr string) (Cron, error) {
	var c Cron
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return c, fmt.Errorf("cron needs five fields; minimum interval is 1 minute")
	}
	lo, hi := [5]int{0, 0, 1, 1, 0}, [5]int{59, 23, 31, 12, 7}
	for i, part := range parts {
		c.fields[i] = map[int]bool{}

		number := func(s string) (int, error) {
			names := []string{}
			if i == 3 {
				names = strings.Fields("JAN FEB MAR APR MAY JUN JUL AUG SEP OCT NOV DEC")
			}
			if i == 4 {
				names = strings.Fields("SUN MON TUE WED THU FRI SAT")
			}
			for n, name := range names {
				if strings.EqualFold(s, name) {
					if i == 3 {
						n++
					}
					return n, nil
				}
			}
			return strconv.Atoi(s)
		}
		for _, item := range strings.Split(part, ",") {
			base, stepText, hasStep := strings.Cut(item, "/")
			if base == "*" {
				c.wild[i] = true
			}
			step := 1
			if hasStep {
				var err error
				step, err = strconv.Atoi(stepText)
				if err != nil || step < 1 {
					return c, fmt.Errorf("invalid cron step %q", item)
				}
			}
			a, b := lo[i], hi[i]
			if base != "*" {
				left, right, ranged := strings.Cut(base, "-")
				var err error
				a, err = number(left)
				if err != nil {
					return c, fmt.Errorf("invalid cron field %q", part)
				}
				b = a
				if ranged {
					b, err = number(right)
					if err != nil {
						return c, fmt.Errorf("invalid cron field %q", part)
					}
				} else if hasStep {
					b = hi[i]
				}
			}
			if a < lo[i] || b > hi[i] || a > b {
				return c, fmt.Errorf("cron field out of range: %q", part)
			}
			for n := a; n <= b; {
				v := n
				if i == 4 && v == 7 {
					v = 0
				}
				c.fields[i][v] = true
				if step > b-n {
					break
				}
				n += step
			}
		}
	}
	return c, nil
}

// Next returns the first matching minute strictly after after, in its zone.
// Advancing real minutes also handles skipped and repeated DST hours.
func (c Cron) Next(after time.Time) (time.Time, error) {
	end := after.AddDate(8, 0, 0) // includes a leap day even across a century
	for t := after.Truncate(time.Minute).Add(time.Minute); t.Before(end); {
		if !c.fields[3][int(t.Month())] {
			t = t.Add(time.Minute)
			continue
		}
		dom, dow := c.fields[2][t.Day()], c.fields[4][int(t.Weekday())]
		day := dom && dow
		if !c.wild[2] && !c.wild[4] {
			day = dom || dow
		}
		if day && c.fields[1][t.Hour()] && c.fields[0][t.Minute()] {
			return t, nil
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}, fmt.Errorf("cron has no occurrence in the next eight years")
}
