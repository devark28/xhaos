#!/usr/bin/env python3
"""Writes testdata/code.json, the owner's sanity test for search over code.

An agent writes small, well-known algorithms under names that say nothing
(a Fibonacci function called bar, a quicksort called x, a retry loop with
backoff called doIt, an LRU cache called box, a binary search called look),
with no comment and none of the words a person would search for. Around them
are ordinary turns: other code it writes (functions quoted from this
repository, and a few look-alikes such as a factorial and a sum of squares),
commands, and prose. Each query asks for one algorithm by its name, then by
what it does; only meaning can find them. Run from the repository root:

    python3 -I cmd/recall-eval/gen_code.py
"""
import json, os, re, sys

ROOT = os.getcwd()

# The words that must not appear anywhere in the corpus: the queries' own.
BANNED = ['fib', 'quicksort', 'quick sort', 'retry', 'retries', 'backoff', 'back off', 'lru',
          'least recently', 'evict', 'binary search', 'bisect']


def src(path):
    with open(os.path.join(ROOT, path)) as f:
        return f.read()


def func(path, name):
    """The Go function (or method) called name in path, without its doc comment."""
    text = src(path)
    m = re.search(r'func (\([^)]*\) )?' + re.escape(name) + r'\(', text)
    if not m:
        sys.exit(f'{name} not found in {path}')
    depth, i = 0, text.index('{', m.end())
    while True:
        c = text[i]
        if c == '{':
            depth += 1
        elif c == '}':
            depth -= 1
            if depth == 0:
                return text[m.start():i + 1]
        i += 1


msgs = []


def msg(frm, body='', calls=None, results=None, id=None):
    m = {'from': frm, 'body': body}
    if calls:
        m['calls'] = calls
    if results:
        m['results'] = results
    if id:
        m['id'] = id
    msgs.append(m)


def write(path, content, why='', id=None):
    msg('agent', why, calls=[{'name': 'write_file', 'input': {'path': path, 'content': content}}], id=id)
    msg('tool', results=[f'wrote {len(content.encode())} bytes to {path}'])


def bash(command, output, why=''):
    msg('agent', why, calls=[{'name': 'bash', 'input': {'command': command}}])
    msg('tool', results=[output])


TARGETS = {
    'bar': ('app/misc/m1.go', '''package misc

func bar(n int) int {
	a, b := 0, 1
	for i := 0; i < n; i++ {
		a, b = b, a+b
	}
	return a
}
'''),
    'x': ('tools/x.py', '''def x(a):
    if len(a) <= 1:
        return a
    p = a[len(a) // 2]
    lo = [v for v in a if v < p]
    eq = [v for v in a if v == p]
    hi = [v for v in a if v > p]
    return x(lo) + eq + x(hi)
'''),
    'doIt': ('app/misc/m2.go', '''package misc

import (
	"errors"
	"time"
)

func doIt(f func() error) error {
	d := 100 * time.Millisecond
	for i := 0; i < 5; i++ {
		if err := f(); err == nil {
			return nil
		}
		time.Sleep(d)
		d *= 2
	}
	return errors.New("gave up")
}
'''),
    'box': ('app/misc/m3.go', '''package misc

import "container/list"

type box struct {
	n int
	l *list.List
	m map[string]*list.Element
}

type pair struct {
	k string
	v any
}

func newBox(n int) *box { return &box{n: n, l: list.New(), m: map[string]*list.Element{}} }

func (b *box) get(k string) (any, bool) {
	e, ok := b.m[k]
	if !ok {
		return nil, false
	}
	b.l.MoveToFront(e)
	return e.Value.(pair).v, true
}

func (b *box) put(k string, v any) {
	if e, ok := b.m[k]; ok {
		e.Value = pair{k, v}
		b.l.MoveToFront(e)
		return
	}
	b.m[k] = b.l.PushFront(pair{k, v})
	if b.l.Len() > b.n {
		last := b.l.Back()
		b.l.Remove(last)
		delete(b.m, last.Value.(pair).k)
	}
}
'''),
    'look': ('app/misc/m4.go', '''package misc

func look(a []int, v int) int {
	lo, hi := 0, len(a)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		switch {
		case a[mid] == v:
			return mid
		case a[mid] < v:
			lo = mid + 1
		default:
			hi = mid - 1
		}
	}
	return -1
}
'''),
}

