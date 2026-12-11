package schedule

import (
	"testing"
	"time"
)

func stamp(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}
func TestCronNext(t *testing.T) {
	for _, tt := range []struct{ expr, after, want string }{
		{"*/8 * * * *", "2026-01-31T23:56:30Z", "2026-02-01T00:00:00Z"},
		{"0 0 1 * MON", "2026-03-02T00:00:00Z", "2026-03-09T00:00:00Z"},
		{"0 0 1 * MON", "2026-03-31T00:00:00Z", "2026-04-01T00:00:00Z"},
		{"0 0 * * 7", "2026-03-02T00:00:00Z", "2026-03-08T00:00:00Z"},
		{"0 0 29 FEB *", "2026-01-01T00:00:00Z", "2028-02-29T00:00:00Z"},
		{"0 0 1 JAN *", "2026-12-31T23:34:00Z", "2027-01-01T00:00:00Z"},
		{"5,20-30/5 9-17 * * MON-FRI", "2026-12-11T17:30:00Z", "2026-12-14T09:05:00Z"},
		{"* * * * *", "2026-12-10T00:00:01Z", "2026-12-10T00:01:00Z"},
	} {
		t.Run(tt.expr+tt.after, func(t *testing.T) {
			c, err := Parse(tt.expr)
			if err != nil {
				t.Fatal(err)
			}
			next, err := c.Next(stamp(tt.after))
			if err != nil || !next.Equal(stamp(tt.want)) {
				t.Fatalf("got %s, %v; want %s", next, err, tt.want)
			}
		})
	}
}
func TestCronRejectsInvalidAndSubminute(t *testing.T) {
	for _, expr := range []string{"* * * * * *", "@every 30s", "*/0 * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "1-0 * * * *", "*/-1 * * * *", "* * * * ?"} {
		if _, err := Parse(expr); err == nil {
			t.Errorf("accepted %q", expr)
		}
	}
	c, _ := Parse("0 0 31 FEB *")
	if _, err := c.Next(stamp("2026-01-01T00:00:00Z")); err == nil {
		t.Fatal("impossible date accepted")
	}
	c, _ = Parse("* * * * *")
	a := stamp("2026-01-01T00:00:00Z")
	b, _ := c.Next(a)
	d, _ := c.Next(b)
	if d.Sub(b) != time.Minute {
		t.Fatal("minimum interval")
	}
}
func TestCronLocalDST(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := Parse("30 2 * * *")
	next, err := c.Next(time.Date(2026, 3, 8, 0, 0, 0, 0, zone))
	if err != nil || next.Day() != 9 || next.Hour() != 2 {
		t.Fatalf("DST skip: %v %v", next, err)
	}
	c, _ = Parse("30 1 * * *")
	first := stamp("2026-11-01T05:30:00Z").In(zone)
	next, err = c.Next(first)
	if err != nil || next.Sub(first) != time.Hour {
		t.Fatalf("DST repeat: %v %v", next, err)
	}
}
