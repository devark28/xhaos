package tool

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCapsFollowTheWindow(t *testing.T) {
	for _, c := range []struct {
		window      int64
		result, rnd int
	}{
		{200_000, 30_000, 114_285},
		{128_000, 25_600, 73_142},
		{32_000, 6_400, 18_285},
		{8_000, 4_000, 12_000},
	} {
		r, n := Caps(c.window)
		if r != c.result || n != c.rnd {
			t.Errorf("window %d: result %d round %d, want %d and %d", c.window, r, n, c.result, c.rnd)
		}
	}
}

func TestCapLeavesWhatFitsAlone(t *testing.T) {
	if got := Cap("bash", "short", 100); got != "short" {
		t.Fatalf("got %q", got)
	}
}

// Agent 197 ran a command whose output was 172,756 bytes, got the first 30,000
// and a note that said nothing about the rest, and ran it 18 times.
func TestCapTellsBashHowToGetTheRestOfAnOutputCutByTheTool(t *testing.T) {
	cut := clip(strings.Repeat("0123456789abcdef\n", 10_000)) // 170,000 bytes cut at 30,000
	if !strings.Contains(cut, "output cut at 30000 of 170000 bytes") {
		t.Fatalf("setup: %q", cut[len(cut)-80:])
	}
	got := Cap("bash", cut, 30_000)
	for _, want := range []string{"30000 of 170000 bytes shown", "Do not run the same command again", "> $TMPDIR/out.txt", "tail -c +30001 $TMPDIR/out.txt | head -c 20000"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got[len(got)-700:])
		}
	}
	if strings.Contains(got, "output cut at 30000 of") {
		t.Errorf("the tool's own note is left in")
	}
}

func TestCapShrinksAResultForASmallWindow(t *testing.T) {
	out := strings.Repeat("line of text\n", 3_000) // 39,000 bytes
	got := Cap("bash", out, 6_400)
	if len(got) > 6_400+900 || !strings.Contains(got, "of 39000 bytes shown") {
		t.Fatalf("len %d: %s", len(got), got[len(got)-300:])
	}
	if i := strings.Index(got, "… result cut"); i < 0 || got[i-1] != '\n' || strings.HasSuffix(got[:i-1], "\n") {
		t.Errorf("the body should end on a whole line before the note")
	}
}

func TestCapNamesTheNextLineOfAFile(t *testing.T) {
	var b strings.Builder
	for n := 1; n <= 2_000; n++ {
		fmt.Fprintf(&b, "%6d\t%s\n", n, strings.Repeat("x", 40))
	}
	got := Cap("read_file", b.String(), 10_000)
	var last int
	fmt.Sscanf(got[strings.Index(got, "offset=")+7:], "%d", &last)
	body := got[:strings.Index(got, "… result cut")]
	lines := strings.Count(body, "\n")
	if last != lines+1 {
		t.Fatalf("says offset=%d but %d lines are shown", last, lines)
	}
}

func TestCapDoesNotSplitACharacter(t *testing.T) {
	got := Cap("search", strings.Repeat("é", 5_000), 4_001)
	if i := strings.Index(got, "\n… result cut"); i < 0 || !strings.HasPrefix(got[i:], "\n…") || strings.ContainsRune(got[:i], 0xFFFD) {
		t.Fatalf("bad cut: %q", got[len(got)-200:])
	}
}

func TestClampReadLowersTheLimit(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"url":"u"}`, `{"limit":6000,"url":"u"}`},                // default 40k is over the cap
		{`{"url":"u","limit":100000}`, `{"limit":6000,"url":"u"}`}, // asked for more
		{`{"url":"u","limit":3000}`, `{"url":"u","limit":3000}`},   // already small
	}
	for _, c := range cases {
		if got := string(ClampRead(json.RawMessage(c.in), 6_000)); got != c.want {
			t.Errorf("%s -> %s, want %s", c.in, got, c.want)
		}
	}
	if got := string(ClampRead(json.RawMessage(`{"url":"u"}`), 60_000)); got != `{"url":"u"}` {
		t.Errorf("a default that fits was changed: %s", got)
	}
}

func TestOnlyAHistoryResultReadIsClamped(t *testing.T) {
	for in, want := range map[string]bool{
		`{"seq":12,"result":2}`:              true,
		`{"seq":12,"result":1,"limit":9000}`: true,
		`{"seq":12}`:                         false, // the turns around it: cut like any output
		`{"since":"2h"}`:                     false,
		`not json`:                           false,
	} {
		if got := ReadsResult(json.RawMessage(in)); got != want {
			t.Errorf("ReadsResult(%s) = %v, want %v", in, got, want)
		}
	}
	if got := string(ClampRead(json.RawMessage(`{"result":1,"seq":12}`), 6_000)); got != `{"limit":6000,"result":1,"seq":12}` {
		t.Errorf("history_read result default not clamped: %s", got)
	}
}