# Look-alikes: short loops over numbers and small helpers, so meaning
# search has near misses to rank below the answer.
LOOKALIKES = [
    ('app/misc/m5.go', '''package misc

func foo(n int) int {
	r := 1
	for i := 2; i <= n; i++ {
		r *= i
	}
	return r
}
'''),
    ('app/misc/m6.go', '''package misc

func qux(n int) int {
	s := 0
	for i := 1; i <= n; i++ {
		s += i * i
	}
	return s
}
'''),
    ('tools/y.py', '''def y(a):
    out = []
    for v in a:
        if v not in out:
            out.append(v)
    return out
'''),
    ('app/misc/m7.go', '''package misc

import "time"

func tick(f func(), every time.Duration, stop <-chan struct{}) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			f()
		case <-stop:
			return
		}
	}
}
'''),
    ('app/misc/m8.go', '''package misc

type ring struct {
	buf  []int
	head int
	full bool
}

func (r *ring) add(v int) {
	r.buf[r.head] = v
	r.head = (r.head + 1) % len(r.buf)
	if r.head == 0 {
		r.full = true
	}
}
'''),
    ('app/misc/m9.go', '''package misc

func rev(s []int) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}
'''),
]

# Real functions from this repository, written out as the agent's work.
REAL = [
    ('app/tool/cap.go', 'Cap'),
    ('app/tool/cap.go', 'ClampRead'),
    ('app/recall/vec.go', 'quantize'),
    ('app/recall/chunk.go', 'split'),
    ('app/run/fork.go', 'BriefFork'),
    ('app/agent/elide.go', 'elideForPages'),
    ('app/recall/tools.go', 'parseSince'),
]

msg('owner', 'Add a small set of helpers to app/misc and tools/, with tests later. Keep each file short.')
msg('agent', 'I will add them one file at a time and build after each.')
order = ['bar', None, 'x', None, 'doIt', None, 'box', None, 'look']
real = iter(REAL)
looks = iter(LOOKALIKES)
for name in order:
    if name is None:
        path, fn = next(real)
        write(path.replace('app/', 'app/copy/'), func(path, fn), why='Next one.')
        p, c = next(looks)
        write(p, c)
        bash('go build ./app/... && go vet ./app/misc', '')
        msg('agent', 'That builds. Moving on to the next helper.')
        continue
    path, code = TARGETS[name]
    write(path, code, id='w-' + name)
for p, c in looks:
    write(p, c)
for path, fn in real:
    write(path.replace('app/', 'app/copy/'), func(path, fn))
msg('owner', 'Thanks. Also check the CI config still runs go vet.')
bash('grep -n vet .github/workflows/*.yml', '.github/workflows/ci.yml:31:      - run: go vet ./...')
msg('agent', 'CI already runs go vet on every push, so nothing to change there.')
msg('owner', 'Good. Write a short note on what you added for the changelog.')
msg('agent', 'Added five small helpers under app/misc and tools/, and copies of a few library functions under app/copy for the tests.')

Q = [
    ('fibonacci', 'bar'),
    ('function that returns the nth fibonacci number', 'bar'),
    ('quicksort', 'x'),
    ('sort a list by splitting it around a middle element and recursing', 'x'),
    ('retry with exponential backoff', 'doIt'),
    ('call a function again after a failure, waiting twice as long each time', 'doIt'),
    ('LRU cache', 'box'),
    ('a map with a size limit that drops the entry used longest ago', 'box'),
    ('binary search', 'look'),
    ('find the position of a value in a sorted slice by halving the range', 'look'),
]
queries = [{'q': q, 'kind': 'behaviour', 'answers': ['w-' + a]} for q, a in Q]

corpus = {'scope_agent': 'coder', 'agents': [{'key': 'coder', 'title': 'Small helpers', 'project': 'xhaos', 'messages': msgs}],
          'queries': queries}
text = json.dumps(corpus, indent=1)
low = text.lower()
for w in BANNED:
    # The queries themselves are the only place the words may be.
    if low.count(w) != sum(q['q'].lower().count(w) for q in queries):
        sys.exit(f'"{w}" appears in the histories')
with open(os.path.join(ROOT, 'cmd/recall-eval/testdata/code.json'), 'w') as f:
    f.write(text + '\n')
print(f'{len(msgs)} messages, {len(queries)} queries')
