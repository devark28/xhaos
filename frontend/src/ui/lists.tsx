// Shared pieces for anything that can grow without limit, so a long item or a
// long list scales the same way everywhere (the rules are in ../lists.ts):
//   Clamp       long text in a card: a few lines, then Show more / Show less in place.
//   MoreList    a long list: the first N, then "Show N more"; a search box past
//               ten items; a list shown past N scrolls inside a capped box.
//   GrantChips  many agents granted something: a count summary, a few chips,
//               "+N" for a searchable list where one or several can be revoked.
import { Fragment, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import * as stylex from '@stylexjs/stylex';
import type { StyleXStyles } from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { PAGE, CHIPS, filterItems, hasSearch, windowed, moreLabel, orderGrants, grantSummary, splitChips, toggleId, allSelected, setAll, type GrantEntry } from '../lists.ts';

// ---- long text -------------------------------------------------------------

// Clamp keeps its children to about `lines` lines and shows Show more / Show
// less only when there is more to show. It clamps by height, so formatted
// text (markdown with paragraphs and code) works too.
export function Clamp({ children, lines = 4, lineHeight = 1.45, fontSize, name = 'text', sx }: { children: ReactNode; lines?: number; lineHeight?: number; fontSize?: number; name?: string; sx?: StyleXStyles }) {
  const box = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false), [over, setOver] = useState(false);
  const measure = () => { const el = box.current; if (el && !open) setOver(el.scrollHeight > el.clientHeight + 1); };
  useLayoutEffect(measure); // every render: the text may have changed
  useLayoutEffect(() => { // and when the width changes, or fonts load
    const el = box.current;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const watch = new ResizeObserver(measure);
    watch.observe(el);
    return () => watch.disconnect();
  }, [open]);
  const clamped = !open && over;
  return (
    <div data-clamp {...stylex.props(clamp.root, sx)}>
      <div ref={box} data-clamp-text data-clamped={clamped || undefined} {...stylex.props(clamp.text(`${(lines * lineHeight).toFixed(2)}em`, lineHeight, fontSize ? `${fontSize}px` : 'inherit'), open && clamp.open, clamped && clamp.fade)}>{children}</div>
      {(over || open) && <Button data-clamp-toggle aria-expanded={open} aria-label={`${open ? 'Show less' : 'Show more'} ${name}`} onClick={() => setOpen(!open)} sx={clamp.toggle}>{open ? 'Show less' : 'Show more'}</Button>}
    </div>
  );
}

const clamp = stylex.create({
  root: { display: 'flex', flexDirection: 'column', alignItems: 'flex-start', minWidth: 0 },
  text: (height: string, lineHeight: number, fontSize: string) => ({ maxHeight: height, lineHeight, fontSize, overflow: 'hidden', width: '100%', minWidth: 0 }),
  open: { maxHeight: 'none', overflow: 'visible' },
  fade: { maskImage: 'linear-gradient(to bottom, #000 calc(100% - 1.6em), transparent)', WebkitMaskImage: 'linear-gradient(to bottom, #000 calc(100% - 1.6em), transparent)' },
  toggle: { marginTop: 2, paddingBlock: 2, paddingInline: 0, fontSize: 10, color: { default: colors.brand, ':hover': colors.brandStrong }, backgroundColor: 'transparent' },
});

// ---- search ----------------------------------------------------------------

export function SearchBox({ value, onChange, label, count }: { value: string; onChange(next: string): void; label: string; count?: string }) {
  return (
    <div {...stylex.props(find.row)}>
      <input type="search" data-list-search value={value} onChange={e => onChange(e.target.value)} placeholder={label} aria-label={label} autoComplete="off" spellCheck={false}
        onKeyDown={e => { if (e.key === 'Escape' && value) { e.stopPropagation(); onChange(''); } }} {...stylex.props(find.input)} />
      {count && <span data-list-count {...stylex.props(find.count)}>{count}</span>}
    </div>
  );
}

const find = stylex.create({
  row: { display: 'flex', alignItems: 'center', gap: 8, marginBottom: 6 },
  input: { flexGrow: 1, minWidth: 0, backgroundColor: colors.card, color: colors.text, borderWidth: 0, borderRadius: 3, paddingBlock: 5, paddingInline: 7, fontSize: 11, fontFamily: 'inherit' },
  count: { flexShrink: 0, fontSize: 10, color: colors.textFaint },
});

// ---- long lists ------------------------------------------------------------

// usePaging is the "first N, then Show N more" state for a list that cannot
// use MoreList (the rows of a table): show the first `shown` rows, then put
// `button` after them.
export function usePaging(total: number, first = PAGE, step = PAGE) {
  const [shown, setShown] = useState(first);
  const hidden = Math.max(0, total - shown);
  const button = (hidden > 0 || shown > first) && (
    <span {...stylex.props(more.foot)}>
      {hidden > 0 && <Button data-list-more onClick={() => setShown(shown + step)} sx={more.button}>{moreLabel(hidden, step)}</Button>}
      {hidden > 0 && <span {...stylex.props(find.count)}>{hidden} not shown</span>}
      {shown > first && <Button data-list-less onClick={() => setShown(first)} sx={more.button}>Show fewer</Button>}
    </span>
  );
  return { shown, button };
}

