// Command recall-eval measures history search on a corpus of agent
// histories with known answers: recall@5 by meaning, by keyword and both
// fused, plus how fast the embedding model indexes and answers.
//
//	recall-eval -corpus cmd/recall-eval/testdata/synthetic.json -url http://127.0.0.1:8090 -model bge-small-en-v1.5
//
// Without -url only keyword search is measured. The corpus format is in
// README.md; it runs in a temporary database and touches nothing else.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/devark28/xhaos/app/agent"
	"github.com/devark28/xhaos/app/backend"
	"github.com/devark28/xhaos/app/eventlog"
	"github.com/devark28/xhaos/app/llm"
	"github.com/devark28/xhaos/app/project"
	"github.com/devark28/xhaos/app/recall"
	"github.com/devark28/xhaos/app/workspace"
)

const ws = workspace.DefaultID

// Corpus is agents' histories and queries whose answers are known.
type Corpus struct {
	// ScopeAgent is the agent queries are asked as (key); its project's
	// agents are searched, as with scope "project".
	ScopeAgent string        `json:"scope_agent"`
	Agents     []CorpusAgent `json:"agents"`
	Queries    []Query       `json:"queries"`
}

type CorpusAgent struct {
	Key      string    `json:"key"`
	Title    string    `json:"title"`
	Project  string    `json:"project"`
	Messages []Message `json:"messages"`
}

type Message struct {
	ID      string   `json:"id,omitempty"` // named when a query's answer
	From    string   `json:"from"`         // owner, agent, tool, channel, compaction
	Body    string   `json:"body,omitempty"`
	Calls   []Call   `json:"calls,omitempty"`
	Results []string `json:"results,omitempty"`
	// Data is a real message, as stored (exports); the fields above are unused.
	Data *agent.MessageData `json:"-"`
}

