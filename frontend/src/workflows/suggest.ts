// Suggestions while typing in the Text view (design §6.4): what could go at the
// cursor. They come from the catalog, the same one the checker and the schema
// are made from, and from the ids in the text itself, so they work offline and
// never disagree with the checker. Nothing here writes anything: it returns a
// range and a short list, and the editor offers them.
//
// The text is read line by line, not parsed: while someone types it is often not
// valid YAML (a half-written key), and a suggestion is wanted exactly then.
import {
  actionCommon, actionInfo, actionTypes, eventCommon, eventInfo, eventSubFields, eventTypes, functions,
  limitDefaults, runFields, type Param,
} from './catalog.ts';
import { ROOT_KEYS } from './model.ts';

export interface Suggestion {
  label: string; // what is listed
  insert: string; // what replaces the typed part
  detail?: string; // one line about it
}
// The text from..to (offsets) is replaced by the chosen suggestion's insert.
export interface Suggestions { from: number; to: number; items: Suggestion[] }

interface Entry { id: string; type: string; line: number }
interface Line { indent: number; key: string; value: string; item: boolean }

const KEY_LINE = /^(\s*)(- +)?([A-Za-z_][\w-]*):(?:\s+(.*?))?\s*$/;
const parseLine = (s: string): Line | null => {
  const m = KEY_LINE.exec(s.replace(/\s+#.*$/, ''));
  return m ? { indent: m[1].length + (m[2]?.length ?? 0), key: m[3], value: m[4] ?? '', item: !!m[2] } : null;
};
const blank = (s: string) => !s.trim() || s.trim().startsWith('#');
const indentOf = (s: string) => s.length - s.trimStart().length;

// The entries of events: and actions: as the text has them now: id and type.
export function entriesOf(lines: string[], section: 'events' | 'actions'): Entry[] {
  const out: Entry[] = [];
  const at = lines.findIndex(l => l.startsWith(`${section}:`));
  if (at < 0) return out;
  let base = -1;
  for (let i = at + 1; i < lines.length; i++) {
    const l = lines[i];
    if (blank(l)) continue;
    const ind = indentOf(l);
    if (ind === 0) break;
    if (base < 0) base = ind;
    const pl = parseLine(l);
    if (!pl) continue;
    if (ind === base && !pl.item) out.push({ id: pl.key, type: '', line: i });
    else if (ind > base && pl.key === 'type' && out.length && !out.at(-1)!.type) out.at(-1)!.type = pl.value.replace(/^['"]|['"]$/g, '');
  }
  return out;
}

// The keys above the line, nearest first: for `      message:` under `with:` under `notify_owner:` under `actions:`, [with, notify_owner, actions].
function ancestors(lines: string[], row: number, indent: number): { key: string; line: number }[] {
  const out: { key: string; line: number }[] = [];
  let want = indent;
  for (let i = row - 1; i >= 0 && want > 0; i--) {
    if (blank(lines[i])) continue;
    const ind = indentOf(lines[i]);
    if (ind >= want) continue;
    const pl = parseLine(lines[i]);
    want = ind;
    if (pl) out.push({ key: pl.key, line: i });
  }
  return out;
}

const first = (s: string) => s.split(/(?<=[.!?])\s/)[0].replace(/`/g, '');

// Does the text between the entry's header and the next one hold this key already?
function keysOfEntry(lines: string[], from: number): Set<string> {
  const ind = indentOf(lines[from]);
  const keys = new Set<string>();
  const childIndent = indentOf(lines.slice(from + 1).find(l => !blank(l)) ?? '');
  for (let i = from + 1; i < lines.length; i++) {
    if (blank(lines[i])) continue;
    if (indentOf(lines[i]) <= ind) break;
    const pl = parseLine(lines[i]);
    if (pl && indentOf(lines[i]) === childIndent) keys.add(pl.key);
  }
  return keys;
}

const paramItem = (p: Param): Suggestion => ({ label: p.name, insert: `${p.name}: `, detail: `${p.type}${p.required ? ', required' : ''} · ${first(p.help)}` });
const matches = (items: Suggestion[], typed: string): Suggestion[] => {
  const t = typed.toLowerCase();
  if (!t) return items;
  const starts = items.filter(i => i.label.toLowerCase().startsWith(t));
  // What starts like the typed text; only when nothing does, what has it inside.
  const all = starts.length ? starts : items.filter(i => i.label.toLowerCase().includes(t));
  // Exactly what is typed, and nothing else: nothing to offer.
  return all.length === 1 && all[0].insert === typed ? [] : all;
};

// Expression: what can follow the dots typed so far, in ${…}, or in where/if/until.
function expression(text: string, lines: string[], row: number, expr: string, cursor: number): Suggestions | null {
  const token = (/([A-Za-z_]\w*(?:\.\w*)*)?$/.exec(expr) ?? [''])[0] ?? '';
  const segs = token.split('.');
  const typed = segs.pop() ?? '';
  const from = cursor - typed.length;
  const events = entriesOf(lines, 'events');
  const actions = entriesOf(lines, 'actions');
  const vars = varNames(lines);
  const root = segs[0];
  let items: Suggestion[] = [];
  if (!segs.length) {
    items = [
      { label: 'event', insert: 'event', detail: 'the event that started the run' },
      { label: 'incoming', insert: 'incoming', detail: 'in a wait’s where: the event being tested' },
      { label: 'actions', insert: 'actions', detail: 'what an earlier action returned' },
      { label: 'vars', insert: 'vars', detail: 'the names under vars:' },
      { label: 'run', insert: 'run', detail: 'the run itself' },
      ...functions.map(fn => ({ label: `${fn}()`, insert: `${fn}(`, detail: 'function' })),
    ];
  } else if (root === 'event' || root === 'incoming') {
    const kinds = root === 'incoming'
      ? [waitEvent(lines, row)].filter(Boolean) as string[]
      : events.map(e => e.type).filter(Boolean);
    const infos = (kinds.length ? kinds : root === 'event' ? eventTypes.map(t => t.type) : []).map(k => eventInfo(k)).filter(Boolean);
    if (segs.length === 1) {
      const seen = new Set<string>();
      for (const info of infos) for (const fl of info!.fields) if (!seen.has(fl.name)) { seen.add(fl.name); items.push({ label: fl.name, insert: fl.name, detail: first(fl.help) }); }
    } else if (segs.length === 2 && eventSubFields[segs[1]]) {
      items = eventSubFields[segs[1]].map(n => ({ label: n, insert: n }));
    }
  } else if (root === 'actions') {
    if (segs.length === 1) items = actions.map(a => ({ label: a.id, insert: a.id, detail: a.type }));
    else if (segs.length === 2) {
      const a = actions.find(x => x.id === segs[1]);
      const info = a && actionInfo(a.type);
      if (info) items = info.fields.map(fl => ({ label: fl.name, insert: fl.name, detail: first(fl.help) }));
    }
  } else if (root === 'vars' && segs.length === 1) items = vars.map(v => ({ label: v, insert: v }));
  else if (root === 'run' && segs.length === 1) items = runFields.map(n => ({ label: n, insert: n }));
  items = matches(items, typed);
  return items.length ? { from, to: cursor + trailingWord(text, cursor), items } : null;
}

const trailingWord = (text: string, cursor: number) => /^[\w]*/.exec(text.slice(cursor))![0].length;

function varNames(lines: string[]): string[] {
  const at = lines.findIndex(l => l.startsWith('vars:'));
  if (at < 0) return [];
  const out: string[] = [];
  let base = -1;
  for (let i = at + 1; i < lines.length; i++) {
    if (blank(lines[i])) continue;
    const ind = indentOf(lines[i]);
    if (ind === 0) break;
    if (base < 0) base = ind;
    const pl = parseLine(lines[i]);
    if (pl && ind === base) out.push(pl.key);
  }
  return out;
}

// The event kind a wait in which the cursor sits waits for.
function waitEvent(lines: string[], row: number): string | null {
  let ind = indentOf(lines[row]);
  for (let i = row; i >= 0; i--) {
    if (blank(lines[i])) continue;
    if (indentOf(lines[i]) > ind) continue;
    ind = indentOf(lines[i]);
    const pl = parseLine(lines[i]);
    if (pl?.key === 'with') {
      for (let j = i + 1; j < lines.length && (blank(lines[j]) || indentOf(lines[j]) > ind); j++) {
        const q = parseLine(lines[j]);
        if (q?.key === 'event') return q.value.replace(/^['"]|['"]$/g, '');
      }
    }
    if (ind === 0) break;
  }
  return null;
}

// suggest: what to offer at `cursor` (an offset in `text`). `explicit` is the owner
// asking (Ctrl+Space): then even an empty key position lists its keys; otherwise
// a key is offered only once it has a first letter.
export function suggest(text: string, cursor: number, explicit = false): Suggestions | null {
  const lines = text.split('\n');
  const before = text.slice(0, cursor);
  const row = before.split('\n').length - 1;
  const lineStart = cursor - (before.length - (before.lastIndexOf('\n') + 1));
  const prefix = lines[row].slice(0, cursor - lineStart);

  // Inside ${ … } (still open).
  const open = prefix.lastIndexOf('${');
  if (open >= 0 && !prefix.slice(open).includes('}')) return expression(text, lines, row, prefix.slice(open + 2), cursor);

  const am = /^(\s*)(- +)?([A-Za-z_][\w-]*):\s+(.*)$/.exec(prefix);
  const keyOnly = /^(\s*)(- +)?([A-Za-z_]*)$/.exec(prefix);
  const listItem = /^(\s*)- +(.*)$/.exec(prefix);

  // A value after `key: `.
  if (am) {
    const [, pad, dash, key, rest] = am;
    const indent = pad.length + (dash?.length ?? 0);
    const ups = ancestors(lines, row, indent);
    const top = ups.at(-1)?.key;
    const typed = (/[\w.]*$/.exec(rest) ?? [''])[0];
    const from = cursor - typed.length;
    const to = cursor + trailingWord(text, cursor);
    const done = (items: Suggestion[], t = typed) => { const r = matches(items, t); return r.length ? { from, to, items: r } : null; };
    if (['where', 'if', 'until', 'link'].includes(key) && !/^['"]/.test(rest) && (key !== 'until')) return expression(text, lines, row, rest, cursor);
    if (key === 'type' && (top === 'events' || top === 'actions')) {
      const list = top === 'events' ? eventTypes : actionTypes;
      return done(list.map(t => ({ label: t.type, insert: t.type, detail: `${t.label} · ${first(t.help)}` })));
    }
    if (key === 'event' && ups[0]?.key === 'with' && top === 'actions') {
      return done(eventTypes.map(t => ({ label: t.type, insert: t.type, detail: t.label })));
    }
    if (['then', 'after', 'on_fail'].includes(key)) return reference(text, lines, key, rest, cursor);
    if (key === 'enabled') return done([{ label: 'true', insert: 'true' }, { label: 'false', insert: 'false' }]);
    const p = paramsHere(lines, ups).find(q => q.name === key);
    if (p?.options) return done(p.options.map(o => ({ label: o, insert: o })));
    return null;
  }

  // A list item of then/after: `- actions.`.
  if (listItem) {
    const ups = ancestors(lines, row, listItem[1].length);
    const key = ups[0]?.key;
    if (key && ['then', 'after', 'on_fail'].includes(key)) return reference(text, lines, key, listItem[2], cursor);
    return null;
  }

  // A key.
  if (keyOnly) {
    const [, pad, dash, typed] = keyOnly;
    if (!typed && !explicit) return null;
    const indent = pad.length + (dash?.length ?? 0);
    const ups = ancestors(lines, row, indent);
    const items = keysHere(lines, indent, ups);
    const r = matches(items, typed);
    return r.length ? { from: cursor - typed.length, to: cursor + trailingWord(text, cursor), items: r } : null;
  }
  return null;
}

// then/after/on_fail: actions.<id> (and events.<id> for after), for the ids the text has.
function reference(text: string, lines: string[], key: string, rest: string, cursor: number): Suggestions | null {
  const typed = (/[\w.]*$/.exec(rest) ?? [''])[0];
  const items: Suggestion[] = [];
  for (const a of entriesOf(lines, 'actions')) items.push({ label: `actions.${a.id}`, insert: `actions.${a.id}`, detail: a.type });
  if (key === 'after') for (const e of entriesOf(lines, 'events')) items.push({ label: `events.${e.id}`, insert: `events.${e.id}`, detail: e.type });
  const r = matches(items, typed);
  return r.length ? { from: cursor - typed.length, to: cursor + trailingWord(text, cursor), items: r } : null;
}

// The params of the type of the entry the cursor is in, when it is under `with:` (an action) or in the entry (an event).
function paramsHere(lines: string[], ups: { key: string; line: number }[]): Param[] {
  const top = ups.at(-1)?.key;
  if (top === 'events' && ups.length === 2) {
    const e = entriesOf(lines, 'events').find(x => x.line === ups[0].line);
    return [...((e && eventInfo(e.type)?.params) || []), ...eventCommon];
  }
  if (top === 'actions' && ups.length === 3 && ups[0].key === 'with') {
    const a = entriesOf(lines, 'actions').find(x => x.line === ups[1].line);
    return a ? actionInfo(a.type)?.params ?? [] : [];
  }
  if (top === 'actions' && ups.length === 2) return actionCommon;
  return [];
}

// The keys valid where the cursor is, apart from those the entry has already.
function keysHere(lines: string[], indent: number, ups: { key: string; line: number }[]): Suggestion[] {
  if (!ups.length) {
    const present = new Set(lines.map(parseLine).filter((l): l is Line => !!l && l.indent === 0).map(l => l.key));
    return ROOT_KEYS.filter(k => !present.has(k)).map(k => ({ label: k, insert: `${k}: `, detail: 'workflow' }));
  }
  const top = ups.at(-1)!.key;
  if (top === 'limits' && ups.length === 1) {
    const present = new Set<string>();
    for (let i = ups[0].line + 1; i < lines.length && (blank(lines[i]) || indentOf(lines[i]) > 0); i++) { const pl = parseLine(lines[i]); if (pl) present.add(pl.key); }
    return Object.entries(limitDefaults).filter(([k]) => !present.has(k)).map(([k, v]) => ({ label: k, insert: `${k}: `, detail: `default ${v.value} · ${v.help}` }));
  }
  if (ups.length === 2 && (top === 'events' || top === 'actions')) {
    const present = keysOfEntry(lines, ups[0].line);
    const entry = (top === 'events' ? entriesOf(lines, 'events') : entriesOf(lines, 'actions')).find(x => x.line === ups[0].line);
    const out: Suggestion[] = [{ label: 'type', insert: 'type: ', detail: top === 'events' ? 'the event kind' : 'the action type' }];
    if (top === 'events') {
      const info = entry && entry.type ? eventInfo(entry.type) : undefined;
      for (const q of [...(info?.params ?? []), ...eventCommon]) out.push(paramItem(q));
    } else {
      out.push({ label: 'with', insert: `with:\n${' '.repeat(indent + 2)}`, detail: 'the action’s own fields' });
      out.push({ label: 'then', insert: 'then: ', detail: 'what runs next: actions.<id>' });
      for (const q of actionCommon) out.push(paramItem(q));
    }
    return out.filter((i, n) => !present.has(i.label) && out.findIndex(o => o.label === i.label) === n);
  }
  if (top === 'actions' && ups.length === 3 && ups[0].key === 'with') {
    const a = entriesOf(lines, 'actions').find(x => x.line === ups[1].line);
    const info = a ? actionInfo(a.type) : undefined;
    const present = new Set<string>();
    for (let i = ups[0].line + 1; i < lines.length && (blank(lines[i]) || indentOf(lines[i]) > indentOf(lines[ups[0].line])); i++) { const pl = parseLine(lines[i]); if (pl) present.add(pl.key); }
    return (info?.params ?? []).filter(q => !present.has(q.name)).map(paramItem);
  }
  return [];
}
