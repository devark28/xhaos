#!/usr/bin/env python3
"""Writes testdata/synthetic.json, the synthetic corpus for recall-eval.

The histories are made up, but the code in them is Xhaos's own: tool results
quote real functions from this repository, so code-behaviour queries are
asked of real code. Run from the repository root:

    python3 -I cmd/recall-eval/gen_synthetic.py

Each query names the messages that answer it (their "id"); recall@5 counts a
query as found when one of them is among the first five hits.
"""
import json, os, random, re, sys

ROOT = os.getcwd()
random.seed(7)


def src(path):
    with open(os.path.join(ROOT, path)) as f:
        return f.read()


def func(path, name):
    """The Go function (or method) called name in path, with its doc comment."""
    text = src(path)
    m = re.search(r'((?://[^\n]*\n)*)func (\([^)]*\) )?' + re.escape(name) + r'\(', text)
    if not m:
        sys.exit(f'{name} not found in {path}')
    start = m.start()
    depth, i = 0, text.index('{', m.end())
    while True:
        c = text[i]
        if c == '{':
            depth += 1
        elif c == '}':
            depth -= 1
            if depth == 0:
                return text[start:i + 1]
        i += 1


def numbered(code, first=1):
    return '\n'.join(f'{n:>5}\t{line}' for n, line in enumerate(code.split('\n'), first))


agents, queries = [], []


def agent(key, title, project):
    a = {'key': key, 'title': title, 'project': project, 'messages': []}
    agents.append(a)
    return a


def msg(a, frm, body='', calls=None, results=None, id=None):
    m = {'from': frm, 'body': body}
    if calls:
        m['calls'] = calls
    if results:
        m['results'] = results
    if id:
        m['id'] = id
    a['messages'].append(m)


def read(a, path, content, id=None, why=''):
    msg(a, 'agent', why, calls=[{'name': 'read_file', 'input': {'path': path}}])
    msg(a, 'tool', results=[numbered(content)], id=id)


def bash(a, command, output, id=None, why='', call_id=None):
    msg(a, 'agent', why, calls=[{'name': 'bash', 'input': {'command': command}}], id=call_id)
    msg(a, 'tool', results=[output], id=id)


def edit(a, path, old, new, why='', id=None):
    msg(a, 'agent', why, calls=[{'name': 'edit_file', 'input': {'path': path, 'old_string': old, 'new_string': new}}], id=id)
    msg(a, 'tool', results=[f'Edited {path}.'])


def query(q, kind, answers):
    queries.append({'q': q, 'kind': kind, 'answers': answers})


FILLER = [p for p in [
    'app/agent/agent.go', 'app/run/run.go', 'app/board/tools.go', 'app/node/node.go', 'app/mcp/mcp.go',
    'app/web/web.go', 'app/skill/skill.go', 'app/memory/memory.go', 'app/usage/usage.go', 'app/prefs/prefs.go',
    'app/auth/auth.go', 'app/workspace/workspace.go', 'app/project/project.go', 'app/attachment/attachment.go',
    'app/eventlog/eventlog.go', 'app/danger/danger.go', 'app/btw/btw.go', 'frontend/src/ui/AgentCard.tsx',
    'frontend/src/ui/Panels.tsx', 'frontend/src/ui/state/agents.ts', 'frontend/src/types.ts', 'install.sh',
    'docs/guide.md', 'app/provider/provider.go', 'app/supervisor/supervisor.go',
] if os.path.exists(os.path.join(ROOT, p))]


def filler(a, n):
    """n reads of real files at random places: plausible, unrelated context."""
    for _ in range(n):
        path = random.choice(FILLER)
        lines = src(path).split('\n')
        at = random.randrange(0, max(1, len(lines) - 60))
        read(a, path, '\n'.join(lines[at:at + 60]), why=random.choice([
            'Let me look at how this is done today.', 'Reading the surrounding code first.',
            'Checking the current shape of this file.', '', 'Next, the caller.']))


