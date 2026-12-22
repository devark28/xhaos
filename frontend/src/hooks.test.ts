import { test } from 'node:test';
import assert from 'node:assert/strict';
import { afterText, bytesText, eventDetail, eventLines, showMore, cachesText, parseAfter, parseCaches, linesOf, when, ACTIONS, ACTION_LABEL, WHO_LABEL, modelKey, splitModelKey, webhookHost } from './hooks.ts';

test('cache lists round-trip through their text', () => {
  const list = [{ path: 'target', requires: 'Cargo.toml' }, { path: '.turbo' }, { path: '$XHAOS_PROJECT_CACHE/uv', whole: true }, { path: '$XHAOS_PROJECT_CACHE/cargo-target' }];
  assert.equal(cachesText(list), 'target | Cargo.toml\n.turbo\n$XHAOS_PROJECT_CACHE/uv | whole\n$XHAOS_PROJECT_CACHE/cargo-target');
  assert.deepEqual(parseCaches(cachesText(list)), list);
  assert.deepEqual(parseCaches('target | Cargo.toml\n\n  .turbo  \n |x'), list.slice(0, 2));
  assert.deepEqual(parseCaches(''), []);
});

test('a project\u2019s lines are its own, and an unset list is empty', () => {
  const env = { every: 'A=1', projects: [{ projectId: 7, lines: 'A=2\nB=3' }] };
  assert.equal(linesOf(env, 0), 'A=1');
  assert.equal(linesOf(env, 7), 'A=2\nB=3');
  assert.equal(linesOf(env, 8), '');
  assert.equal(linesOf({ every: '', projects: [] }, 0), '');
});

test('idle delays parse and print', () => {
  assert.deepEqual(parseAfter('24h'), { seconds: 86400 });
  assert.ok('error' in parseAfter('10s'));
  assert.ok('error' in parseAfter('400d'));
  assert.equal(afterText(86400), '1 day');
  assert.equal(afterText(2 * 3600), '2 hours');
  assert.equal(afterText(90 * 60), '90 minutes');
});

test('byte counts print short', () => {
  assert.equal(bytesText(0), '0 B');
  assert.equal(bytesText(1536), '1.5 KB');
  assert.equal(bytesText(56 * 1024 ** 3), '56.0 GB');
  assert.equal(bytesText(300 * 1024 ** 2), '300 MB');
});

test('a hook says when it runs', () => {
  const kinds = [{ kind: 'agent.idle', label: 'An agent has been idle for a while', delay: true }, { kind: 'agent.terminated', label: 'An agent is terminated' }];
  assert.equal(when({ event: 'agent.terminated' }, kinds), 'An agent is terminated');
  assert.equal(when({ event: 'agent.idle', afterSecs: 86400 }, kinds), 'An agent has been idle for a while (1 day)');
  assert.equal(when({ event: 'x.unknown' }, kinds), 'x.unknown');
});

test('eventDetail lists data and counts paths', () => {
  assert.equal(eventDetail({}), '');
  assert.equal(eventDetail({ data: { reason: 'user', n: 3, note: 'two words' }, paths: { worktrees: ['/a', '/b'], touched: [] } }),
    'reason=user n=3 note="two words" worktrees=2');
  assert.equal(eventDetail({ data: { long: 'x'.repeat(100) } }, 10), `long=${'x'.repeat(9)}…`);
});

test('eventLines keeps every field and path whole', () => {
  assert.deepEqual(eventLines({}), []);
  assert.deepEqual(eventLines({ data: { note: 'two words', n: 3, deep: { a: 1 } }, paths: { worktrees: ['/w/1'], touched: ['/w/1/a.rs'] } }),
    ['note=two words', 'n=3', 'deep={"a":1}', 'worktree /w/1', 'touched /w/1/a.rs']);
});

test('showMore names how many the next page adds', () => {
  assert.equal(showMore(57), 'Show 20 more');
  assert.equal(showMore(7), 'Show 7 more');
  assert.equal(showMore(30, 10), 'Show 10 more');
});

import { mergeTop } from './hooks.ts';
import { createHookLive } from './hook-live.ts';

