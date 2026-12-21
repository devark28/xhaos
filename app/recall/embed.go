package recall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/devark28/xhaos/app/localhttp"
)

// Embedder turns texts into vectors. Query marks a search query, which some
// models want with an instruction in front.
type Embedder interface {
	Embed(ctx context.Context, texts []string, query bool) ([][]float32, error)
	// Model names the model, so vectors of another model are not mixed in.
	Model() string
}

// Model is what a model needs around its input.
type Model struct {
	Name        string // as stored with each vector
	QueryPrefix string // in front of a search query
	DocPrefix   string // in front of a passage
}

// DefaultModel is the embedding model a server runs unless told otherwise
// (-recall-model): agent histories are mostly code (commands, writes, tool
// output), and of the models tried it is the one that finds code asked for
// by what it does. docs/recall.md has the evaluation.
const DefaultModel = "CodeRankEmbed"

// Models are the embedding models recall knows; others run with no prefix.
// A query prefix is what the model's card says to put before a search
// query (CodeRankEmbed's: "Represent this query for searching relevant
// code: "); passages go in as they are.
var Models = map[string]Model{
	"bge-small-en-v1.5":            {Name: "bge-small-en-v1.5", QueryPrefix: "Represent this sentence for searching relevant passages: "},
	"jina-embeddings-v2-base-code": {Name: "jina-embeddings-v2-base-code"},
	"CodeRankEmbed":                {Name: "CodeRankEmbed", QueryPrefix: "Represent this query for searching relevant code: "},
	"Qwen3-Embedding-0.6B":         {Name: "Qwen3-Embedding-0.6B", QueryPrefix: "Instruct: Given a question about a coding agent's past work, retrieve the conversation turns that answer it\nQuery: "},
}

// Client asks a local llama-server started with --embedding for vectors
// (its OpenAI-compatible /v1/embeddings), on a Unix socket or a URL.
type Client struct {
	base  string
	http  *http.Client
	model Model
	batch int // texts per request
}

// NewClient returns a client for the server at addr (unix:/path.sock or a
// base URL) running the named model.
func NewClient(addr, model string) *Client {
	base, hc := localhttp.New(addr)
	hc.Timeout = 120 * time.Second
	m, ok := Models[model]
	if !ok {
		m = Model{Name: model}
	}
	return &Client{base: base, http: hc, model: m, batch: 8}
}

func (c *Client) Model() string { return c.model.Name }

// Embed returns one vector per text, in order.
func (c *Client) Embed(ctx context.Context, texts []string, query bool) ([][]float32, error) {
	prefix := c.model.DocPrefix
	if query {
		prefix = c.model.QueryPrefix
	}
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += c.batch {
		batch := texts[start:min(start+c.batch, len(texts))]
		in := make([]string, len(batch))
		for i, t := range batch {
			in[i] = prefix + t
		}
		vecs, err := c.request(ctx, in)
		var long *tooLong
		if errors.As(err, &long) {
			// One of them is longer than the model's context: embed them
			// one at a time, cutting the long ones to fit.
			vecs = vecs[:0]
			for _, t := range in {
				v, err := c.fitted(ctx, t)
				if err != nil {
					return nil, err
				}
				vecs = append(vecs, v)
			}
		} else if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

// fitted embeds one text, cutting its end off until it fits the model's
// context (code and hashes run to many tokens per character). The vector
// is then of its start; the keyword index keeps the whole text.
func (c *Client) fitted(ctx context.Context, text string) ([]float32, error) {
	for range 8 {
		vecs, err := c.request(ctx, []string{text})
		var long *tooLong
		if !errors.As(err, &long) {
			if err != nil {
				return nil, err
			}
			return vecs[0], nil
		}
		keep := len(text) * 3 / 4
		if long.tokens > 0 && long.max > 0 {
			keep = min(keep, len(text)*long.max/long.tokens*9/10)
		}
		for keep > 0 && !utf8.RuneStart(text[keep]) {
			keep--
		}
		if keep < 64 {
			break
		}
		text = text[:keep]
	}
	return nil, errors.New("embedding server: text does not fit the model's context even cut short")
}

// tooLong is the server's answer to an input longer than its context.
type tooLong struct{ tokens, max int }

func (e *tooLong) Error() string {
	return fmt.Sprintf("embedding input of %d tokens is longer than the model's %d", e.tokens, e.max)
}

func (c *Client) request(ctx context.Context, texts []string) ([][]float32, error) {
	body, _ := json.Marshal(map[string]any{"input": texts})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedding server unreachable: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusBadRequest {
		var e struct {
			Error struct {
				Type   string `json:"type"`
				Tokens int    `json:"n_prompt_tokens"`
				Ctx    int    `json:"n_ctx"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error.Type == "exceed_context_size_error" {
			return nil, &tooLong{tokens: e.Error.Tokens, max: e.Error.Ctx}
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embedding server answered %d: %s", resp.StatusCode, strings.TrimSpace(string(raw[:min(len(raw), 200)])))
	}
	var r struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("embedding answer: %w", err)
	}
	if len(r.Data) != len(texts) {
		return nil, fmt.Errorf("embedding answer has %d vectors for %d texts", len(r.Data), len(texts))
	}
	out := make([][]float32, len(texts))
	for _, d := range r.Data {
		if d.Index < 0 || d.Index >= len(texts) || len(d.Embedding) == 0 {
			return nil, errors.New("embedding answer has a bad vector")
		}
		out[d.Index] = d.Embedding
	}
	return out, nil
}