# --- Agent 1: fork + recall (this kind of work) -----------------------------
a = agent('fork', 'Agent fork + history search', 'xhaos')
msg(a, 'owner', 'Build copy-on-write agent forks and a history search tool. Work on a feature branch in .worktrees/. Short commits, no AI trailers, and never set a git identity.', id='d-identity')
msg(a, 'agent', 'I will start from origin/main in a new worktree, .worktrees/feat-agent-fork-recall, branch feat/agent-fork-recall.')
bash(a, 'git worktree add -b feat/agent-fork-recall .worktrees/feat-agent-fork-recall origin/main', "Preparing worktree (new branch 'feat/agent-fork-recall')\nHEAD is now at 876f283 Merge pull request #12", id='l-worktree')
filler(a, 3)
msg(a, 'owner', 'Decisions: the embedder runs at normal priority, not nice 19, with two threads. The classifier is already elevated. Do not copy any grant to a fork: secrets, nodes, OS grants, danger mode, any future kind. A fork makes its own branch and worktree before writing.', id='d-priority')
msg(a, 'agent', 'Understood: grants stay with the source agent. A fork starts with none and asks again if it needs one.', id='d-grants')
edit(a, 'app/agent/agent.go', '`ALTER TABLE agents ADD COLUMN role TEXT NOT NULL DEFAULT \'\'`,', '`ALTER TABLE agents ADD COLUMN role TEXT NOT NULL DEFAULT \'\'`,\n\t`ALTER TABLE agents ADD COLUMN fork_of INTEGER NOT NULL DEFAULT 0`,\n\t`ALTER TABLE agents ADD COLUMN fork_seq INTEGER NOT NULL DEFAULT 0`,', why='The fork columns go in as migrations next to role.', id='l-forkcol')
edit(a, 'app/eventlog/eventlog.go', '// Before returns', '// ListAgentTo returns one agent\'s events of a kind up to seq upTo.\nfunc ListAgentTo(q sqlitedb.Querier, ws string, agentID int64, kind string, upTo int64) ([]Event, error) {\n\treturn query(q, `SELECT `+columns+` FROM events WHERE workspace_id = ? AND agent_id = ? AND kind = ? AND seq <= ? ORDER BY seq`, ws, agentID, kind, upTo)\n}\n\n// Before returns', why='A fork reads its source only up to the fork point, so the log needs a bounded read.', id='l-listagentto')
read(a, 'app/agent/fork.go', func('app/agent/fork.go', 'lineageMessages'), why='How the fork\'s messages are put together:', id='l-lineage')
msg(a, 'agent', 'Store.Messages now walks the lineage: the oldest source first, each read up to the next one\'s fork point, then the fork\'s own messages. Nothing is copied.')
filler(a, 3)
bash(a, 'go test ./run -run TestFork -v', '=== RUN   TestForkSharesHistoryAndLeavesInFlightCallsToTheSource\n--- PASS: TestForkSharesHistoryAndLeavesInFlightCallsToTheSource (2.31s)\n=== RUN   TestForkPromptPointsToTheWorktreeConvention\n--- PASS: TestForkPromptPointsToTheWorktreeConvention (0.41s)\nPASS\nok  \tgithub.com/devark28/xhaos/app/run\t3.112s', why='The in-flight stub results are covered by the fork test in app/run/fork_test.go.', id='l-forktest')
msg(a, 'compaction', 'Summary so far: fork core done (fork_of/fork_seq, lineage, stub results for calls in flight). Next: history search. Vector storage: a separate recall.db with its own connection, because the main database has a single connection and a full vector scan on it would hold up every event write. Vectors stored as int8 with one scale each.', id='d-recalldb')
edit(a, 'cmd/xhaos/main.go', '\tshowVersion := flag.Bool(', '\trecallURL := flag.String("recall-url", "", "history search\'s embedding model")\n\tshowVersion := flag.Bool(', why='The embedding server is a flag, like the classifier.', id='l-recallflag')
msg(a, 'owner', 'Before you turn on backfill, re-measure on a quiet machine. The load was 30 when you measured.', id='d-backfill')
edit(a, 'frontend/src/ui/Panels.tsx', "  ['boards', 'Boards',", "  ['history', 'Conversation history', 'Agents search their own history freely.'],\n  ['boards', 'Boards',", why='The Tools panel lists tool groups by source; history gets its own.', id='l-panels')
bash(a, 'node --test frontend/src/*.test.ts', '# tests 154\n# suites 31\n# pass 154\n# fail 0\n# cancelled 0\n# duration_ms 4120.5', id='l-nodetest', why='Frontend tests again.')