test('a reloaded first page joins the rows already held', () => {
  const held = [{ id: 9 }, { id: 8 }, { id: 7 }, { id: 3 }, { id: 2 }];
  // two new ones, the page overlaps what is held
  assert.deepEqual(mergeTop(held, [{ id: 11 }, { id: 10 }, { id: 9 }, { id: 8 }]), { rows: [{ id: 11 }, { id: 10 }, { id: 9 }, { id: 8 }, { id: 7 }, { id: 3 }, { id: 2 }], reset: false });
  // nothing new: the same
  assert.equal(mergeTop(held, [{ id: 9 }, { id: 8 }]).rows.length, 5);
  // more arrived than a page holds: start over
  assert.deepEqual(mergeTop(held, [{ id: 30 }, { id: 29 }]), { rows: [{ id: 30 }, { id: 29 }], reset: true });
  assert.deepEqual(mergeTop([], [{ id: 1 }]), { rows: [{ id: 1 }], reset: true });
  assert.deepEqual(mergeTop(held, []), { rows: held, reset: false });
});

test('a note reloads only a log that is shown, once per burst', () => {
  const pending: { fn: () => void; ms: number; live: boolean }[] = [];
  const live = createHookLive(1000, { set: (fn, ms) => { const t = { fn, ms, live: true }; pending.push(t); return t; }, clear: h => { (h as { live: boolean }).live = false; } });
  const fire = () => { for (const t of pending.splice(0)) if (t.live) t.fn(); };
  let runs = 0, events = 0, ws = 'w1';
  // Nothing shown: the note is dropped.
  live.notice({ workspaceId: 'w1', kind: 'runs', id: 1 });
  assert.equal(pending.length, 0);
  const stopRuns = live.subscribe('runs', () => ws, () => { runs++; });
  const stopEvents = live.subscribe('events', () => ws, () => { events++; });
  for (let i = 0; i < 5; i++) live.notice({ workspaceId: 'w1', kind: 'runs', id: i });
  live.notice({ workspaceId: 'w2', kind: 'runs', id: 9 }); // another workspace
  assert.equal(pending.find(t => t.live)?.ms, 1000);
  fire();
  assert.deepEqual([runs, events], [1, 0]);
  live.notice({ workspaceId: 'w1', kind: 'events', id: 4 });
  fire();
  assert.deepEqual([runs, events], [1, 1]);
  // Closed: unsubscribed, a pending reload is cancelled.
  live.notice({ workspaceId: 'w1', kind: 'runs', id: 10 });
  stopRuns(); stopEvents();
  fire();
  assert.deepEqual([runs, events], [1, 1]);
  assert.equal(live.subscribers(), 0);
});

test('every action has a label, and the new ones are offered', () => {
  assert.deepEqual(ACTIONS, ['command', 'clean_caches', 'notify', 'start_agent', 'switch_model', 'message_agent']);
  assert.ok(ACTIONS.every(a => ACTION_LABEL[a].length > 0));
  assert.deepEqual(Object.keys(WHO_LABEL), ['event_agent', 'provider_agents', 'move_back']);
});

test('a model menu value round-trips, and keeps a model name with a bar', () => {
  assert.equal(modelKey('claude', 'sonnet'), 'claude|sonnet');
  assert.equal(modelKey('claude', ''), '');
  assert.deepEqual(splitModelKey('openai|gpt|x'), { provider: 'openai', model: 'gpt|x' });
  assert.deepEqual(splitModelKey(''), { provider: '', model: '' });
});

test('a webhook shows its host and never the path that may hold a secret', () => {
  assert.equal(webhookHost('https://hooks.example.com/services/T0/B0/SECRET'), 'hooks.example.com');
  assert.equal(webhookHost('not a url'), '');
});

test('a hook-started agent and a hook’s message carry the hook’s name into the view', async () => {
  const { viewFromSnapshot } = await import('./backend-view.ts');
  const base = { workspaceId: 'w', status: 'idle', policy: { access: 'rw', review: 'auto', commit: 'allowed' }, createdAt: '2026-12-21T10:00:00Z' };
  const view = viewFromSnapshot({
    seq: 2, workspace: { id: 'w', name: 'W' },
    agents: [{ ...base, id: 1, title: 'by hand' }, { ...base, id: 2, title: 'by hook', startedByHook: 5, startedByHookName: 'Review it', hookDepth: 1, hookChain: '#1 → hook “Review it”' }],
    transcript: [{ workspaceId: 'w', seq: 2, agentId: 1, kind: 'agent.message', data: { from: 'owner', body: 'wake up', hookId: 5, hookName: 'Review it', hookDepth: 1 } }],
  } as any);
  const hand = view.agents.find(x => x.id === 1)!, hooked = view.agents.find(x => x.id === 2)!;
  assert.equal(hand.startedByHook, undefined);
  assert.deepEqual(hooked.startedByHook, { id: 5, name: 'Review it', depth: 1, chain: '#1 → hook “Review it”' });
  assert.equal(hand.activity?.[0].hook, 'Review it');
});
