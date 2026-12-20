import { test } from 'node:test';
import assert from 'node:assert/strict';
import { afterText, bytesText, eventDetail, eventLines, showMore, cachesText, parseAfter, parseCaches, when } from './hooks.ts';

test('cache lists round-trip through their text', () => {
  const list = [{ path: 'target', requires: 'Cargo.toml' }, { path: '.turbo' }];
  assert.equal(cachesText(list), 'target | Cargo.toml\n.turbo');
  assert.deepEqual(parseCaches('target | Cargo.toml\n\n  .turbo  \n |x'), list);
  assert.deepEqual(parseCaches(''), []);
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