interface MoreListProps<T> {
  items: readonly T[];
  keyOf(item: T): string | number;
  render(item: T, index: number): ReactNode;
  // What a search matches on (the item's words). Without it there is no search box.
  text?(item: T): string;
  noun?: string; // "memories", "channels": in the search box and the empty note
  first?: number; // shown before Show more
  step?: number;
  always?(item: T): boolean; // stays visible even beyond the first N (the open or edited one)
  listSx?: StyleXStyles; // the items' container (a column with a gap, usually)
  empty?: ReactNode;
}

export function MoreList<T>({ items, keyOf, render, text, noun = 'items', first = PAGE, step = PAGE, always, listSx, empty }: MoreListProps<T>) {
  const [shown, setShown] = useState(first), [query, setQuery] = useState('');
  const searchable = Boolean(text) && hasSearch(items.length, first);
  const found = searchable && query.trim() ? filterItems(items, query, text!) : items;
  const view = windowed(found, shown, always);
  const grown = shown > first && found.length > first; // past the first page: the list scrolls in a capped box
  return (
    <div data-more-list {...stylex.props(more.root)}>
      {searchable && <SearchBox value={query} onChange={setQuery} label={`Search ${noun}`} count={query.trim() ? `${found.length} of ${items.length}` : `${items.length} ${noun}`} />}
      <div data-list-items {...stylex.props(listSx, grown && more.capped)}>
        {view.items.length ? view.items.map((item, i) => <Fragment key={keyOf(item)}>{render(item, i)}</Fragment>) : (query.trim() ? <p data-list-none {...stylex.props(more.none)}>No {noun} match “{query.trim()}”.</p> : empty)}
      </div>
      {(view.hidden > 0 || grown) && (
        <div {...stylex.props(more.foot)}>
          {view.hidden > 0 && <Button data-list-more onClick={() => setShown(shown + step)} sx={more.button}>{moreLabel(view.hidden, step)}</Button>}
          {view.hidden > 0 && <span {...stylex.props(find.count)}>{view.hidden} not shown</span>}
          {grown && <Button data-list-less onClick={() => setShown(first)} sx={more.button}>Show fewer</Button>}
        </div>
      )}
    </div>
  );
}

const more = stylex.create({
  root: { display: 'flex', flexDirection: 'column', minWidth: 0 },
  capped: { maxHeight: 'min(65vh, 560px)', overflowY: 'auto', scrollbarWidth: 'thin', paddingRight: 2 },
  foot: { display: 'flex', alignItems: 'center', gap: 10, marginTop: 8 },
  button: { fontSize: 10, color: colors.brand, paddingBlock: 3, paddingInline: 6 },
  none: { margin: 0, paddingBlock: 6, fontSize: 10.5, color: colors.textFaint },
});

// ---- grants ----------------------------------------------------------------

export interface GrantEntryView extends GrantEntry {
  title?: string; // the agent's full title, for the tooltip and the list
}