# --- Agent 2: reviewer on the same project ---------------------------------
r = agent('review', 'Review PR #9 idempotent create', 'xhaos')
msg(r, 'owner', 'Review the idempotent agent create change. Check what happens when a client retries.')
read(r, 'app/idempotency/idempotency.go', func('app/idempotency/idempotency.go', 'Run'), why='The retry path:', id='c-idempotency')
msg(r, 'agent', 'A retry with the same key and the same request replays the stored result inside the same transaction; the same key with a different request is a conflict. No second agent is created.')
msg(r, 'channel', 'From #4: the PR looks right, but the idempotency key should be checked before the agent row is written, not after. Otherwise a crash between the two leaves an agent without a recorded result.', id='d-review')
filler(r, 4)
read(r, 'app/sqlitedb/sqlitedb.go', func('app/sqlitedb/sqlitedb.go', 'Open'), why='And the database setup, to see the locking.', id='c-sqliteopen')
msg(r, 'agent', 'The pool is capped at one connection and has a busy timeout, so writes are serialized and two creates cannot race.')
bash(r, 'grep -n "classifier" install.sh | head -5', '563:    say "  (that drops -classifier-url from Xhaos\'s service and stops xhaos-classifier)."\n605:[ "$CLASSIFIER" = yes ] && flags="$flags -classifier-url unix:$CLS_SOCK"', why='Where the installer wires the classifier socket:', id='l-installcls')
filler(r, 2)

# --- Agent 3: sandbox / commands --------------------------------------------
s = agent('sandbox', 'Harden command sandbox', 'xhaos')
msg(s, 'owner', 'Agents keep getting commands approved that write outside the project. Tighten it.')
read(s, 'app/sandbox/path.go', func('app/sandbox/path.go', 'GuardPath'), why='First, the PATH guard:', id='c-guardpath')
msg(s, 'agent', 'GuardPath drops every PATH entry inside a folder commands can write, so a planted binary there is never run by the server.')
read(s, 'app/tool/tool.go', func('app/tool/tool.go', 'commitsOrPushes'), why='How commits are detected:', id='c-commits')
read(s, 'app/classifier/classifier.go', func('app/classifier/classifier.go', 'Eligible'), why='And which commands go to the model at all:', id='c-eligible')
filler(s, 4)
msg(s, 'owner', 'Session cookies should last 30 days, and signing out on one device must not sign out the others.', id='d-cookie')
msg(s, 'agent', 'CI fails on arm64 because the build there runs with CGO_ENABLED=1 and no C compiler; the pure-Go SQLite driver needs no cgo, so I set CGO_ENABLED=0 in the workflow.', id='d-arm64')
bash(s, 'systemctl status xhaos-dictation --no-pager | head -4', '● xhaos-dictation.service - Xhaos dictation (Whisper)\n     Loaded: loaded (/etc/systemd/system/xhaos-dictation.service; enabled)\n     Active: active (running) since Tue 2026-12-03 09:12:44 UTC; 17 days ago\n   Main PID: 2043028 (python)', id='l-dictationunit', why='Is the dictation service up?')

# --- Agent 4: channels / subagents -----------------------------------------
c = agent('channels', 'Channel rules for subagents', 'xhaos')
msg(c, 'owner', 'A subagent opened a channel to an agent in another project without asking. Find out why.')
read(c, 'app/channel/channel.go', func('app/channel/channel.go', 'mayInclude'), why='Who a channel may include:', id='c-mayinclude')
read(c, 'app/channel/channel.go', func('app/channel/channel.go', 'family'), why='and the family test:', id='c-family')
msg(c, 'agent', 'Found it: a subagent may reach only its parent and siblings; the bug was that the check used the creator\'s top-level ancestor. Fixed and tested.')
filler(c, 4)
read(c, 'app/localhttp/localhttp.go', func('app/localhttp/localhttp.go', 'New'), why='How sidecar addresses are dialled:', id='c-localhttp')

# --- Agent 5: schedules + dictation (other topics) --------------------------
d = agent('sched', 'Schedules and dictation timing', 'xhaos')
msg(d, 'owner', 'Recurring schedules fire an hour late after the clocks change. And dictation times out on long takes.')
read(d, 'app/schedule/cron.go', func('app/schedule/cron.go', 'Next'), why='The next-run computation:', id='c-cronnext')
read(d, 'app/dictation/dictation.go', func('app/dictation/dictation.go', 'timeout'), why='The per-take time limit:', id='c-dicttimeout')
msg(d, 'agent', 'The schedule bug: Next walked in UTC; it now walks in the schedule\'s local zone. Dictation gets 60 s plus 1.5 times the length of the take.')
filler(d, 4)
read(d, 'app/secret/secret.go', func('app/secret/secret.go', 'cleanHosts'), why='Secrets: how allowed hosts are checked.', id='c-cleanhosts')

