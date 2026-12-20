package recall

import (
	"math/rand"
	"path/filepath"
	"testing"
)

// The vector scan's cost, for docs/recall.md: go test -bench . -run x ./app/recall
// (benchN vectors of benchDim, bge-small's size).
const (
	benchN   = 100_000
	benchDim = 384
)

func randomVec(r *rand.Rand) Vec {
	v := make([]float32, benchDim)
	for i := range v {
		v[i] = float32(r.NormFloat64())
	}
	return quantize(v)
}

// BenchmarkScan is one search's scan of benchN vectors held in memory.
func BenchmarkScan(b *testing.B) {
	r := rand.New(rand.NewSource(1))
	c := &vectors{}
	for i := range benchN {
		c.ids, c.agents, c.seqs, c.vecs = append(c.ids, int64(i)), append(c.agents, int64(i%7)), append(c.seqs, int64(i)), append(c.vecs, randomVec(r))
	}
	s := &Store{cache: map[string]*vectors{"w": c}}
	sc := Scope{}
	for a := range int64(7) {
		sc[a] = 0
	}
	q := randomVec(r)
	b.ResetTimer()
	for range b.N {
		if top, err := s.nearest("w", q, sc, 50); err != nil || len(top) != 50 {
			b.Fatal(err, len(top))
		}
	}
}

// BenchmarkLoad is a workspace's first search after a start: reading
// benchN vectors from recall.db into memory.
func BenchmarkLoad(b *testing.B) {
	s, err := OpenStore(filepath.Join(b.TempDir(), "recall.db"), "m")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	r := rand.New(rand.NewSource(1))
	tx, err := s.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	for i := range benchN {
		if _, err := tx.Exec(`INSERT INTO chunks (id, workspace_id, agent_id, seq, part, role, at, text) VALUES (?, 'w', 1, ?, 0, 'agent', '', '')`, i+1, i+1); err != nil {
			b.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO vectors (chunk_id, model, vec) VALUES (?, 'm', ?)`, i+1, encode(randomVec(r))); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		s.mu.Lock()
		delete(s.cache, "w")
		s.mu.Unlock()
		c, err := s.loaded("w")
		if err != nil || len(c.ids) != benchN {
			b.Fatal(err)
		}
	}
}
