package recall

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/sqlitedb"
)

const schema = `
CREATE TABLE IF NOT EXISTS chunks (
	id           INTEGER PRIMARY KEY,
	workspace_id TEXT NOT NULL,
	agent_id     INTEGER NOT NULL,
	seq          INTEGER NOT NULL,
	part         INTEGER NOT NULL,
	role         TEXT NOT NULL,
	kind         TEXT NOT NULL, -- see Kinds
	tool         TEXT NOT NULL, -- the tool a call made or a result answers
	num          INTEGER NOT NULL, -- which call or result of the message (from 1; 0: its body)
	chars        INTEGER NOT NULL, -- that call or result's whole length (only its start is indexed)
	at           TEXT NOT NULL,
	text         TEXT NOT NULL,
	UNIQUE (workspace_id, seq, part)
);
CREATE INDEX IF NOT EXISTS chunks_by_agent ON chunks (workspace_id, agent_id, seq);
CREATE INDEX IF NOT EXISTS chunks_by_seq ON chunks (workspace_id, seq);
CREATE INDEX IF NOT EXISTS chunks_by_at ON chunks (workspace_id, at);
-- calls names the tool of each call, so its result (a later message) gets
-- its kind: ask_user's output is an answer, bash's a result.
CREATE TABLE IF NOT EXISTS calls (
	workspace_id TEXT NOT NULL,
	agent_id     INTEGER NOT NULL,
	call_id      TEXT NOT NULL,
	tool         TEXT NOT NULL,
	PRIMARY KEY (workspace_id, agent_id, call_id)
);
CREATE VIRTUAL TABLE IF NOT EXISTS chunks_fts USING fts5(text, content='chunks', content_rowid='id');
CREATE TABLE IF NOT EXISTS vectors (
	chunk_id INTEGER PRIMARY KEY REFERENCES chunks(id),
	model    TEXT NOT NULL,
	vec      BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS progress (
	workspace_id TEXT PRIMARY KEY,
	seq          INTEGER NOT NULL, -- the last event seq indexed
	start_seq    INTEGER NOT NULL  -- the log's end when recall began: later chunks are embedded
);`

// Store is recall.db: chunks, their keyword index and vectors.
type Store struct {
	db *sql.DB

	mu    sync.Mutex
	cache map[string]*vectors // per workspace, loaded at its first search
	model string              // the model of the cached vectors

	rrfK, candidates int     // fusion: see SetFusion
	kwWeight         float32 // fusion: see SetFusion
	recency          float32 // fusion: see SetFusion
}

// vectors are one workspace's embedded chunks, for the scan.
type vectors struct {
	ids    []int64
	agents []int64
	seqs   []int64
	kinds  []uint8 // index in Kinds
	vecs   []Vec
}

func (v *vectors) add(id, agent, seq int64, kind string, vec Vec) {
	v.ids, v.agents, v.seqs, v.kinds, v.vecs = append(v.ids, id), append(v.agents, agent), append(v.seqs, seq), append(v.kinds, codeOf(kind)), append(v.vecs, vec)
}

var kindCode = map[string]uint8{}

// codeOf is kind's index in Kinds (past them for a kind it does not know).
func codeOf(kind string) uint8 {
	if c, ok := kindCode[kind]; ok {
		return c
	}
	return uint8(len(Kinds))
}

func init() {
	for i, k := range Kinds {
		kindCode[k] = uint8(i)
	}
}

// OpenStore opens (creating) recall.db at path. model is the embedding
// model in use: vectors made by another one are dropped (they do not
// compare), and their chunks are embedded again.
func OpenStore(path, model string) (*Store, error) {
	db, err := sqlitedb.Open(path)
	if err != nil {
		return nil, err
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate recall: %w", err)
	}
	if model != "" {
		if _, err := db.Exec(`DELETE FROM vectors WHERE model != ?`, model); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Store{db: db, cache: map[string]*vectors{}, model: model, rrfK: rrfK, candidates: candidates, kwWeight: keywordWeight, recency: recencyWeight}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// schemaVersion is recall.db's layout. Everything in it is derived from the
// event logs, so an older layout is dropped and indexed again, not altered.
const schemaVersion = 3

func migrate(db *sql.DB) error {
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v != schemaVersion {
		for _, t := range []string{"chunks_fts", "vectors", "calls", "chunks", "progress"} {
			if _, err := db.Exec(`DROP TABLE IF EXISTS ` + t); err != nil {
				return err
			}
		}
	}
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	_, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion))
	return err
}