# --- Agent 6: another project (distractors, project scope excludes it) -------
o = agent('other', 'Receipt scanner app', 'receipts')
msg(o, 'owner', 'Pick an OCR library for receipts and keep the database in SQLite with one connection.')
msg(o, 'agent', 'I chose Tesseract over a cloud OCR: the receipts stay on the phone. The owner also asked never to copy API keys into a forked config.')
msg(o, 'agent', 'Retrying a receipt upload with the same idempotency key returns the first upload, so no duplicate receipt is created.')
msg(o, 'agent', 'For the session, the phone keeps a token for 7 days.')

# --- Queries ------------------------------------------------------------------
# Prose decisions: worded unlike the answer.
query('what did the owner say about permissions carrying over to a forked agent', 'decision', ['d-priority', 'd-grants'])
query('why is the search index kept apart from the main database', 'decision', ['d-recalldb'])
query('what CPU priority should the embedding model have', 'decision', ['d-priority'])
query('can we start embedding the old history right away', 'decision', ['d-backfill'])
query('rules for authoring commits in this task', 'decision', ['d-identity'])
query('what did the reviewer worry about in the retry change', 'decision', ['d-review'])
query('how long does a login stay valid in the browser', 'decision', ['d-cookie'])
query('why was the ARM build broken in CI', 'decision', ['d-arm64'])
query('how are a fork\'s messages assembled without copying the log', 'decision', ['l-lineage'])
query('what happens to a subagent reaching across projects, what was wrong', 'decision', ['c-mayinclude', 'c-family'])
# File / function lookups.
query('which file got the new embedding server flag', 'lookup', ['l-recallflag'])
query('where was the bounded event read for forks added', 'lookup', ['l-listagentto'])
query('test that checks in-flight calls get stub results', 'lookup', ['l-forktest'])
query('ListAgentTo', 'lookup', ['l-listagentto'])
query('where are the tool groups of the Tools panel defined', 'lookup', ['l-panels'])
query('installer line that points the server at the classifier socket', 'lookup', ['l-installcls'])
query('migration that adds the fork columns to agents', 'lookup', ['l-forkcol'])
query('command used to run the frontend unit tests', 'lookup', ['l-nodetest'])
query('is the whisper speech service running', 'lookup', ['l-dictationunit'])
query('git command that created the feature worktree', 'lookup', ['l-worktree'])
# Code behaviour: what code does, without its names.
query('code that replays a stored result when a request is retried with the same key', 'behaviour', ['c-idempotency'])
query('where the database is limited to a single connection with a busy timeout', 'behaviour', ['c-sqliteopen'])
query('remove writable folders from the server PATH so planted binaries never run', 'behaviour', ['c-guardpath'])
query('detect whether a shell line commits or pushes to git', 'behaviour', ['c-commits'])
query('which shell commands are sent to the local model for a verdict', 'behaviour', ['c-eligible'])
query('decide if an agent may be added to a channel', 'behaviour', ['c-mayinclude', 'c-family'])
query('turn a unix socket address into an http client', 'behaviour', ['c-localhttp'])
query('compute the next time a cron expression fires', 'behaviour', ['c-cronnext'])
query('how long a speech-to-text run may take before it is killed', 'behaviour', ['c-dicttimeout'])
query('validate the list of hosts a secret may be sent to', 'behaviour', ['c-cleanhosts'])

ids = {m['id'] for a in agents for m in a['messages'] if 'id' in m}
for q in queries:
    for x in q['answers']:
        assert x in ids, x
out = os.path.join(ROOT, 'cmd/recall-eval/testdata/synthetic.json')
os.makedirs(os.path.dirname(out), exist_ok=True)
with open(out, 'w') as f:
    json.dump({'scope_agent': 'fork', 'agents': agents, 'queries': queries}, f, indent=1)
print(f'{sum(len(a["messages"]) for a in agents)} messages, {len(queries)} queries -> {out}')
