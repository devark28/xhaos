// The pure rules behind the shared list components (ui/lists.tsx): how many
// items a list shows before "Show N more", when it gets a search box, how a
// search matches, and how a set of grants is summed up. No React here, so
// the rules are tested on their own (lists.test.ts).

// A list shows this many items first and this many more per click; past this
// many items it also gets a search box.
export const PAGE = 10;
// A grant row shows this many chips, then "+N".
export const CHIPS = 3;

export const hasSearch = (total: number, threshold = PAGE) => total > threshold;

// filterItems keeps the items whose text contains every word of the query (any
// case, any order). An empty query keeps all.
export function filterItems<T>(items: readonly T[], query: string, text: (item: T) => string): T[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return [...items];
  return items.filter(item => {
    const hay = text(item).toLowerCase();
    return words.every(word => hay.includes(word));
  });
}

// windowed returns the first `shown` items plus any `always` item beyond them
// (the one that is open or being edited stays visible), and how many are left out.
export function windowed<T>(items: readonly T[], shown: number, always?: (item: T) => boolean): { items: T[]; hidden: number } {
  const out = items.filter((item, i) => i < shown || (always?.(item) ?? false));
  return { items: out, hidden: items.length - out.length };
}

// moreLabel is the button that reveals the next page: "Show 10 more", or fewer
// when fewer are left.
export const moreLabel = (hidden: number, step = PAGE) => `Show ${Math.min(step, hidden)} more`;

// A grant (an agent's access to a secret or a node) as the chips show it.
export interface GrantEntry {
  id: number;
  label: string; // the agent's title, '' when unknown
  kind: string; // 'trusted', 'ask', 'allowed'...
  gone?: boolean; // the agent is terminated or unknown: shown greyed, last
}

// orderGrants puts live agents first, then by the kinds' order, then by id.
export function orderGrants(entries: readonly GrantEntry[], kinds: readonly string[]): GrantEntry[] {
  const rank = (kind: string) => { const at = kinds.indexOf(kind); return at < 0 ? kinds.length : at; };
  return [...entries].sort((a, b) => Number(Boolean(a.gone)) - Number(Boolean(b.gone)) || rank(a.kind) - rank(b.kind) || a.id - b.id);
}

// grantSummary is the count line: "4 trusted · 11 ask", with ended agents
// counted apart ("2 terminated"), nothing for an empty kind.
export function grantSummary(entries: readonly GrantEntry[], kinds: readonly string[], goneWord = 'terminated'): string {
  const parts: string[] = [];
  for (const kind of kinds) {
    const n = entries.filter(e => e.kind === kind && !e.gone).length;
    if (n) parts.push(`${n} ${kind}`);
  }
  const gone = entries.filter(e => e.gone).length;
  if (gone) parts.push(`${gone} ${goneWord}`);
  return parts.join(' · ');
}

// splitChips: the chips to show, and how many "+N" stands for. Live agents
// take the chip places first, so a terminated one never hides a live one.
export function splitChips<T extends { gone?: boolean }>(ordered: readonly T[], max = CHIPS): { shown: T[]; extra: number } {
  const shown = ordered.slice(0, max);
  return { shown, extra: ordered.length - shown.length };
}

// toggleId adds or removes an id from a selection, without changing the old one.
export function toggleId(selected: ReadonlySet<number>, id: number): Set<number> {
  const next = new Set(selected);
  if (!next.delete(id)) next.add(id);
  return next;
}

// allSelected: every id of `ids` is selected (false for none).
export const allSelected = (selected: ReadonlySet<number>, ids: readonly number[]) => ids.length > 0 && ids.every(id => selected.has(id));

// setAll selects every id of `ids` (keeping what else is selected), or none of them.
export function setAll(selected: ReadonlySet<number>, ids: readonly number[], on: boolean): Set<number> {
  const next = new Set(selected);
  for (const id of ids) { if (on) next.add(id); else next.delete(id); }
  return next;
}
