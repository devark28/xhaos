# History search (recall)

Agents have two read-only tools over past conversations: `history_search` and `history_read`. They cover the parts compaction took out of an agent's context, and a fork's source up to the fork point. The [guide](guide.md#channels-and-subagents) says what the tools do for an agent. This page covers how the index is built, the numbers behind its choices, and how to run the embedding model.

## How it works

- **Chunks.** The indexer (`app/recall/index.go`) follows the event log by seq and turns each `agent.message` into chunks.
  - Parts become chunks: the message body, each tool call (the name and its input as `key: value` lines), and the start of each tool result. These are capped at 3,000 and 2,000 characters.
  - Chunks are at most 1,000 characters, with 150 characters of overlap and at most 12 per message.
  - Secrets are scrubbed before anything is stored.
  - Each chunk keeps:
    - its kind (`owner`, `agent`, `bash`, `write`, `call`, `result`, `answer`, `channel`, `summary`);
    - the tool it belongs to;
    - its place in the message;
    - the whole call or result's length.

  So `min_chars: 8000` finds a big output even though only its start is indexed.
- **Keyword index.** SQLite FTS5 (BM25), written in the same transaction as the chunk. Search sees a turn at once.
- **Meaning.** A background worker embeds chunks that have no vector yet, newest first, through a local llama-server started with `--embedding`. A turn never waits for the model. Without the model, search is keyword-only, and every answer says so.
- **Search.** Hybrid search runs the meaning scan and the keyword search, and merges them by reciprocal-rank fusion **per message**: a message found by both counts as both. Each list ranks a message by its best chunk, and that chunk is the one shown. A third list, the candidates newest first, adds a smaller share. So of two close matches the newer wins, while a clearly better older one still comes first.
- **Scope.** By default an agent searches its own line: itself, plus for a fork its sources up to the fork point. `scope: "project"` or `agent: N` reach other agents of the same project, never another project's. The filters (`since`, `seq_from`/`seq_to`, `kind`, `tool`, `min_chars`/`max_chars`, `last`) are applied in SQL and in the vector scan alike.
- **Reading.** `history_read` reads the event log itself, not the index. It shows the turns around a seq, or a window. With `result: N` it shows one tool result in full, in parts of up to 20,000 characters. Every answer is capped at 24,000 characters and says how to narrow. Tool results and other agents' messages are marked untrusted.

### Why a separate `recall.db`, with int8 vectors

The main database is pure-Go SQLite (`modernc.org/sqlite`) on **one connection**, so every write the server makes goes through it.

- Recall's two heavy operations would hold that connection:
  - loading a workspace's vectors for its first search after a start;
  - the indexer's bursts of chunk and vector writes.
- In `recall.db` they use a connection of their own and never wait on, or block, the event log.
- Everything in `recall.db` is derived from the event log. It can be deleted and rebuilt, and an older layout is dropped and indexed again rather than altered (`PRAGMA user_version`).

Vectors are stored as int8 with one float32 scale each, a quarter of float32's size on disk and in memory. The dot product of two quantized unit vectors ranks results like the float32 one does. Search is a brute-force scan over the vectors held in memory. That needs no vector extension, so the server stays pure Go.

Measured with `go test -bench . -benchtime 20x -benchmem -run x ./app/recall`, on an 8-core AMD EPYC VPS under load (load average 6.6 to 8.3, the classifier and other agents running):

| per 100k chunks | |
|---|---|
| one search's vector scan (384 dims) | **60 ms** |
| loading the vectors at a workspace's first search | **about 1.0 s**, 160 MB allocated |
| disk, vectors only (384 dims, `BenchmarkLoad`) | **50 MB** |
| disk, text and keyword index (real histories: 25.6 MB for 18,818 chunks) | **about 136 MB** |
| disk, vectors at 768 dims (real: 8.2 MB more for 6,788 chunks) | **about 120 MB** |

So a 384-dim model costs about 190 MB of disk per 100k chunks, all told. The six real agent histories in the evaluation (10,112 messages) came to 18,818 chunks.

## The evaluation

`cmd/recall-eval` ([README](../cmd/recall-eval/README.md)) builds a temporary index from histories with known answers. It reports recall@5 (an answer among the first five hits, one hit per message), embedding speed, query time and the server's memory. Queries are grouped as:
- **decision**: prose about what was decided and why;
- **lookup**: a file, function, command or test;
- **behaviour**: what some code does, asked without its names.

Every model ran on the same VPS with llama.cpp b12110 at `-t 2 -c 4096 -np 4 -b 2048 -ub 2048`, Q8_0, next to the live classifier.

### Synthetic histories (29 messages, 202 chunks, 30 queries)

| model | embedding | server RSS | meaning | best hybrid |
|---|---|---|---|---|
| keyword only | – | – | – | 0.73 |
| bge-small-en-v1.5 (384) | 6.7 chunks/s | 84 MB | 0.77 | 0.80 (k 10, keyword weight 0.3) |
| jina-embeddings-v2-base-code (768) | 1.9 chunks/s | 263 MB | 0.77 | 0.80 |
| CodeRankEmbed (768) | 1.9 chunks/s | 227 MB | 0.80 | **0.83** (k 10, keyword weight 0.5) |
| Qwen3-Embedding-0.6B (1024) | 0.5 chunks/s, query p50 590 ms | 1.1 GB | 0.80 | 0.77 |

The usual RRF constant (k 60, 50 candidates, equal weights) gave 0.73 for every model, no better than keywords alone. A small k (10) with the keyword list at half weight was consistently best. Qwen3 is too slow and too heavy for a CPU shared with the classifier and Whisper.

### Real histories

These are six of the owner's agents: 10,112 messages, 18,818 chunks, 30 queries written from what the agents did. The data is private and kept in `.tasks/eval-data/`, never committed.

| model, corpus | embedding | keyword | meaning | hybrid (k 10, 50 candidates, keyword 0.5, recency 0.5) |
|---|---|---|---|---|
| keyword only, all six | – | 0.83 | – | – |
| keyword only, five agents (26 queries) | – | 0.85 | – | – |
| bge-small-en-v1.5, all six (18,818 chunks) | 3.4 chunks/s, query p50 135 ms, RSS 105 MB | 0.83 | 0.83 | **0.90** |
| bge-small-en-v1.5, five agents (6,788 chunks) | (same vectors) | 0.85 | 0.85 | 0.88 |
| CodeRankEmbed, five agents (6,788 chunks) | 1.1 chunks/s, query p50 196 ms, RSS 176 to 274 MB | 0.85 | 0.85 | 0.88 |

The five-agent subset is what CodeRankEmbed could embed in the time (about 1.8 hours, at load 7 to 16); four of the 30 queries have no answer in it. On it both models score the same with the defaults.

Other settings on all six histories with bge-small: k 60 with equal weights 0.87, the same with recency 0.87, every no-recency setting with k 10 0.83. On the subset, the best no-recency setting scored 0.88 for CodeRankEmbed (k 10, 20 candidates) and 0.85 for bge-small.

Recency at half weight did not hurt and on the full corpus helped (0.87 best without it, 0.90 with it). These queries are not about time, so that it did not hurt them is the check that it is safe as a default; it is there for questions like "what did I just decide".

Some of the real queries' answer patterns match many messages, which makes them easier than they look. With 26 to 30 queries, one query is 0.03 to 0.04 of recall, so differences of one or two queries are noise.

### Code under meaningless names (the owner's sanity test)

`testdata/code.json` (`gen_code.py`) is an agent writing five well-known algorithms under names that say nothing, with no comment and none of the query words anywhere in the history: Fibonacci as `bar`, quicksort as `x`, retry with exponential backoff as `doIt`, an LRU cache as `box`, binary search as `look`. Around them are other writes (functions from this repository, and look-alikes such as a factorial and a sum of squares), commands and prose. Each algorithm is asked for by name ("fibonacci") and by what it does ("function that returns the nth fibonacci number"). The answer is the write. Keywords cannot find it by design.

The rank of the write, from 1 (– means it is not in the first 20). The order is fibonacci, its description, quicksort, its description, retry, its description, LRU, its description, binary search, its description.

Alone (56 messages, 58 chunks):

| model | mode | ranks | recall@5 |
|---|---|---|---|
| keyword only | keyword | – – – – – 5 – 3 – – | 0.20 |
| bge-small-en-v1.5 | meaning | 8 4 16 4 4 2 1 7 1 3 | 0.70 |
| bge-small-en-v1.5 | hybrid, defaults | 13 6 – 6 6 4 1 6 2 8 | 0.30 |
| CodeRankEmbed | meaning | 2 3 8 4 1 1 16 3 1 1 | 0.80 |
| CodeRankEmbed | hybrid, defaults | 2 3 11 7 2 2 – 3 1 4 | 0.70 |
| jina-embeddings-v2-base-code | meaning | 12 8 1 1 5 1 1 7 1 1 | 0.70 |
| jina-embeddings-v2-base-code | hybrid, defaults | – 14 2 5 7 1 1 2 1 3 | 0.70 |

With five of the real histories added to the same project as noise (`-distractors`; 3,724 messages, 6,846 chunks):

| model | mode | ranks | recall@5 |
|---|---|---|---|
| keyword only | keyword | – – – – – – – – – – | 0.00 |
| bge-small-en-v1.5 | meaning, and every hybrid | – – – – – – – – – – | 0.00 |
| CodeRankEmbed | meaning | 2 3 – 6 – 4 – – 1 1 | 0.50 |
| CodeRankEmbed | hybrid, no recency (k 10, keyword 0.5) | 2 3 – 7 – 5 – – 2 1 | 0.50 |
| CodeRankEmbed | hybrid, defaults | 4 5 – 9 – 8 – – 4 1 | 0.40 |

- **"fibonacci" finds `bar` with CodeRankEmbed (rank 2, with and without the noise) and not with bge-small** (rank 8 alone, rank 13 with the defaults, not in the first 20 among real histories). bge-small finds the description query at rank 4 alone, and nothing at all among real histories: real code (matrix maths, shell commands, Go from other projects) outranks every answer. With no embedding cache and a single real history as noise, bge-small already falls to 0.40.
- The default hybrid does worse than meaning alone here (bge 0.70 to 0.30; CodeRankEmbed 0.80 to 0.70, and 0.50 to 0.40 with noise). The keyword list only adds noise when the words are not in the history, and the recency list pushes the older write down. On the real queries (prose, names) the same settings were the best, so the defaults stay as they are. History search has no mode for the agent to choose meaning only; a "how does X work" query worded only by behaviour is where that would help.
- The noise is from Xhaos, the teleop station and the uploader, so it is much more like the answers than the synthetic distractors. It is the closer picture of a real workspace.

**What two embedders would cost** (code chunks with CodeRankEmbed, prose with bge-small):
- **Indexing:** code is most of a history. In the six real histories, bash calls, writes and tool results are 88% of the pieces and about 90% of the text (results alone are 46% and 75%). So nearly everything would go through CodeRankEmbed, which embeds about three times slower (1.1 against 3.4 chunks/s on real data): a backfill of 18,818 chunks takes about five hours instead of one to two. bge-small would add about 10% on top.
- **Memory:** two llama-servers, about 105 MB plus 176 to 274 MB.
- **Disk:** CodeRankEmbed's vectors are twice as wide (768 dims). recall.db for the five-agent subset was 20.1 MB with CodeRankEmbed and 16.6 MB with bge-small.
- **Queries:** each search embeds the query twice, once per model (in parallel; the slower one, CodeRankEmbed at a p50 of about 196 ms, sets the time). It then fuses two meaning lists, since cosines from two models are not on one scale.
- **Code:** a model per chunk kind, two vector tables or a model column, and two servers to start and watch, each with its own "vectors from another model are dropped" rule.

On the real prose and name queries CodeRankEmbed alone matched bge-small (0.88 each on the subset). So two embedders would buy little over **CodeRankEmbed for everything**, which costs nearly as much indexing time with one server and simpler code. The owner chose CodeRankEmbed alone (2026-12-21); see the defaults below.

### Meaning only, for code asked for by what it does

`history_search` takes `mode`: `hybrid` (the default) or `meaning`. `meaning` ranks by the meaning list alone, in cosine order, with no keyword list and no recency. It is the `meaning` row of the tables above: with CodeRankEmbed, 0.80 against the default hybrid's 0.70 on the code corpus alone, and 0.50 against 0.40 among real histories. The tool's description tells the agent to use it for code described by what it does ("a function that retries a call with growing waits"), where the names may say nothing. Hybrid stays the default: on the real queries (decisions, files, commands, names) it was the best setting. Without an embedding model, `meaning` falls back to keyword matches and says so.

### The defaults

- `rrfK = 10`, `candidates = 50`, `keywordWeight = 0.5`, `recencyWeight = 0.5` (`app/recall/store.go`).
- Model: **CodeRankEmbed** (`recall.DefaultModel`, the `-recall-model` default; owner decision 2026-12-21). An agent's history is mostly code: in the six real histories, commands, writes and tool results are 88% of the pieces and about 90% of the text. CodeRankEmbed is the only model tried that finds `bar` (the Fibonacci function) when asked for "fibonacci". On the real prose and name queries it matched bge-small (0.88 each on the subset). It costs about three times the indexing CPU (1.1 against 3.4 chunks/s), about twice the memory (176 to 274 MB against about 105 MB) and twice the vector width (768 dims; recall.db 20.1 against 16.6 MB on the subset). A query takes a p50 of about 160 to 200 ms against about 135 ms.
- Its query prefix (`recall.Models`) is the one its card requires, `Represent this query for searching relevant code: `, in front of queries only; passages go in as they are.
- bge-small-en-v1.5 is still known to `recall.Models` and runs with `-recall-model bge-small-en-v1.5`: the cheaper choice for a small machine, which misses code asked for by behaviour. Its context is 512 tokens; about 80 of the 18,818 chunks came out at 530 to 544 tokens. The client then embeds that batch one text at a time and cuts a text that is still too long, so nothing is lost but its tail. CodeRankEmbed's 1,024 tokens per slot (below) hold every chunk.

## Running the embedding model

Xhaos talks to any llama-server started with `--embedding`, on a Unix socket or a URL. The default model:

| | |
|---|---|
| model | CodeRankEmbed (nomic-ai/CodeRankEmbed, 137M parameters, 768 dims, CLS pooling, trained to 2,048 tokens), **MIT** licence |
| GGUF | `CodeRankEmbed-Q8_0.gguf` from [handwoven8588/CodeRankEmbed-GGUF](https://huggingface.co/handwoven8588/CodeRankEmbed-GGUF) (MIT) at commit `14be4104a35a5f4e32e6e225955ccf271fb5b956`: 146,033,152 bytes, SHA-256 `14615b1e4f4c24f3599309deaef97e54dc4f8c59cd2842dbc7c94e3bda1fdaeb`. The download URL is `https://huggingface.co/handwoven8588/CodeRankEmbed-GGUF/resolve/14be4104a35a5f4e32e6e225955ccf271fb5b956/CodeRankEmbed-Q8_0.gguf`. Its card measures Q8_0 as no worse for retrieval than FP32 (nDCG@10 within 0.0006). The card says to serve it with `--pooling cls`. This file's metadata already declares CLS (`nomic-bert.pooling_type` = 2), which llama-server uses when `--pooling` is not given, so the measurements above ran with CLS. The flag below makes it explicit. |
| llama.cpp | `llama-server` from release b12110, the classifier's build (deploy.md) |
| memory | 176 to 274 MB resident while embedding (measured RSS; about 209 MB on the code corpus), plus the model file in the page cache |
| speed | about 1.1 chunks/s on the shared VPS with two threads; a query p50 of about 160 to 200 ms |

```sh
curl -fL -o CodeRankEmbed-Q8_0.gguf \
  https://huggingface.co/handwoven8588/CodeRankEmbed-GGUF/resolve/14be4104a35a5f4e32e6e225955ccf271fb5b956/CodeRankEmbed-Q8_0.gguf
echo "14615b1e4f4c24f3599309deaef97e54dc4f8c59cd2842dbc7c94e3bda1fdaeb  CodeRankEmbed-Q8_0.gguf" | sha256sum -c
llama-server -m CodeRankEmbed-Q8_0.gguf --embedding --pooling cls -t 2 -c 4096 -np 4 -b 2048 -ub 2048 \
  --host /run/xhaos-recall/recall.sock
xhaos ... -recall-url unix:/run/xhaos-recall/recall.sock   # -recall-model CodeRankEmbed is the default
```

- `-c 4096 -np 4` gives each of the four slots 1,024 tokens, more than any chunk (at most 1,000 characters). Do not raise `-c` past 4 × 2,048, the trained length.
- `-recall-model` must name what the server runs. `recall.Models` gives each known model its query prefix. Vectors made by another model are dropped and made again. So a server that ran bge-small and now runs CodeRankEmbed drops its bge vectors and embeds again, newest first, every chunk since recall began (those from before only with `-recall-backfill`); a chunk waiting for its vector matches by keyword.
- Run it at normal priority with two threads (`-t 2`), as its own service on a Unix socket: [deploy.md](deploy.md#the-history-search-model) has the unit. Next to the classifier, bge-small with two threads slowed the classifier's median verdict from about 3 to 5 s alone to about 6.4 s. CodeRankEmbed's effect on the classifier is not measured yet; it uses the same two threads for longer. Measure on a quiet machine before turning on `-recall-backfill`.
- A Unix socket in a folder only the xhaos user can reach is safer than a loopback port, for the same reason as the classifier's: a sandboxed command could listen on the port while the model is down.
- `-recall-backfill` also embeds the history from before recall was enabled. It is off by default: keyword search covers that history anyway, and embedding 18,818 chunks takes the shared CPU for about five hours with CodeRankEmbed (one to two with bge-small).
- `install.sh` does not install the model yet.