// Chunk is a stored piece of a message.
type Chunk struct {
	ID    int64     `json:"-"`
	Agent int64     `json:"agent"`
	Seq   int64     `json:"seq"`
	Part  int       `json:"part"`
	Role  string    `json:"role"`
	Kind  string    `json:"kind"`
	Tool  string    `json:"tool,omitempty"`
	Num   int       `json:"num,omitempty"`
	Chars int       `json:"chars"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
}

// add stores one message's pieces and their keyword index entries. A
// message indexed before (a restart mid-batch) is skipped.
func (s *Store) add(tx *sql.Tx, ws string, agentID, seq int64, at time.Time, pieces []Piece) error {
	for _, p := range pieces {
		res, err := tx.Exec(`INSERT OR IGNORE INTO chunks (workspace_id, agent_id, seq, part, role, kind, tool, num, chars, at, text) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ws, agentID, seq, p.Part, p.Role, p.Kind, p.Tool, p.Num, p.Chars, sqlitedb.Stamp(at), p.Text)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		id, _ := res.LastInsertId()
		if _, err := tx.Exec(`INSERT INTO chunks_fts (rowid, text) VALUES (?, ?)`, id, p.Text); err != nil {
			return err
		}
	}
	return nil
}

// addCalls remembers the tools of an agent's calls, for their results.
func (s *Store) addCalls(tx *sql.Tx, ws string, agentID int64, calls []llm.ToolCall) error {
	for _, c := range calls {
		if c.ID == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO calls (workspace_id, agent_id, call_id, tool) VALUES (?, ?, ?, ?)`, ws, agentID, c.ID, c.Name); err != nil {
			return err
		}
	}
	return nil
}

// toolOf names the tool of one of the agent's calls ("" if unknown).
func toolOf(q interface {
	QueryRow(string, ...any) *sql.Row
}, ws string, agentID int64, callID string) string {
	var tool string
	q.QueryRow(`SELECT tool FROM calls WHERE workspace_id = ? AND agent_id = ? AND call_id = ?`, ws, agentID, callID).Scan(&tool)
	return tool
}

// pending returns up to limit chunks of ws without a vector, newest first:
// those after start_seq, or all with backfill.
func (s *Store) pending(ws string, backfill bool, limit int) ([]Chunk, error) {
	rows, err := s.db.Query(`SELECT c.id, c.agent_id, c.seq, c.kind, c.text FROM chunks c
		JOIN progress p ON p.workspace_id = c.workspace_id
		LEFT JOIN vectors v ON v.chunk_id = c.id
		WHERE c.workspace_id = ? AND v.chunk_id IS NULL AND (? OR c.seq > p.start_seq)
		ORDER BY c.id DESC LIMIT ?`, ws, backfill, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chunk
	for rows.Next() {
		var c Chunk
		if err := rows.Scan(&c.ID, &c.Agent, &c.Seq, &c.Kind, &c.Text); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// putVectors stores chunks' vectors, and adds them to a loaded cache.
func (s *Store) putVectors(ws, model string, chunks []Chunk, vecs [][]float32) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	qs := make([]Vec, len(vecs))
	for i, v := range vecs {
		qs[i] = quantize(v)
		if _, err := tx.Exec(`INSERT OR REPLACE INTO vectors (chunk_id, model, vec) VALUES (?, ?, ?)`, chunks[i].ID, model, encode(qs[i])); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.cache[ws]; c != nil {
		for i, ch := range chunks {
			c.add(ch.ID, ch.Agent, ch.Seq, ch.Kind, qs[i])
		}
	}
	return nil
}

// loaded returns ws's vectors, reading them from disk the first time.
func (s *Store) loaded(ws string) (*vectors, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.cache[ws]; c != nil {
		return c, nil
	}
	rows, err := s.db.Query(`SELECT c.id, c.agent_id, c.seq, c.kind, v.vec FROM vectors v JOIN chunks c ON c.id = v.chunk_id WHERE c.workspace_id = ? ORDER BY c.id`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	c := &vectors{}
	for rows.Next() {
		var id, agent, seq int64
		var kind string
		var blob []byte
		if err := rows.Scan(&id, &agent, &seq, &kind, &blob); err != nil {
			return nil, err
		}
		c.add(id, agent, seq, kind, decode(blob))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.cache[ws] = c
	return c, nil
}

// Scope is the agents a search may see: each agent's chunks up to UpTo (0:
// all of them).
type Scope map[int64]int64

func (sc Scope) allows(agent, seq int64) bool {
	upTo, ok := sc[agent]
	return ok && (upTo == 0 || seq <= upTo)
}

// Filter narrows a search to a seq range, some kinds, some tools and a
// size.
type Filter struct {
	From, To int64           // seqs, inclusive; 0: open
	Kinds    map[string]bool // nil or empty: every kind
	Tools    map[string]bool // the tool a call made or a result answers; nil or empty: any
	// MinChars and MaxChars bound the whole call or result's length (0: open).
	MinChars, MaxChars int
}

// narrow reports whether f has a condition the vector scan cannot check
// from memory (tools, sizes): those are found in SQL first.
func (f Filter) narrow() bool { return len(f.Tools) > 0 || f.MinChars > 0 || f.MaxChars > 0 }

// where is the SQL condition (on chunks c) for the scope and filter, with
// its arguments.
func where(ws string, sc Scope, f Filter) (string, []any) {
	cond := []string{"c.workspace_id = ?"}
	args := []any{ws}
	var all []any
	var bounded []string
	for id, upTo := range sc {
		if upTo == 0 {
			all = append(all, id)
		} else {
			bounded = append(bounded, "(c.agent_id = ? AND c.seq <= ?)")
			args = append(args, id, upTo)
		}
	}
	if len(all) > 0 {
		bounded = append(bounded, "c.agent_id IN ("+marks(len(all))+")")
		args = append(args, all...)
	}
	cond = append(cond, "("+strings.Join(bounded, " OR ")+")")
	if f.From > 0 {
		cond, args = append(cond, "c.seq >= ?"), append(args, f.From)
	}
	if f.To > 0 {
		cond, args = append(cond, "c.seq <= ?"), append(args, f.To)
	}
	if len(f.Kinds) > 0 {
		var ks []any
		for k := range f.Kinds {
			ks = append(ks, k)
		}
		cond, args = append(cond, "c.kind IN ("+marks(len(ks))+")"), append(args, ks...)
	}
	if len(f.Tools) > 0 {
		var ts []any
		for t := range f.Tools {
			ts = append(ts, t)
		}
		cond, args = append(cond, "c.tool IN ("+marks(len(ts))+")"), append(args, ts...)
	}
	if f.MinChars > 0 {
		cond, args = append(cond, "c.chars >= ?"), append(args, f.MinChars)
	}
	if f.MaxChars > 0 {
		cond, args = append(cond, "c.chars <= ?"), append(args, f.MaxChars)
	}
	return strings.Join(cond, " AND "), args
}

func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// SeqSince is the first seq at or after t that has a chunk in ws (past the
// last one when none has), so a time window becomes a seq one.
func (s *Store) SeqSince(ws string, t time.Time) (int64, error) {
	var seq sql.NullInt64
	if err := s.db.QueryRow(`SELECT MIN(seq) FROM chunks WHERE workspace_id = ? AND at >= ?`, ws, sqlitedb.Stamp(t)).Scan(&seq); err != nil {
		return 0, err
	}
	if seq.Valid {
		return seq.Int64, nil
	}
	var last sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(seq) FROM chunks WHERE workspace_id = ?`, ws).Scan(&last)
	return last.Int64 + 1, err
}

