package recall

import (
	"context"
	"encoding/json"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// int8 vectors keep the cosine close to float32's, and survive encoding.
func TestQuantizedDotIsCloseToCosine(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := 0; n < 200; n++ {
		a, b := make([]float32, 384), make([]float32, 384)
		for i := range a {
			a[i], b[i] = float32(r.NormFloat64()), float32(r.NormFloat64())+0.5*a[i]
		}
		na, nb := normalize(a), normalize(b)
		var want float32
		for i := range na {
			want += na[i] * nb[i]
		}
		got := dot(decode(encode(quantize(a))), quantize(b))
		if math.Abs(float64(got-want)) > 0.01 {
			t.Fatalf("dot %v, cosine %v", got, want)
		}
	}
	if dot(quantize([]float32{1, 0}), quantize([]float32{1, 0, 0})) != -2 {
		t.Fatal("vectors of different sizes compared")
	}
}

func TestFTSQueryQuotesEveryWord(t *testing.T) {
	got := ftsQuery(`Where is fork_seq set in "run.go"? NOT a OR b*`, false)
	want := `"fork_seq" OR "set" OR "run.go" OR "NOT"` // "or" is a stopword, "b" too short
	if got != want {
		t.Fatalf("ftsQuery = %s, want %s", got, want)
	}
	if all := ftsQuery("go test ./app", true); all != `"go" AND "test" AND "./app"` {
		t.Fatalf("all words: %s", all)
	}
	if ftsQuery("the a is", false) != "" {
		t.Fatal("stopwords only gave a query")
	}
}

func TestSplitOverlapsAndBounds(t *testing.T) {
	text := strings.Repeat("word ", 700) // 3500 bytes
	parts := split(text)
	if len(parts) < 4 {
		t.Fatalf("%d parts", len(parts))
	}
	for _, p := range parts {
		if len(p) > chunkChars {
			t.Fatalf("part of %d bytes", len(p))
		}
	}
	if s := split("short"); len(s) != 1 || s[0] != "short" {
		t.Fatalf("split(short) = %q", s)
	}
	if got := clip("héllo", 2); got != "h" {
		t.Fatalf("clip cut a rune: %q", got)
	}
}

// The client puts the model's query prefix in front of a query only, and
// keeps the server's order.
func TestClientPrefixesQueries(t *testing.T) {
	var inputs [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&req)
		inputs = append(inputs, req.Input)
		type item struct {
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		}
		var data []item
		for i := len(req.Input) - 1; i >= 0; i-- {
			data = append(data, item{[]float32{float32(i), 1}, i})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "bge-small-en-v1.5")
	vecs, err := c.Embed(context.Background(), []string{"a", "b"}, false)
	if err != nil || len(vecs) != 2 || vecs[0][0] != 0 || vecs[1][0] != 1 {
		t.Fatalf("passages: %v %v", vecs, err)
	}
	if _, err := c.Embed(context.Background(), []string{"q"}, true); err != nil {
		t.Fatal(err)
	}
	if inputs[0][0] != "a" || !strings.HasPrefix(inputs[1][0], "Represent this sentence") {
		t.Fatalf("inputs %q", inputs)
	}

	// The default model, CodeRankEmbed: its card's query instruction, and
	// passages (code) as they are.
	inputs = nil
	c = NewClient(srv.URL, DefaultModel)
	if c.Model() != "CodeRankEmbed" {
		t.Fatalf("default model %q", c.Model())
	}
	if _, err := c.Embed(context.Background(), []string{"func bar(n int) int"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{"nth fibonacci number"}, true); err != nil {
		t.Fatal(err)
	}
	if inputs[0][0] != "func bar(n int) int" || inputs[1][0] != "Represent this query for searching relevant code: nth fibonacci number" {
		t.Fatalf("CodeRankEmbed inputs %q", inputs)
	}
}

// A text longer than the model's context (llama-server refuses the whole
// request) is cut to fit; the others in its batch are embedded whole.
func TestClientCutsTextsLongerThanTheContext(t *testing.T) {
	const max = 100 // bytes the fake server accepts, its "tokens"
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		json.NewDecoder(r.Body).Decode(&req)
		for _, in := range req.Input {
			if len(in) > max {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
					"code": 400, "type": "exceed_context_size_error", "n_prompt_tokens": len(in), "n_ctx": max,
					"message": "input is larger than the max context size. skipping"}})
				return
			}
		}
		seen = append(seen, req.Input...)
		var data []map[string]any
		for i, in := range req.Input {
			data = append(data, map[string]any{"embedding": []float32{float32(len(in)), 1}, "index": i})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "jina-embeddings-v2-base-code")
	long := strings.Repeat("é", 400) // 800 bytes: cuts must not split a rune
	vecs, err := c.Embed(context.Background(), []string{"short", long, "also short"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 3 || vecs[0][0] != 5 || vecs[2][0] != 10 || vecs[1][0] > max || vecs[1][0] < max/2 {
		t.Fatalf("vectors %v", vecs)
	}
	for _, s := range seen {
		if !utf8.ValidString(s) {
			t.Fatalf("cut inside a rune: %q", s)
		}
	}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"type":"server_error"}}`, http.StatusBadRequest)
	})
	if _, err := c.Embed(context.Background(), []string{"x"}, false); err == nil {
		t.Fatal("another 400 was not an error")
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"":                          {},
		"30m":                       now.Add(-30 * time.Minute),
		"2h":                        now.Add(-2 * time.Hour),
		"1.5d":                      now.Add(-36 * time.Hour),
		"1w":                        now.Add(-7 * 24 * time.Hour),
		"90s":                       now.Add(-90 * time.Second),
		"1h30m":                     now.Add(-90 * time.Minute),
		"2026-12-20 15:04":          time.Date(2026, 12, 20, 15, 4, 0, 0, time.UTC),
		"2026-12-20 15:04 UTC":      time.Date(2026, 12, 20, 15, 4, 0, 0, time.UTC),
		"2026-12-19":                time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC),
		"2026-12-20T15:04:05+02:00": time.Date(2026, 12, 20, 13, 4, 5, 0, time.UTC),
	} {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"yesterday", "-2h", "2 hours"} {
		if _, err := parseSince(bad, now); err == nil {
			t.Errorf("parseSince(%q) accepted", bad)
		}
	}
}
