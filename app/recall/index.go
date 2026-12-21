package recall

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/eventlog"
)

// Indexer keeps recall.db up to date with the main event log, and embeds
// chunks in the background.
type Indexer struct {
	main  *sql.DB // the main database: read only, in short queries
	store *Store
	emb   Embedder // nil: keyword search only
	// Backfill embeds chunks from before recall began too.
	backfill bool

	text sync.Mutex // one indexText at a time (the worker, and a search catching up)

	mu   sync.Mutex
	down error     // the embedder's latest failure, nil when it answers
	at   time.Time // when it failed
}

// Every how long the indexer looks for new events, and how long it waits
// after the embedder failed.
const (
	pollEvery = 3 * time.Second
	retryDown = 30 * time.Second
	readBatch = 500 // events read from the main database per query
	// roundBatches bounds one round's reading (the worker's, or a search
	// catching up), so a long log is indexed a piece at a time between the
	// server's own queries, and a search never waits for all of it.
	roundBatches = 20
	embedRun     = 32 // chunks embedded per round, between looks at the log
)

func NewIndexer(main *sql.DB, store *Store, emb Embedder, backfill bool) *Indexer {
	return &Indexer{main: main, store: store, emb: emb, backfill: backfill}
}

// Run indexes until ctx ends.
func (ix *Indexer) Run(ctx context.Context) {
	for {
		busy := false
		for _, ws := range ix.workspaces() {
			more, err := ix.indexText(ws, roundBatches)
			if err != nil {
				slog.Warn("recall: index", "workspace", ws, "err", err)
			}
			busy = busy || more
			if ix.embedSome(ctx, ws) {
				busy = true
			}
		}
		wait := pollEvery
		if busy {
			wait = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (ix *Indexer) workspaces() []string {
	rows, err := ix.main.Query(`SELECT id FROM workspaces ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// indexText chunks the agent.messages after the workspace's watermark, at
// most batches reads of the log (0: all); more reports there is more. The
// first time, it notes where the log ends: chunks after that are embedded,
// those before only with backfill.
func (ix *Indexer) indexText(ws string, batches int) (more bool, err error) {
	ix.text.Lock()
	defer ix.text.Unlock()
	var after int64
	err = ix.store.db.QueryRow(`SELECT seq FROM progress WHERE workspace_id = ?`, ws).Scan(&after)
	if err == sql.ErrNoRows {
		end, err := eventlog.LastSeq(ix.main, ws)
		if err != nil {
			return false, err
		}
		if _, err := ix.store.db.Exec(`INSERT INTO progress (workspace_id, seq, start_seq) VALUES (?, 0, ?)`, ws, end); err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	}
	for n := 0; batches == 0 || n < batches; n++ {
		events, err := eventlog.List(ix.main, ws, after, readBatch)
		if err != nil || len(events) == 0 {
			return false, err
		}
		tx, err := ix.store.db.Begin()
		if err != nil {
			return false, err
		}
		for _, e := range events {
			if e.Kind != agent.EventMessage {
				continue
			}
			var m agent.MessageData
			if json.Unmarshal(e.Data, &m) != nil {
				continue
			}
			if err := ix.store.addCalls(tx, ws, e.AgentID, m.Calls); err != nil {
				tx.Rollback()
				return false, err
			}
			pieces := Pieces(m, func(id string) string { return toolOf(tx, ws, e.AgentID, id) })
			if err := ix.store.add(tx, ws, e.AgentID, e.Seq, e.At, pieces); err != nil {
				tx.Rollback()
				return false, err
			}
		}
		after = events[len(events)-1].Seq
		if _, err := tx.Exec(`UPDATE progress SET seq = ? WHERE workspace_id = ?`, after, ws); err != nil {
			tx.Rollback()
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		if len(events) < readBatch {
			return false, nil
		}
	}
	return true, nil
}

// embedSome embeds one round of ws's chunks that have no vector; it reports
// whether there may be more.
func (ix *Indexer) embedSome(ctx context.Context, ws string) bool {
	if ix.emb == nil {
		return false
	}
	ix.mu.Lock()
	wait := ix.down != nil && time.Since(ix.at) < retryDown
	ix.mu.Unlock()
	if wait {
		return false
	}
	chunks, err := ix.store.pending(ws, ix.backfill, embedRun)
	if err != nil || len(chunks) == 0 {
		return false
	}
	texts := make([]string, len(chunks))
	for i, c := range chunks {
		texts[i] = c.Text
	}
	vecs, err := ix.emb.Embed(ctx, texts, false)
	ix.mu.Lock()
	ix.down, ix.at = err, time.Now()
	ix.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("recall: embed", "err", err)
		}
		return false
	}
	if err := ix.store.putVectors(ws, ix.emb.Model(), chunks, vecs); err != nil {
		slog.Warn("recall: store vectors", "err", err)
		return false
	}
	return len(chunks) == embedRun
}

// Sync indexes ws's log and embeds every pending chunk now, then returns
// (tests and the evaluation; the server uses Run).
func (ix *Indexer) Sync(ctx context.Context, ws string) error {
	if _, err := ix.indexText(ws, 0); err != nil {
		return err
	}
	for ix.embedSome(ctx, ws) {
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.down
}

// Status says how far indexing and embedding are, for the tool's answer.
type Status struct {
	Chunks   int
	Embedded int
	Down     error // the embedder's last failure
}

func (ix *Indexer) Status(ws string) Status {
	var st Status
	ix.store.db.QueryRow(`SELECT COUNT(*) FROM chunks WHERE workspace_id = ?`, ws).Scan(&st.Chunks)
	ix.store.db.QueryRow(`SELECT COUNT(*) FROM vectors v JOIN chunks c ON c.id = v.chunk_id WHERE c.workspace_id = ?`, ws).Scan(&st.Embedded)
	ix.mu.Lock()
	st.Down = ix.down
	ix.mu.Unlock()
	return st
}

// Embedder returns the embedder when it is answering (or not yet tried),
// else nil: a search then skips the meaning half instead of waiting.
func (ix *Indexer) Embedder() Embedder {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.emb == nil || ix.down != nil && time.Since(ix.at) < retryDown {
		return nil
	}
	return ix.emb
}