type ranked struct {
	id    int64
	score float32
}

// nearest scans ws's vectors in scope and filter and returns the top k
// chunk IDs.
func (s *Store) nearest(ws string, q Vec, sc Scope, f Filter, k int) ([]ranked, error) {
	c, err := s.loaded(ws)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	n := len(c.ids) // appends after this are not seen; the slices before n do not change
	ids, agents, seqs, kinds, vecs := c.ids[:n], c.agents[:n], c.seqs[:n], c.kinds[:n], c.vecs[:n]
	s.mu.Unlock()
	var want [256]bool // by kind code; all true when no kind is asked
	for i := range want {
		want[i] = len(f.Kinds) == 0
	}
	for k := range f.Kinds {
		want[codeOf(k)] = true
	}
	var only map[int64]bool // with tools or sizes: the chunks that pass, from SQL
	if f.narrow() {
		if only, err = s.passing(ws, sc, f); err != nil {
			return nil, err
		}
	}
	top := make([]ranked, 0, k+1)
	for i := range ids {
		if !want[kinds[i]] || !sc.allows(agents[i], seqs[i]) || (f.From > 0 && seqs[i] < f.From) || (f.To > 0 && seqs[i] > f.To) || (only != nil && !only[ids[i]]) {
			continue
		}
		d := dot(q, vecs[i])
		if len(top) == k && d <= top[k-1].score {
			continue
		}
		at := sort.Search(len(top), func(j int) bool { return top[j].score < d })
		top = append(top, ranked{})
		copy(top[at+1:], top[at:])
		top[at] = ranked{ids[i], d}
		if len(top) > k {
			top = top[:k]
		}
	}
	return top, nil
}

