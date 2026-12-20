import { test } from 'node:test';
import assert from 'node:assert/strict';
import { PAGE, filterItems, hasSearch, windowed, moreLabel, orderGrants, grantSummary, splitChips, toggleId, allSelected, setAll, type GrantEntry } from './lists.ts';

test('a list gets a search box only past ten items', () => {
  assert.equal(hasSearch(0), false);
  assert.equal(hasSearch(PAGE), false);
  assert.equal(hasSearch(PAGE + 1), true);
});

test('search needs every word, in any case and order', () => {
  const items = ['Fix upload retry loop', 'Calibrate wrist gravity', 'Review PR #20'];
  assert.deepEqual(filterItems(items, 'RETRY upload', s => s), ['Fix upload retry loop']);
  assert.deepEqual(filterItems(items, '  ', s => s), items);
  assert.deepEqual(filterItems(items, 'zzz', s => s), []);
  assert.notEqual(filterItems(items, '', s => s), items, 'a copy, not the same array');
});

test('the window shows the first N and what must stay visible', () => {
  const items = Array.from({ length: 25 }, (_, i) => i);
  assert.deepEqual(windowed(items, 10), { items: items.slice(0, 10), hidden: 15 });
  const kept = windowed(items, 10, n => n === 20);
  assert.deepEqual(kept.items, [...items.slice(0, 10), 20]);
  assert.equal(kept.hidden, 14);
  assert.deepEqual(windowed(items, 30), { items, hidden: 0 });
});

test('the button names the next page, or what is left', () => {
  assert.equal(moreLabel(25), 'Show 10 more');
  assert.equal(moreLabel(4), 'Show 4 more');
  assert.equal(moreLabel(25, 5), 'Show 5 more');
});

const grants: GrantEntry[] = [
  { id: 9, label: 'nine', kind: 'ask' },
  { id: 4, label: 'four', kind: 'trusted', gone: true },
  { id: 2, label: 'two', kind: 'ask' },
  { id: 7, label: 'seven', kind: 'trusted' },
  { id: 1, label: 'one', kind: 'ask', gone: true },
];

test('live agents come first, trusted before ask, by id', () => {
  assert.deepEqual(orderGrants(grants, ['trusted', 'ask']).map(g => g.id), [7, 2, 9, 4, 1]);
});

test('the summary counts live grants by kind and terminated agents apart', () => {
  assert.equal(grantSummary(grants, ['trusted', 'ask']), '1 trusted · 2 ask · 2 terminated');
  assert.equal(grantSummary([], ['trusted', 'ask']), '');
  assert.equal(grantSummary([{ id: 1, label: '', kind: 'allowed' }], ['allowed']), '1 allowed');
});

test('at most a few chips, and +N for the rest', () => {
  const ordered = orderGrants(grants, ['trusted', 'ask']);
  const { shown, extra } = splitChips(ordered);
  assert.deepEqual(shown.map(g => g.id), [7, 2, 9]);
  assert.equal(extra, 2);
  assert.deepEqual(splitChips(ordered.slice(0, 2)), { shown: ordered.slice(0, 2), extra: 0 });
});

test('selection toggles, selects all shown and clears them', () => {
  const none = new Set<number>();
  const one = toggleId(none, 3);
  assert.deepEqual([...one], [3]);
  assert.equal(none.size, 0, 'the old selection is untouched');
  assert.deepEqual([...toggleId(one, 3)], []);
  assert.equal(allSelected(one, []), false);
  assert.equal(allSelected(one, [3]), true);
  assert.equal(allSelected(one, [3, 4]), false);
  const all = setAll(one, [4, 5], true);
  assert.deepEqual([...all].sort(), [3, 4, 5]);
  assert.deepEqual([...setAll(all, [3, 4], false)], [5]);
});
