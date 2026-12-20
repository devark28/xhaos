package main

import (
	"context"
	"crypto/sha256"
	"encoding/gob"
	"errors"
	"os"

	"github.com/devark28/xhaos/app/recall"
)

// cache is an Embedder that remembers the chunks it embedded, in a file, so
// a second run over the same corpus (other fusion settings, other queries)
// does not wait for the model again. Queries are always embedded, so their
// latency is measured.
type cache struct {
	next recall.Embedder
	path string
	vecs map[[32]byte][]float32
	new  int
}

func openCache(path string, next recall.Embedder) (*cache, error) {
	c := &cache{next: next, path: path, vecs: map[[32]byte][]float32{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return c, gob.NewDecoder(f).Decode(&c.vecs)
}

func (c *cache) key(text string, query bool) [32]byte {
	kind := "doc\x00"
	if query {
		kind = "query\x00"
	}
	return sha256.Sum256([]byte(c.next.Model() + "\x00" + kind + text))
}

func (c *cache) Model() string { return c.next.Model() }

func (c *cache) Embed(ctx context.Context, texts []string, query bool) ([][]float32, error) {
	if query {
		return c.next.Embed(ctx, texts, query)
	}
	out := make([][]float32, len(texts))
	var miss []string
	var at []int
	for i, t := range texts {
		if v, ok := c.vecs[c.key(t, query)]; ok {
			out[i] = v
		} else {
			miss = append(miss, t)
			at = append(at, i)
		}
	}
	if len(miss) > 0 {
		got, err := c.next.Embed(ctx, miss, query)
		if err != nil {
			return nil, err
		}
		for j, v := range got {
			out[at[j]] = v
			c.vecs[c.key(miss[j], query)] = v
			c.new++
		}
	}
	return out, nil
}

func (c *cache) save() error {
	if c.new == 0 {
		return nil
	}
	tmp := c.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := gob.NewEncoder(f).Encode(c.vecs); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}