// passing is the IDs of the chunks in scope and filter.
func (s *Store) passing(ws string, sc Scope, f Filter) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(sc) == 0 {
		return out, nil
	}
	cond, args := where(ws, sc, f)
	rows, err := s.db.Query(`SELECT c.id FROM chunks c WHERE `+cond, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// keyword returns the top k chunk IDs in scope and filter by BM25,
// matching any of the query's words.
func (s *Store) keyword(ws, query string, sc Scope, f Filter, k int) ([]ranked, error) {
	match := ftsQuery(query, false)
	if match == "" || len(sc) == 0 {
		return nil, nil
	}
	cond, args := where(ws, sc, f)
	rows, err := s.db.Query(`SELECT c.id, bm25(chunks_fts) FROM chunks_fts JOIN chunks c ON c.id = chunks_fts.rowid
		WHERE chunks_fts MATCH ? AND `+cond+` ORDER BY bm25(chunks_fts) LIMIT ?`, append(append([]any{match}, args...), k)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ranked
	for rows.Next() {
		var id int64
		var score float64
		if err := rows.Scan(&id, &score); err != nil {
			return nil, err
		}
		out = append(out, ranked{id, float32(-score)})
	}
	return out, rows.Err()
}

// latest returns the newest messages in scope and filter, newest first (the
// oldest, oldest first, with oldest): with words, only those whose text has
// every one of them. A message is shown by its first matching chunk.
func (s *Store) latest(ws, words string, sc Scope, f Filter, n int, oldest bool) ([]Hit, error) {
	if len(sc) == 0 {
		return nil, nil
	}
	cond, args := where(ws, sc, f)
	from := `chunks c`
	if match := ftsQuery(words, true); match != "" {
		from = `chunks_fts JOIN chunks c ON c.id = chunks_fts.rowid`
		cond = `chunks_fts MATCH ? AND ` + cond
		args = append([]any{match}, args...)
	} else if strings.TrimSpace(words) != "" {
		return nil, nil // only stopwords: nothing to match
	}
	// Newest message first, its parts in order: the first row of each
	// message is the one shown.
	order := "DESC"
	if oldest {
		order = "ASC"
	}
	rows, err := s.db.Query(`SELECT `+chunkColumns+` FROM `+from+` WHERE `+cond+`
		ORDER BY c.seq `+order+`, c.part LIMIT ?`, append(args, n*maxChunksPerMessage)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hit
	seen := map[int64]bool{}
	for rows.Next() {
		c, err := scanChunk(rows)
		if err != nil {
			return nil, err
		}
		if seen[c.Seq] || len(out) == n {
			continue
		}
		seen[c.Seq] = true
		out = append(out, Hit{Chunk: c, Via: "latest"})
	}
	return out, rows.Err()
}

// count is how many messages in scope and filter have a chunk.
func (s *Store) count(ws string, sc Scope, f Filter) (int, error) {
	if len(sc) == 0 {
		return 0, nil
	}
	cond, args := where(ws, sc, f)
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM (SELECT DISTINCT c.agent_id, c.seq FROM chunks c WHERE `+cond+`)`, args...).Scan(&n)
	return n, err
}

// ftsQuery turns free text into an FTS5 query: each word quoted (so no
// word is read as an operator), any of them may match (all of them with
// all). A word like fork_seq or run.go stays one phrase.
func ftsQuery(text string, all bool) string {
	var terms []string
	seen := map[string]bool{}
	for _, w := range strings.Fields(text) {
		w = strings.Trim(w, `"'()[]{}<>,;:!?*`)
		w = strings.ReplaceAll(w, `"`, "")
		if len([]rune(w)) < 2 || seen[strings.ToLower(w)] || stopword[strings.ToLower(w)] {
			continue
		}
		seen[strings.ToLower(w)] = true
		terms = append(terms, `"`+w+`"`)
	}
	if all {
		return strings.Join(terms, " AND ")
	}
	return strings.Join(terms, " OR ")
}

var stopword = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an and are as at be by did do does for from how i in is it of on or that the this to was we what when where which who why with you your") {
		stopword[w] = true
	}
}