type Call struct {
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

type Query struct {
	// As is the agent asking (its key; default the corpus's scope_agent):
	// the search covers its project.
	As      string   `json:"as,omitempty"`
	Q       string   `json:"q"`
	Kind    string   `json:"kind"`    // decision, lookup, behaviour
	Answers []string `json:"answers"` // message IDs; one in the top five is a hit
}

// Result is one model's numbers, also written as JSON with -json.
type Result struct {
	Model        string              `json:"model"`
	Corpus       string              `json:"corpus"`
	Messages     int                 `json:"messages"`
	Chunks       int                 `json:"chunks"`
	EmbedSeconds float64             `json:"embedSeconds"`
	ChunksPerSec float64             `json:"chunksPerSec"` // of the chunks the model embedded (not from -cache)
	Embedded     int                 `json:"embedded"`     // chunks the model embedded this run
	RecallBytes  int64               `json:"recallBytes"`  // recall.db's size on disk (with its WAL)
	QueryP50ms   float64             `json:"queryP50ms"`
	QueryP90ms   float64             `json:"queryP90ms"`
	RecallAt5    map[string]float64  `json:"recallAt5"`    // mode -> all queries
	RecallByKind map[string]float64  `json:"recallByKind"` // "mode/kind" -> share
	Misses       map[string][]string `json:"misses"`       // mode -> queries not found
	// Ranks is each query's first answer among the hits, from 1 (0: not in
	// the first rankDepth), per mode.
	Ranks map[string]map[string]int `json:"ranks"`
}

// rankDepth is how many hits are read to rank a query's answer; recall@5
// counts ranks 1 to 5.
const rankDepth = 20

var from = map[string]string{"owner": agent.FromOwner, "agent": agent.FromAgent, "tool": agent.FromTool, "channel": agent.FromChannel, "compaction": agent.FromCompaction}

func main() {
	corpusPath := flag.String("corpus", "cmd/recall-eval/testdata/synthetic.json", "the corpus (README.md)")
	url := flag.String("url", "", "llama-server --embedding base URL (or unix:/path.sock); empty: keyword only")
	model := flag.String("model", "bge-small-en-v1.5", "the model the server runs (recall.Models names its prefixes)")
	jsonOut := flag.String("json", "", "append the result as one JSON line to this file")
	events := flag.String("events", "", "a folder of event-log exports (<agent>.jsonl): real histories, loaded instead of the corpus's agents; their messages are named <agent>:<seq>")
	cachePath := flag.String("cache", "", "a file keeping embeddings between runs (per model: name it after the model); embed time then counts only what was new")
	queriesPath := flag.String("queries", "", "the queries (a corpus file with only scope_agent and queries), for -events")
	distractors := flag.String("distractors", "", "a folder of event-log exports added to the corpus's agents, in the project of its scope_agent: real histories as noise around a synthetic corpus")
	show := flag.Int("show", 0, "print the first N hits of each query that missed, to see what outranked its answer")
	fusions := flag.String("fusion", "60:50", "hybrid fusion settings to try, k:candidates[:keyword weight[:recency weight]] comma-separated (recall.Store.SetFusion); each is a mode hybrid-k-n")
	flag.Parse()

	if *queriesPath != "" {
		*corpusPath = *queriesPath
	}
	raw, err := os.ReadFile(*corpusPath)
	if err != nil {
		log.Fatal(err)
	}
	var c Corpus
	if err := json.Unmarshal(raw, &c); err != nil {
		log.Fatalf("corpus: %v", err)
	}
	if *events != "" {
		if c.Agents, err = exports(*events); err != nil {
			log.Fatalf("events: %v", err)
		}
	}
	if *distractors != "" {
		more, err := exports(*distractors)
		if err != nil {
			log.Fatalf("distractors: %v", err)
		}
		project := ""
		for _, a := range c.Agents {
			if a.Key == c.ScopeAgent {
				project = a.Project
			}
		}
		for i := range more {
			more[i].Project = project
		}
		c.Agents = append(c.Agents, more...)
	}
	dir, err := os.MkdirTemp("", "recall-eval-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	s, err := backend.Open(filepath.Join(dir, "xhaos.db"), backend.Options{DisableRuns: true})
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	where, scopes, err := load(s, dir, c)
	if err != nil {
		log.Fatal(err)
	}
	// Queries whose answers were not loaded (a corpus cut down to some
	// agents) are left out, and counted.
	var asked []Query
	for _, q := range c.Queries {
		for _, id := range q.Answers {
			if _, ok := where[id]; ok {
				asked = append(asked, q)
				break
			}
		}
	}
	if skipped := len(c.Queries) - len(asked); skipped > 0 {
		log.Printf("%d of %d queries have no answer in what was loaded; left out", skipped, len(c.Queries))
	}
	c.Queries = asked

	var emb recall.Embedder
	var ce *cache
	name := "keyword-only"
	if *url != "" {
		emb = recall.NewClient(*url, *model)
		name = *model
		if *cachePath != "" {
			if ce, err = openCache(*cachePath, emb); err != nil {
				log.Fatalf("cache: %v", err)
			}
			defer func() {
				if err := ce.save(); err != nil {
					log.Printf("cache: %v", err)
				}
			}()
			emb = ce
		}
	}
	store, err := recall.OpenStore(filepath.Join(dir, "recall.db"), name)
	if err != nil {
		log.Fatal(err)
	}
	defer store.Close()
	ix := recall.NewIndexer(s.DB(), store, emb, true)
	ctx := context.Background()
	start := time.Now()
	if err := ix.Sync(ctx, ws); err != nil {
		log.Fatalf("index: %v", err)
	}
	took := time.Since(start).Seconds()
	st := ix.Status(ws)

	res := Result{Model: name, Corpus: filepath.Base(*corpusPath), Messages: len(where), Chunks: st.Chunks,
		RecallAt5: map[string]float64{}, RecallByKind: map[string]float64{}, Misses: map[string][]string{}, Ranks: map[string]map[string]int{}}
	for _, f := range []string{"recall.db", "recall.db-wal"} {
		if fi, err := os.Stat(filepath.Join(dir, f)); err == nil {
			res.RecallBytes += fi.Size()
		}
	}
	if emb != nil {
		res.EmbedSeconds, res.Embedded = took, st.Embedded
		if ce != nil {
			res.Embedded = ce.new
		}
		res.ChunksPerSec = float64(res.Embedded) / took
	}
	modes := []mode{{"keyword", recall.KeywordOnly, 60, 50, 1, 0}}
	if emb != nil {
		modes = append(modes, mode{"meaning", recall.MeaningOnly, 60, 50, 1, 0})
		for _, f := range strings.Split(*fusions, ",") {
			var k, n int
			w, r := 1.0, 0.0
			p := strings.Split(f, ":")
			if len(p) < 2 || len(p) > 4 {
				log.Fatalf("-fusion %q: want k:n[:w[:r]]", f)
			}
			var errs [4]error
			_, errs[0] = fmt.Sscan(p[0], &k)
			_, errs[1] = fmt.Sscan(p[1], &n)
			if len(p) > 2 {
				_, errs[2] = fmt.Sscan(p[2], &w)
			}
			if len(p) > 3 {
				_, errs[3] = fmt.Sscan(p[3], &r)
			}
			if errors.Join(errs[:]...) != nil {
				log.Fatalf("-fusion %q: want k:n[:w[:r]]", f)
			}
			modes = append(modes, mode{fmt.Sprintf("hybrid-%s", strings.ReplaceAll(f, ":", "-")), recall.Hybrid, k, n, float32(w), float32(r)})
		}
	}
	var lat []float64
	for _, m := range modes {
		store.SetFusion(m.k, m.n, m.w, m.r)
		found, perKind, ofKind := 0, map[string]int{}, map[string]int{}
		res.Ranks[m.name] = map[string]int{}
		for _, q := range c.Queries {
			t0 := time.Now()
			as := q.As
			if as == "" {
				as = c.ScopeAgent
			}
			scope, ok := scopes[as]
			if !ok {
				log.Fatalf("query %q: no agent %q", q.Q, as)
			}
			hits, _, err := store.Search(ctx, ws, emb, recall.Query{Text: q.Q, Scope: scope, Limit: rankDepth, Mode: m.mode})
			if err != nil {
				log.Fatalf("search %q: %v", q.Q, err)
			}
			if m.mode == recall.Hybrid && len(lat) < len(c.Queries) {
				lat = append(lat, float64(time.Since(t0).Microseconds())/1000)
			}
			ofKind[q.Kind]++
			r := rank(hits, q.Answers, where)
			res.Ranks[m.name][q.Q] = r
			if r >= 1 && r <= 5 {
				found++
				perKind[q.Kind]++
			} else {
				res.Misses[m.name] = append(res.Misses[m.name], q.Q)
				for i, h := range hits[:min(*show, len(hits))] {
					text := strings.Join(strings.Fields(h.Text), " ")
					fmt.Printf("    %s %q #%d: #%d seq %d %s: %.100s\n", m.name, q.Q, i+1, h.Agent, h.Seq, h.Kind, text)
				}
			}
		}
		res.RecallAt5[m.name] = float64(found) / float64(len(c.Queries))
		for k, n := range ofKind {
			res.RecallByKind[m.name+"/"+k] = float64(perKind[k]) / float64(n)
		}
	}
	if len(lat) > 0 {
		sort.Float64s(lat)
		res.QueryP50ms, res.QueryP90ms = lat[len(lat)/2], lat[len(lat)*9/10]
	}
	print(res, modes)
	if *jsonOut != "" {
		f, err := os.OpenFile(*jsonOut, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			log.Fatal(err)
		}
		line, _ := json.Marshal(res)
		f.Write(append(line, '\n'))
		f.Close()
	}
}

// load writes the corpus into the database: one agent per corpus agent, its
// messages in order. It returns where each named message landed, and each
// agent's search scope (its project's agents).
func load(s *backend.Services, dir string, c Corpus) (map[string][2]int64, map[string]recall.Scope, error) {
	projects := map[string]int64{}
	store := agent.NewStore(s.DB(), nil)
	where := map[string][2]int64{}
	ids := map[string]agent.Agent{}
	for _, ca := range c.Agents {
		pid, ok := projects[ca.Project]
		if !ok {
			folder := filepath.Join(dir, "projects", ca.Project)
			if err := os.MkdirAll(folder, 0o755); err != nil {
				return nil, nil, err
			}
			p, err := project.NewService(s.DB()).Add(project.AddRequest{WorkspaceID: ws, Path: folder, Name: ca.Project})
			if err != nil {
				return nil, nil, err
			}
			pid, projects[ca.Project] = p.ID, p.ID
		}
		a, err := s.Agents.Create(agent.CreateRequest{IdempotencyKey: ca.Key, WorkspaceID: ws, Title: ca.Title, ProjectID: pid})
		if err != nil {
			return nil, nil, err
		}
		ids[ca.Key] = a
		var open []llm.ToolCall // the last reply's calls, answered by the next tool message
		for i, m := range ca.Messages {
			if m.Data != nil {
				if err := store.Append(ws, a.ID, *m.Data); err != nil {
					return nil, nil, err
				}
				seq, err := eventlog.LastSeq(s.DB(), ws)
				if err != nil {
					return nil, nil, err
				}
				where[m.ID] = [2]int64{a.ID, seq}
				continue
			}
			md := agent.MessageData{From: from[m.From], Body: m.Body}
			if md.From == "" {
				return nil, nil, fmt.Errorf("%s message %d: unknown from %q", ca.Key, i, m.From)
			}
			for j, call := range m.Calls {
				in, _ := json.Marshal(call.Input)
				md.Calls = append(md.Calls, llm.ToolCall{ID: fmt.Sprintf("%s-%d-%d", ca.Key, i, j), Name: call.Name, Input: in})
			}
			for j, r := range m.Results {
				id := fmt.Sprintf("r-%d", j)
				if j < len(open) {
					id = open[j].ID
				}
				md.Results = append(md.Results, llm.ToolResult{CallID: id, Content: r})
			}
			open = md.Calls
			if err := store.Append(ws, a.ID, md); err != nil {
				return nil, nil, err
			}
			if m.ID != "" {
				seq, err := eventlog.LastSeq(s.DB(), ws)
				if err != nil {
					return nil, nil, err
				}
				where[m.ID] = [2]int64{a.ID, seq}
			}
		}
	}
	scopes := map[string]recall.Scope{}
	for key, asker := range ids {
		scope := recall.Scope{}
		for _, a := range ids {
			if a.ProjectID == asker.ProjectID {
				scope[a.ID] = 0
			}
		}
		scopes[key] = scope
	}
	return where, scopes, nil
}

// exports reads a folder of event-log exports, one <agent>.jsonl each (the
// agent's events, in seq order, as the server stores them), into corpus
// agents. Each message is named <agent>:<seq>, by its seq in the export.
func exports(dir string) ([]CorpusAgent, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil || len(files) == 0 {
		return nil, fmt.Errorf("no *.jsonl in %s", dir)
	}
	sort.Strings(files)
	var out []CorpusAgent
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var ca CorpusAgent
		for n, line := range strings.Split(string(raw), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var e struct {
				Seq   int64           `json:"seq"`
				Agent int64           `json:"agent"`
				Kind  string          `json:"kind"`
				Data  json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				return nil, fmt.Errorf("%s line %d: %v", f, n+1, err)
			}
			switch e.Kind {
			case agent.EventCreated:
				var a struct {
					Title     string `json:"title"`
					ProjectID int64  `json:"projectId"`
				}
				json.Unmarshal(e.Data, &a)
				ca.Key, ca.Title, ca.Project = fmt.Sprint(e.Agent), a.Title, fmt.Sprintf("project-%d", a.ProjectID)
			case agent.EventMessage:
				var m agent.MessageData
				if err := json.Unmarshal(e.Data, &m); err != nil {
					return nil, fmt.Errorf("%s seq %d: %v", f, e.Seq, err)
				}
				m.Raw = nil // the provider's copy: not indexed, and large
				ca.Messages = append(ca.Messages, Message{ID: fmt.Sprintf("%d:%d", e.Agent, e.Seq), Data: &m})
			}
		}
		if ca.Key == "" {
			return nil, fmt.Errorf("%s has no agent.created event", f)
		}
		out = append(out, ca)
	}
	return out, nil
}

// rank is the place (from 1) of the first hit that is one of the answers, or 0.
func rank(hits []recall.Hit, answers []string, where map[string][2]int64) int {
	for i, h := range hits {
		for _, id := range answers {
			if w, ok := where[id]; ok && w == [2]int64{h.Agent, h.Seq} {
				return i + 1
			}
		}
	}
	return 0
}

type mode struct {
	name string
	mode recall.Mode
	k, n int
	w, r float32 // keyword and recency weights
}

func print(r Result, modes []mode) {
	fmt.Printf("%s on %s: %d messages, %d chunks, recall.db %.1f MB", r.Model, r.Corpus, r.Messages, r.Chunks, float64(r.RecallBytes)/1e6)
	if r.EmbedSeconds > 0 {
		fmt.Printf(", %d embedded in %.1f s (%.1f chunks/s), hybrid query p50 %.0f ms p90 %.0f ms", r.Embedded, r.EmbedSeconds, r.ChunksPerSec, r.QueryP50ms, r.QueryP90ms)
	}
	fmt.Println()
	for _, m := range modes {
		var kinds []string
		for _, k := range []string{"decision", "lookup", "behaviour"} {
			if v, ok := r.RecallByKind[m.name+"/"+k]; ok {
				kinds = append(kinds, fmt.Sprintf("%s %.2f", k, v))
			}
		}
		fmt.Printf("  recall@5 %-8s %.2f  (%s)\n", m.name, r.RecallAt5[m.name], strings.Join(kinds, ", "))
		for _, q := range r.Misses[m.name] {
			at := "not in the first " + strconv.Itoa(rankDepth)
			if n := r.Ranks[m.name][q]; n > 0 {
				at = "rank " + strconv.Itoa(n)
			}
			fmt.Printf("      miss (%s): %s\n", at, q)
		}
	}
}
