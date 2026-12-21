# recall-eval

Measures history search (package `app/recall`) on agent histories with known
answers: recall@5 by meaning, by keyword and fused (hybrid), how fast the
embedding model indexes, and how long a query takes. It builds a temporary
database from the corpus and touches nothing else.

```sh
go build -o /tmp/recall-eval ./cmd/recall-eval
# keyword only
/tmp/recall-eval -corpus cmd/recall-eval/testdata/synthetic.json
# with a model: start llama-server with --embedding first
llama-server -m bge-small-en-v1.5-q8_0.gguf --embedding -t 2 -c 4096 -np 4 -b 2048 -ub 2048 --port 8090
/tmp/recall-eval -corpus cmd/recall-eval/testdata/synthetic.json -url http://127.0.0.1:8090 -model bge-small-en-v1.5 \
    -fusion 60:50,10:50:0.5,10:50:0.5:0.5 -json results.jsonl \
    -cache /tmp/bge-small-en-v1.5.gob
```

Each `-fusion` setting is `k:candidates[:keyword weight[:recency weight]]`,
reported as mode `hybrid-k-n-w-r`; the defaults and the results that set
them are in [docs/recall.md](../../docs/recall.md). `-cache` keeps chunk
embeddings between runs (one file per model), so trying more settings embeds
only the queries.

Each query's rank (from 1; 0 when its answer is not in the first 20 hits) is
printed for the misses and kept in the JSON as `ranks`. `-show N` prints the
first N hits of each miss, to see what outranked the answer.

`-model` must name what the server runs: `recall.Models` gives each known
model its query prefix (bge-small, jina-embeddings-v2-base-code,
CodeRankEmbed, Qwen3-Embedding-0.6B).

## Corpus

```json
{
  "scope_agent": "fork",
  "agents": [
    {"key": "fork", "title": "…", "project": "xhaos", "messages": [
      {"from": "owner", "body": "…", "id": "d-grants"},
      {"from": "agent", "body": "…", "calls": [{"name": "read_file", "input": {"path": "app/x.go"}}]},
      {"from": "tool", "results": ["…the call's output…"], "id": "c-something"}
    ]}
  ],
  "queries": [
    {"q": "what did the owner say about grants for a fork", "kind": "decision", "answers": ["d-grants"]}
  ]
}
```

- `from` is owner, agent, tool, channel or compaction (a compaction summary).
- A message an answer points to has an `id`. A query counts as found when
  one of its `answers` is among the first five hits (one hit per message).
- Queries are asked as `scope_agent`, over every agent in its project (scope
  "project"); agents of other projects are there as distractors.
- `kind` groups the results: decision (prose: what was decided, and why),
  lookup (a file, function, command or test), behaviour (what some code
  does, asked without its names).

`testdata/synthetic.json` is made by `gen_synthetic.py` (run it from the
repository root). The histories are invented; the code in tool results is
Xhaos's own, quoted from the repository.

`testdata/code.json` (from `gen_code.py`) is a sanity test for search over
code: five well-known algorithms written under names that say nothing (a
Fibonacci function called `bar`, a quicksort `x`, a retry with backoff
`doIt`, an LRU cache `box`, a binary search `look`), with none of the words
the queries use, among other code and turns. Each is asked for by name and
by what it does. `-distractors DIR` adds real histories (event-log exports,
as for `-events`) to the scope agent's project, as noise around it.

## Real histories

The owner provides real transcripts in `.tasks/eval-data/` (not committed).
Turn them into a corpus with the same shape: one agent per transcript, its
messages in order, then write queries whose answers are messages in them.
Run it the same way, and report it beside the synthetic result: a model can
look good on invented text and not on real work.
