package tool

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// How much of the model's window the results of tools may take. A result is
// capped at a twentieth of the window and the results of one round of calls at
// a seventh, in characters at four per token, so no single read can fill a
// small window and a model that reads the same thing again does not refill it.
const (
	perResultShare = 20 // 1/20 of the window, per result
	perRoundShare  = 7  // 1/7 of the window, for all results of one round
	minResultCap   = 4_000
	minRoundCap    = 12_000
	FloorResult    = 1_500 // a call late in a round still gets this much
)

// Caps are the result and round limits, in bytes, for a window of that many
// tokens. For 128k and above the result limit is the 30,000 bytes every tool
// already clips to.
func Caps(window int64) (result, round int) {
	chars := int(min(window, 10_000_000)) * 4
	result = min(max(chars/perResultShare, minResultCap), maxOutput)
	round = max(chars/perRoundShare, minRoundCap)
	return result, round
}

// cutNote is the note clip leaves on a result it cut.
var cutNote = regexp.MustCompile(`\n… output cut at \d+ of (\d+) bytes\.$`)

var lineNo = regexp.MustCompile(`(?m)^ *(\d+)\t`)

// Cap cuts the result of the named tool to limit bytes and says exactly how to
// get the rest. A result already cut by the tool's own clip gets the same
// note, so the cut is explained the same way whoever made it. It returns s
// unchanged when it fits and was not cut.
func Cap(name, s string, limit int) string {
	total, body := len(s), s
	if m := cutNote.FindStringSubmatchIndex(s); m != nil {
		total, _ = strconv.Atoi(s[m[2]:m[3]])
		body = s[:m[0]]
	} else if len(s) <= limit {
		return s
	}
	if len(body) > limit {
		body = body[:limit]
		// End on a whole line when one is near, else on a whole character.
		if i := strings.LastIndexByte(body, '\n'); i > limit*3/4 {
			body = body[:i+1]
		}
		for len(body) > 0 && !utf8.ValidString(body[max(0, len(body)-utf8.UTFMax):]) {
			body = body[:len(body)-1]
		}
	}
	return strings.TrimRight(body, "\n") + "\n" + cutAdvice(name, body, total)
}

func cutAdvice(name, body string, total int) string {
	head := fmt.Sprintf("… result cut: %d of %d bytes shown, the rest was not kept.", len(body), total)
	switch name {
	case "read_file":
		next := 1
		for _, m := range lineNo.FindAllStringSubmatch(body, -1) {
			next, _ = strconv.Atoi(m[1])
			next++
		}
		return fmt.Sprintf("%s To continue, call read_file with offset=%d and a limit of 100 to 200 lines; do not read these lines again.", head, next)
	case "bash", "node_run":
		return head + " Do not run the same command again for the rest. Run it once with the output in a file, `COMMAND > $TMPDIR/out.txt 2>&1; wc -c $TMPDIR/out.txt`, then read a part at a time: `tail -c +" +
			strconv.Itoa(len(body)+1) + " $TMPDIR/out.txt | head -c 20000`, or `grep -n WORD $TMPDIR/out.txt`, or `sed -n '1,100p' $TMPDIR/out.txt`. Or narrow the command itself (grep, head, tail, a path)."
	case "search":
		return head + " Narrow the pattern or give a path (a folder or one file), then search again."
	case "list_dir":
		return head + " List a subfolder instead."
	case "history_search", "history_read":
		return head + " Narrow it with seq_from and seq_to, kind, tool or last. For one big tool result, call history_read with seq, result and a smaller limit, then offset for the next part."
	case "web_fetch", "read_attachment":
		return head + " Call it again with the same offset as before and a smaller limit; the lines at the top say where each part ends."
	}
	return head + " Ask for less: a narrower request, a smaller page or a filter."
}

// ReadsResult says whether a history_read input reads one tool result in
// parts (it has result), the form whose limit ClampRead may lower.
func ReadsResult(args json.RawMessage) bool {
	var in struct {
		Result int `json:"result"`
	}
	return json.Unmarshal(args, &in) == nil && in.Result != 0
}

// ClampRead keeps a read of a web page or an attachment to at most max
// characters, by lowering its limit (or setting it when it is left to the
// tool's default of 40,000, if that is more than max). The tool then reports
// the part it gave and where the next one starts. The input is returned
// unchanged when it needs no change or cannot be read.
func ClampRead(args json.RawMessage, max int) json.RawMessage {
	var in map[string]any
	if json.Unmarshal(args, &in) != nil || in == nil {
		return args
	}
	limit, set := in["limit"].(float64)
	switch {
	case set && limit > 0 && int(limit) <= max:
		return args
	case (!set || limit == 0) && max >= 40_000:
		return args // the default fits
	}
	in["limit"] = max
	out, err := json.Marshal(in)
	if err != nil {
		return args
	}
	return out
}
