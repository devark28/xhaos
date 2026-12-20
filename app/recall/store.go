package recall

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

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
	at           TEXT NOT NULL,
	text         TEXT NOT NULL,
	UNIQUE (workspace_id, seq, part)
);
CREATE INDEX IF NOT EXISTS chunks_by_agent ON chunks (workspace_id, agent_id, seq);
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
}

// vectors are one workspace's embedded chunks, for the scan.
type vectors struct {
	ids    []int64
	agents []int64
	seqs   []int64
	vecs   []Vec
}

// OpenStore opens (creating) recall.db at path. model is the embedding
// model in use: vectors made by another one are dropped (they do not
// compare), and their chunks are embedded again.
func OpenStore(path, model string) (*Store, error) {
	db, err := sqlitedb.Open(path)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate recall: %w", err)
	}
	if model != "" {
		if _, err := db.Exec(`DELETE FROM vectors WHERE model != ?`, model); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Store{db: db, cache: map[string]*vectors{}, model: model, rrfK: rrfK, candidates: candidates, kwWeight: keywordWeight}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Chunk is a stored piece of a message.
type Chunk struct {
	ID    int64     `json:"-"`
	Agent int64     `json:"agent"`
	Seq   int64     `json:"seq"`
	Part  int       `json:"part"`
	Role  string    `json:"role"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
}

// add stores one message's pieces and their keyword index entries. A
// message indexed before (a restart mid-batch) is skipped.
func (s *Store) add(tx *sql.Tx, ws string, agentID, seq int64, at time.Time, pieces []Piece) error {
	for _, p := range pieces {
		res, err := tx.Exec(`INSERT OR IGNORE INTO chunks (workspace_id, agent_id, seq, part, role, at, text) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			ws, agentID, seq, p.Part, p.Role, sqlitedb.Stamp(at), p.Text)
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

// pending returns up to limit chunks of ws without a vector, newest first:
// those after start_seq, or all with backfill.
func (s *Store) pending(ws string, backfill bool, limit int) ([]Chunk, error) {
	rows, err := s.db.Query(`SELECT c.id, c.agent_id, c.seq, c.role, c.text FROM chunks c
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
		if err := rows.Scan(&c.ID, &c.Agent, &c.Seq, &c.Role, &c.Text); err != nil {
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
			c.ids, c.agents, c.seqs, c.vecs = append(c.ids, ch.ID), append(c.agents, ch.Agent), append(c.seqs, ch.Seq), append(c.vecs, qs[i])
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
	rows, err := s.db.Query(`SELECT c.id, c.agent_id, c.seq, v.vec FROM vectors v JOIN chunks c ON c.id = v.chunk_id WHERE c.workspace_id = ? ORDER BY c.id`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	c := &vectors{}
	for rows.Next() {
		var id, agent, seq int64
		var blob []byte
		if err := rows.Scan(&id, &agent, &seq, &blob); err != nil {
			return nil, err
		}
		c.ids, c.agents, c.seqs, c.vecs = append(c.ids, id), append(c.agents, agent), append(c.seqs, seq), append(c.vecs, decode(blob))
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

func (sc Scope) ids() []any {
	out := make([]any, 0, len(sc))
	for id := range sc {
		out = append(out, id)
	}
	return out
}

type ranked struct {
	id    int64
	score float32
}

// nearest scans ws's vectors in scope and returns the top k chunk IDs.
func (s *Store) nearest(ws string, q Vec, sc Scope, k int) ([]ranked, error) {
	c, err := s.loaded(ws)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	n := len(c.ids) // appends after this are not seen; the slices before n do not change
	ids, agents, seqs, vecs := c.ids[:n], c.agents[:n], c.seqs[:n], c.vecs[:n]
	s.mu.Unlock()
	top := make([]ranked, 0, k+1)
	for i := range ids {
		if !sc.allows(agents[i], seqs[i]) {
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

// keyword returns the top k chunk IDs in scope by BM25, matching any of the
// query's words.
func (s *Store) keyword(ws, query string, sc Scope, k int) ([]ranked, error) {
	match := ftsQuery(query)
	if match == "" || len(sc) == 0 {
		return nil, nil
	}
	ids := sc.ids()
	args := append([]any{match, ws}, ids...)
	// Over-fetch: chunks past a fork point are dropped after.
	args = append(args, k*4)
	rows, err := s.db.Query(`SELECT c.id, c.agent_id, c.seq, bm25(chunks_fts) FROM chunks_fts JOIN chunks c ON c.id = chunks_fts.rowid
		WHERE chunks_fts MATCH ? AND c.workspace_id = ? AND c.agent_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)
		ORDER BY bm25(chunks_fts) LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ranked
	for rows.Next() {
		var id, agent, seq int64
		var score float64
		if err := rows.Scan(&id, &agent, &seq, &score); err != nil {
			return nil, err
		}
		if sc.allows(agent, seq) && len(out) < k {
			out = append(out, ranked{id, float32(-score)})
		}
	}
	return out, rows.Err()
}

// ftsQuery turns free text into an FTS5 query: each word quoted (so no
// word is read as an operator), any of them may match. A word like
// fork_seq or run.go stays one phrase.
func ftsQuery(text string) string {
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
	return strings.Join(terms, " OR ")
}

var stopword = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an and are as at be by did do does for from how i in is it of on or that the this to was we what when where which who why with you your") {
		stopword[w] = true
	}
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
	rows, err := s.db.Query(`SELECT id, agent_id, seq, part, role, at, text FROM chunks WHERE id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c Chunk
		var at string
		if err := rows.Scan(&c.ID, &c.Agent, &c.Seq, &c.Part, &c.Role, &at, &c.Text); err != nil {
			return nil, err
		}
		c.At = sqlitedb.ParseStamp(at)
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
// candidates is how many chunks each method contributes before fusion, and
// keywordWeight scales the keyword list's share (the meaning list counts 1).
// docs/recall.md has the evaluation that set them.
const (
	rrfK          = 60
	candidates    = 50
	keywordWeight = 1
)

// SetFusion changes the fusion constants (the evaluation tries several).
func (s *Store) SetFusion(k, n int, kw float32) { s.rrfK, s.candidates, s.kwWeight = k, n, kw }

// Search finds the messages in scope that best match query: by meaning when
// emb is set (it embeds the query) and by keyword, fused by rank. One hit per
// message. semantic reports whether the meaning half ran.
func (s *Store) Search(ctx context.Context, ws, query string, emb Embedder, sc Scope, limit int) (hits []Hit, semantic bool, err error) {
	return s.SearchBy(ctx, ws, query, emb, sc, limit, Hybrid)
}

// Mode is which halves of a search run (the evaluation compares them).
type Mode int

const (
	Hybrid Mode = iota
	MeaningOnly
	KeywordOnly
)

// SearchBy is Search with only the halves mode names.
func (s *Store) SearchBy(ctx context.Context, ws, query string, emb Embedder, sc Scope, limit int, mode Mode) (hits []Hit, semantic bool, err error) {
	if mode == KeywordOnly {
		emb = nil
	}
	if limit <= 0 {
		limit = 8
	}
	var near, words []ranked
	if emb != nil {
		if vecs, err := emb.Embed(ctx, []string{query}, true); err == nil && len(vecs) == 1 {
			if near, err = s.nearest(ws, quantize(vecs[0]), sc, s.candidates); err != nil {
				return nil, false, err
			}
			semantic = true
		}
	}
	if mode != MeaningOnly {
		if words, err = s.keyword(ws, query, sc, s.candidates); err != nil {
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