// chunkColumns are the columns scanChunk reads, from chunks c.
const chunkColumns = `c.id, c.agent_id, c.seq, c.part, c.role, c.kind, c.tool, c.num, c.chars, c.at, c.text`

func scanChunk(rows *sql.Rows) (Chunk, error) {
	var c Chunk
	var at string
	err := rows.Scan(&c.ID, &c.Agent, &c.Seq, &c.Part, &c.Role, &c.Kind, &c.Tool, &c.Num, &c.Chars, &at, &c.Text)
	c.At = sqlitedb.ParseStamp(at)
	return c, err
}

// chunks loads chunks by ID.
func (s *Store) chunks(ids []int64) (map[int64]Chunk, error) {
	out := map[int64]Chunk{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.Query(`SELECT `+chunkColumns+` FROM chunks c WHERE c.id IN (`+marks(len(ids))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanChunk(rows)
		if err != nil {
			return nil, err
		}
		out[c.ID] = c
	}
	return out, rows.Err()
}

// Hit is a search result: one message (its best chunk).
type Hit struct {
	Chunk
	Score float32 `json:"score"`
	// Via says what found it: "meaning", "keyword" or "both".
	Via string `json:"via"`
}

// rrfK is the reciprocal-rank-fusion constant: ranks, not raw scores, are
// merged, so cosine and BM25 need no common scale. The smaller it is, the
// more a first place in one list counts against middling places in both.
// candidates is how many chunks each method contributes before fusion.
// keywordWeight scales the keyword list's share (the meaning list counts
// 1), and recencyWeight a third list: the candidates newest first, so of
// two close matches the newer wins. docs/recall.md has the evaluation that
// set them.
const (
	rrfK          = 10
	candidates    = 50
	keywordWeight = 0.5
	recencyWeight = 0.5
)

// SetFusion changes the fusion constants (the evaluation tries several).
func (s *Store) SetFusion(k, n int, kw, recency float32) {
	s.rrfK, s.candidates, s.kwWeight, s.recency = k, n, kw, recency
}

// Mode is which halves of a search run. history_search offers Hybrid and
// MeaningOnly; the evaluation compares all three.
type Mode int

const (
	Hybrid Mode = iota
	MeaningOnly
	KeywordOnly
)

// Query is one search.
type Query struct {
	Text   string // what to find; may be empty with Latest
	Scope  Scope
	Filter Filter
	Limit  int // hits (default 8)
	// Latest returns the newest messages that pass the filter and contain
	// every word of Text, newest first, instead of the best ranked.
	Latest bool
	Mode   Mode // which halves run (Hybrid by default); recency counts only in Hybrid
}

// Search finds the messages in scope and filter that best match the query:
// by meaning when emb is set (it embeds the query) and by keyword, fused by
// rank. One hit per message. semantic reports whether the meaning half ran.
func (s *Store) Search(ctx context.Context, ws string, emb Embedder, q Query) (hits []Hit, semantic bool, err error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 8
	}
	if q.Latest {
		hits, err := s.latest(ws, q.Text, q.Scope, q.Filter, limit, false)
		return hits, false, err
	}
	if q.Mode == KeywordOnly {
		emb = nil
	}
	var near, words []ranked
	if emb != nil {
		if vecs, err := emb.Embed(ctx, []string{q.Text}, true); err == nil && len(vecs) == 1 {
			if near, err = s.nearest(ws, quantize(vecs[0]), q.Scope, q.Filter, s.candidates); err != nil {
				return nil, false, err
			}
			semantic = true
		}
	}
	if q.Mode != MeaningOnly {
		if words, err = s.keyword(ws, q.Text, q.Scope, q.Filter, s.candidates); err != nil {
			return nil, semantic, err
		}
	}
	ids := make([]int64, 0, len(near)+len(words))
	for _, x := range append(append([]ranked{}, near...), words...) {
		ids = append(ids, x.id)
	}
	byID, err := s.chunks(ids)
	if err != nil {
		return nil, semantic, err
	}
	// Fuse by message, not chunk: a message whose one chunk matches the
	// words and another the meaning is found by both. Each list ranks a
	// message by its best chunk, and that chunk is the hit shown.
	type fused struct {
		chunk Chunk
		score float32
		best  float32 // the largest single contribution, which picks chunk
		via   string
	}
	msgs := map[[2]int64]*fused{}
	add := func(list []ranked, weight float32, name string) {
		rank := 0
		seen := map[[2]int64]bool{}
		for _, x := range list {
			c, ok := byID[x.id]
			if !ok {
				continue
			}
			key := [2]int64{c.Agent, c.Seq}
			if seen[key] {
				continue
			}
			seen[key] = true
			part := weight / float32(s.rrfK+rank+1)
			rank++
			m := msgs[key]
			if m == nil {
				msgs[key] = &fused{chunk: c, score: part, best: part, via: name}
				continue
			}
			m.score += part
			m.via = "both"
			if part > m.best {
				m.chunk, m.best = c, part
			}
		}
	}
	add(near, 1, "meaning")
	add(words, s.kwWeight, "keyword")
	all := make([]*fused, 0, len(msgs))
	for _, m := range msgs {
		all = append(all, m)
	}
	if s.recency > 0 && q.Mode == Hybrid { // by meaning alone, the cosine order stands
		sort.Slice(all, func(i, j int) bool { return all[i].chunk.Seq > all[j].chunk.Seq })
		for rank, m := range all {
			m.score += s.recency / float32(s.rrfK+rank+1)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		if all[i].chunk.Seq != all[j].chunk.Seq {
			return all[i].chunk.Seq > all[j].chunk.Seq
		}
		return all[i].chunk.Agent > all[j].chunk.Agent
	})
	for _, m := range all {
		hits = append(hits, Hit{Chunk: m.chunk, Score: m.score, Via: m.via})
		if len(hits) == limit {
			break
		}
	}
	return hits, semantic, nil
}
