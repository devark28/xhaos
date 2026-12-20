// Package recall makes agents' own conversations searchable, including the
// parts compaction took out of their context: history_search finds turns by
// meaning (a local embedding model) and by keyword (SQLite FTS5), and
// history_read reads around a hit.
//
// # Storage
//
// Everything lives in recall.db, a SQLite file of its own beside the main
// database. The main database allows a single connection; loading a
// workspace's vectors reads every one (about a second per 100k chunks), and
// the indexer writes chunks and vectors in bursts: on that connection both
// would hold up every write the server makes. recall.db has its own
// connection, so a load or a burst of embedding never waits on (or blocks)
// the event log. It holds only derived
// data: deleting it loses nothing that cannot be rebuilt from the event log.
//
// Vectors are int8 with one float32 scale each (quantize). That keeps them a
// quarter of float32's size on disk and in memory, and the dot product of
// two quantized unit vectors ranks results like the float32 one does.
// Search is a brute-force scan over the vectors of the agents in scope, held
// in memory per workspace (Store.loaded): no vector extension, so the server
// stays pure Go.
//
// # When text is indexed
//
// An Indexer follows the main event log by seq: each agent.message becomes
// chunks (chunk.go), scrubbed of secrets, stored and added to the keyword
// index at once. Embedding is separate and in the background: a worker
// embeds chunks that have no vector yet, newest first, so a turn never waits
// for the model. Without an embedding server, search is keyword-only.
//
// Keyword indexing covers the whole log from the start. Embedding covers
// chunks from the moment recall was first enabled, unless backfill is on:
// embedding a long history takes the shared CPU for hours.
package recall

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/devark28/xhaos/app/agent"
)

// Roles a chunk can have.
const (
	RoleOwner   = "owner"
	RoleAgent   = "agent"
	RoleCall    = "call"    // a tool call the agent made: its name and input
	RoleResult  = "result"  // the start of a tool's output
	RoleChannel = "channel" // a message from another agent
	RoleSummary = "summary" // a compaction summary
)

const (
	// chunkChars is the most characters in a chunk: about 250 tokens of
	// prose, 400 of code, within every candidate model's window.
	chunkChars = 1000
	// overlapChars repeats the end of a chunk at the start of the next.
	overlapChars = 150
	// maxCallChars and maxResultChars are how much of one tool call's input
	// and of one tool's output are indexed: the start says what it was.
	maxCallChars   = 3000
	maxResultChars = 2000
	// maxChunksPerMessage bounds what one huge message adds.
	maxChunksPerMessage = 12
)

// Kinds an entry can be filtered by (history_search and history_read's
// kind): what the owner and agents think of a turn as, finer than its role.
const (
	KindOwner   = "owner"   // the owner's message (or a schedule's)
	KindAgent   = "agent"   // the agent's own words
	KindBash    = "bash"    // a command it ran: bash, or node_run on a node
	KindWrite   = "write"   // a file it wrote: write_file or edit_file
	KindCall    = "call"    // any other tool call
	KindResult  = "result"  // a tool's output (ask_user's is answer)
	KindAnswer  = "answer"  // the owner's answers to an ask_user question
	KindChannel = "channel" // a message from another agent
	KindSummary = "summary" // a compaction summary
)

// Kinds lists them, for the tools' schema and checks.
var Kinds = []string{KindOwner, KindAgent, KindBash, KindWrite, KindCall, KindResult, KindAnswer, KindChannel, KindSummary}

// kindOf is the kind of a piece of role made by (or answering) tool.
func kindOf(role, tool string) string {
	switch role {
	case RoleCall:
		switch tool {
		case "bash", "node_run":
			return KindBash
		case "write_file", "edit_file":
			return KindWrite
		}
		return KindCall
	case RoleResult:
		if tool == "ask_user" {
			return KindAnswer
		}
		return KindResult
	}
	return role // owner, agent, channel and summary are their own kind
}