// GrantChips shows who holds a grant: "4 trusted · 11 ask", the first few as
// chips (each with its own ×), and "+N" for the rest. "+N" opens a searchable
// list with a check box per grant, and Revoke for every one that is checked.
// A terminated agent stays in the list, greyed and last, so its grant can
// still be revoked. `kinds` are the grant kinds in the order they are summed;
// the first is drawn emphasised. `dataKey` names the data-… attributes.
export function GrantChips({ entries, kinds, onRevoke, dataKey = 'grant', noun = 'agents', max = CHIPS }: {
  entries: readonly GrantEntryView[];
  kinds: readonly string[];
  onRevoke(ids: number[]): Promise<void> | void;
  dataKey?: string;
  noun?: string;
  max?: number;
}) {
  const ordered = orderGrants(entries, kinds) as GrantEntryView[];
  const { shown, extra } = splitChips(ordered, max);
  const [listing, setListing] = useState(false), [query, setQuery] = useState(''), [picked, setPicked] = useState<ReadonlySet<number>>(new Set());
  const [busy, setBusy] = useState(false);
  const known = new Set(ordered.map(e => e.id));
  const chosen = [...picked].filter(id => known.has(id));
  const rows = filterItems(ordered, query, e => `#${e.id} ${e.label} ${e.title ?? ''} ${e.kind} ${e.gone ? 'terminated' : ''}`);
  const ids = rows.map(e => e.id);
  const revoke = async (list: number[]) => {
    if (busy || !list.length) return;
    setBusy(true);
    try { await onRevoke(list); setPicked(new Set()); } finally { setBusy(false); }
  };
  const attr = (id: number) => ({ [`data-${dataKey}`]: id });
  return (
    <div data-grant-chips {...stylex.props(grant.root)}>
      <div {...stylex.props(grant.line)}>
        {ordered.length === 0 ? <span {...stylex.props(grant.summary)}>none</span> : <span data-grant-summary {...stylex.props(grant.summary)}>{grantSummary(ordered, kinds)}</span>}
        {shown.map(e => (
          <span key={e.id} {...attr(e.id)} title={e.title ? `#${e.id} ${e.title}` : undefined} {...stylex.props(grant.chip, e.kind === kinds[0] && !e.gone && grant.chipOn, e.gone && grant.chipGone)}>
            #{e.id} {e.kind}{e.gone ? ' · terminated' : ''}
            <button type="button" aria-label={`Revoke from #${e.id}`} data-revoke={e.id} disabled={busy} onClick={() => void revoke([e.id])} {...stylex.props(grant.x)}>×</button>
          </span>
        ))}
        {extra > 0 && <button type="button" data-grant-more aria-expanded={listing} onClick={() => setListing(!listing)} {...stylex.props(grant.chip, grant.more)}>{listing ? 'Hide' : `+${extra}`}</button>}
      </div>
      {listing && (
        <div data-grant-list role="group" aria-label={`${ordered.length} ${noun} with a grant`} {...stylex.props(grant.panel)}>
          <SearchBox value={query} onChange={setQuery} label={`Search ${noun}`} count={query.trim() ? `${rows.length} of ${ordered.length}` : undefined} />
          <label {...stylex.props(grant.all)}>
            <input type="checkbox" data-grant-all checked={allSelected(picked, ids)} disabled={!ids.length} onChange={e => setPicked(setAll(picked, ids, e.target.checked))} />
            Select {query.trim() ? 'all shown' : 'all'} ({ids.length})
          </label>
          <div data-grant-rows {...stylex.props(grant.rows)}>
            {rows.map(e => (
              <label key={e.id} data-grant-row={e.id} {...stylex.props(grant.row, e.gone && grant.rowGone)}>
                <input type="checkbox" checked={picked.has(e.id)} onChange={() => setPicked(toggleId(picked, e.id))} aria-label={`Select #${e.id}`} />
                <span {...stylex.props(grant.who)}>#{e.id} {e.title || e.label}</span>
                <span {...stylex.props(grant.kind, e.kind === kinds[0] && !e.gone && grant.chipOn)}>{e.gone ? `${e.kind} · terminated` : e.kind}</span>
              </label>
            ))}
            {rows.length === 0 && <p data-list-none {...stylex.props(more.none)}>No {noun} match “{query.trim()}”.</p>}
          </div>
          <div {...stylex.props(grant.actions)}>
            <Button data-grant-revoke-selected disabled={!chosen.length || busy} onClick={() => void revoke(chosen)}>{busy ? 'Revoking…' : chosen.length ? `Revoke ${chosen.length} selected` : 'Revoke selected'}</Button>
            <Button data-grant-close onClick={() => setListing(false)}>Close</Button>
          </div>
        </div>
      )}
    </div>
  );
}

const grant = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 6, minWidth: 0, flexGrow: 1 },
  line: { display: 'flex', gap: 6, alignItems: 'center', flexWrap: 'wrap', minWidth: 0 },
  summary: { fontSize: 10, color: colors.textMuted },
  chip: { display: 'inline-flex', alignItems: 'center', gap: 4, fontSize: 10, paddingInline: 6, paddingBlock: 1, borderRadius: 9, backgroundColor: colors.card, color: colors.textSoft, borderWidth: 0, fontFamily: 'inherit' },
  chipOn: { backgroundColor: colors.brandSoft, color: colors.brand },
  chipGone: { opacity: 0.55, fontStyle: 'italic' },
  more: { cursor: 'pointer', color: { default: colors.brand, ':hover': colors.brandStrong } },
  x: { borderWidth: 0, backgroundColor: 'transparent', color: 'inherit', cursor: 'pointer', padding: 0, fontSize: 11 },
  panel: { display: 'flex', flexDirection: 'column', gap: 4, paddingBlock: 8, paddingInline: 8, borderRadius: 4, backgroundColor: colors.card },
  all: { display: 'flex', alignItems: 'center', gap: 6, fontSize: 10, color: colors.textMuted, paddingBottom: 2 },
  rows: { display: 'flex', flexDirection: 'column', maxHeight: 220, overflowY: 'auto', scrollbarWidth: 'thin' },
  row: { display: 'flex', alignItems: 'center', gap: 7, paddingBlock: 4, fontSize: 10.5, color: colors.textSoft, borderBottomWidth: 1, borderBottomStyle: 'solid', borderBottomColor: colors.lineFaint },
  rowGone: { opacity: 0.55 },
  who: { flexGrow: 1, minWidth: 0, overflow: 'hidden', whiteSpace: 'nowrap', textOverflow: 'ellipsis' },
  kind: { flexShrink: 0, fontSize: 9, color: colors.textFaint, paddingInline: 5, borderRadius: 3 },
  actions: { display: 'flex', gap: 10, alignItems: 'center', marginTop: 4 },
});