// Piece is one chunk of a message, before it is stored.
type Piece struct {
	Part int
	Role string
	Kind string
	Tool string // the tool a call made or a result answers ("" if unknown)
	// Num is which call or result of the message this is (from 1; 0 for
	// its body), and Chars the whole of that call or result's length in
	// characters: only its start is indexed.
	Num, Chars int
	Text       string
	Scrubbed   bool // a secret was removed from it
}

// Pieces splits one agent.message into the chunks that get indexed, scrubbed.
// Harness notes (FromSystem) are not indexed. toolOf names the tool of a
// result's call (the calls are in an earlier message); nil: unknown.
func Pieces(m agent.MessageData, toolOf func(callID string) string) []Piece {
	type part struct {
		role, tool, text string
		num, chars       int
	}
	var parts []part
	add := func(role, tool, text string, num, limit int) {
		if text = strings.TrimSpace(text); text != "" {
			parts = append(parts, part{role, tool, clip(text, limit), num, utf8.RuneCountInString(text)})
		}
	}
	switch m.From {
	case agent.FromOwner, agent.FromSchedule:
		add(RoleOwner, "", m.Body, 0, 0)
	case agent.FromChannel:
		add(RoleChannel, "", m.Body, 0, 0)
	case agent.FromCompaction:
		add(RoleSummary, "", m.Body, 0, 0)
	case agent.FromAgent:
		add(RoleAgent, "", m.Body, 0, 0)
		for i, c := range m.Calls {
			add(RoleCall, c.Name, c.Name+" "+callInput(c.Input), i+1, maxCallChars)
		}
	case agent.FromTool:
		for i, r := range m.Results {
			tool := ""
			if toolOf != nil {
				tool = toolOf(r.CallID)
			}
			add(RoleResult, tool, r.Content, i+1, maxResultChars)
		}
	}
	var out []Piece
	for _, p := range parts {
		text, n := Scrub(p.text)
		for _, t := range split(text) {
			if len(out) == maxChunksPerMessage {
				return out
			}
			out = append(out, Piece{Part: len(out), Role: p.role, Kind: kindOf(p.role, p.tool), Tool: p.tool, Num: p.num, Chars: p.chars, Text: t, Scrubbed: n > 0})
		}
	}
	return out
}

// callInput flattens a tool call's JSON input to "key: value" lines, so
// code in an edit reads as code, not as an escaped string.
func callInput(raw json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return string(raw)
	}
	var b strings.Builder
	for _, k := range sortedKeys(in) {
		switch v := in[k].(type) {
		case string:
			b.WriteString(k + ": " + v + "\n")
		default:
			j, _ := json.Marshal(v)
			b.WriteString(k + ": " + string(j) + "\n")
		}
	}
	return b.String()
}

// sortedKeys orders a call's fields short ones first (paths, names: what
// the call is about), then by name.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	size := func(k string) int {
		if s, ok := m[k].(string); ok {
			return len(s)
		}
		return 0
	}
	sort.Slice(keys, func(i, j int) bool {
		if a, b := size(keys[i]), size(keys[j]); a != b {
			return a < b
		}
		return keys[i] < keys[j]
	})
	return keys
}

// split cuts text into chunks of at most chunkChars, preferring line ends,
// with overlapChars repeated between them.
func split(text string) []string {
	if len(text) <= chunkChars {
		return []string{text}
	}
	var out []string
	for start := 0; start < len(text); {
		end := min(start+chunkChars, len(text))
		if end < len(text) {
			if nl := strings.LastIndexByte(text[start:end], '\n'); nl > chunkChars/2 {
				end = start + nl + 1
			} else if sp := strings.LastIndexByte(text[start:end], ' '); sp > chunkChars/2 {
				end = start + sp + 1
			}
			for end > start && !utf8.RuneStart(text[end]) {
				end--
			}
		}
		out = append(out, strings.TrimSpace(text[start:end]))
		if end == len(text) {
			break
		}
		next := end - overlapChars
		for next > start && !utf8.RuneStart(text[next]) {
			next--
		}
		if next <= start {
			next = end
		}
		start = next
	}
	return out
}

// clip cuts text to limit bytes (0: no limit) on a rune boundary.
func clip(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}
