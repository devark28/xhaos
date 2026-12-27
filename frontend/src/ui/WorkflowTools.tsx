// The editor's helpers on the Workflows page: the Run button, the catalog panel
// (click a kind to add it to the text), and the text box that suggests while
// you type. Each one writes into the text and nothing else: the canvas, the
// cards and the checker all read the same text, so they follow.
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type Ref } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors, fonts, breakpoints } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { actionTypes, eventTypes, type TypeInfo } from '../workflows/catalog.ts';
import { insertPart } from '../workflows/insert.ts';
import { suggest, type Suggestions } from '../workflows/suggest.ts';
import { whyNotRun } from '../workflows/live.ts';
import { useWorkflows } from '../workflows/store.ts';

// ---- the Run button ----------------------------------------------------------
export interface RunBox {
  open: boolean; // the row under the header (the JSON box) is shown
  data: string;
  said: { ok: boolean; message: string } | null;
  busy: boolean;
  offer: boolean; // the Run button was pressed with no manual.run entry: offer to add it
}
export const noRun: RunBox = { open: false, data: '', said: null, busy: false, offer: false };

export function RunButton({ id, hasManual, on, box, setBox }: { id: string; hasManual: boolean; on: boolean; box: RunBox; setBox: (b: RunBox) => void }) {
  const why = whyNotRun(hasManual, on);
  const go = async () => {
    if (!hasManual) { setBox({ ...box, offer: true, said: null }); return; }
    if (!on) { setBox({ ...box, said: { ok: false, message: why } }); return; }
    setBox({ ...box, busy: true, said: null, offer: false });
    const said = await useWorkflows.getState().run(id, box.data);
    setBox({ ...box, busy: false, said, open: box.open || !said.ok });
  };
  return (
    <>
      <Button data-workflow-run aria-disabled={!!why || undefined} disabled={box.busy} title={why || 'Start a run now (this workflow only)'} onClick={() => void go()} sx={[s.runBtn, !!why && s.runOff]}>Run</Button>
      <Button data-workflow-run-data aria-expanded={box.open} aria-label="Data for Run (JSON)" title="Data for Run: optional JSON, read as event.data" chosen={box.open} onClick={() => setBox({ ...box, open: !box.open })} sx={s.runData}>{'{ }'}</Button>
    </>
  );
}

export function RunRow({ id, text, hasManual, box, setBox }: { id: string; text: string; hasManual: boolean; box: RunBox; setBox: (b: RunBox) => void }) {
  const { setDraft, pick } = useWorkflows.getState();
  if (!box.open && !box.said && !box.offer) return null;
  const add = () => {
    const r = insertPart(text, 'manual.run');
    if (!r) { setBox({ ...box, offer: false, said: { ok: false, message: 'The text is not valid YAML yet; fix it, then add the entry.' } }); return; }
    setDraft(id, r.text);
    pick(r.id, false);
    setBox({ ...box, offer: false, said: { ok: true, message: `Added “${r.id}” (manual.run) under events. Save, then press Run.` } });
  };
  return (
    <div data-run-row {...stylex.props(s.runRow)}>
      {box.offer && !hasManual && (
        <p data-run-offer {...stylex.props(s.note)}>This workflow has no <code>manual.run</code> event entry, so there is nothing for Run to start. <Button data-run-add onClick={add} sx={s.inline}>Add one</Button> (it goes under <code>events:</code>).</p>
      )}
      {box.open && (
        <label {...stylex.props(s.col)}>
          <span {...stylex.props(s.label)}>Data for Run <span {...stylex.props(s.mono)}>JSON, optional</span></span>
          <textarea rows={2} spellCheck={false} placeholder='{"env": "dev"}' value={box.data} aria-label="Data for Run" data-run-data onChange={e => setBox({ ...box, data: e.target.value, said: null })} {...stylex.props(s.input, s.area, s.monoInput)} />
          <span {...stylex.props(s.help)}>It is <code>{'${event.data}'}</code> in the run. Only this workflow starts: nothing else hears it.</span>
        </label>
      )}
      {box.said && <p role={box.said.ok ? 'status' : 'alert'} data-run-said={box.said.ok ? 'ok' : 'error'} {...stylex.props(s.note, !box.said.ok && s.bad)}>{box.said.message}</p>}
    </div>
  );
}

// ---- the catalog panel -------------------------------------------------------
// Every event kind and action type of the catalog, by group; a click adds a
// skeleton to the text (see workflows/insert.ts), in the Text view and on the canvas alike.
// The first sentence of a kind's help, for the one line under its name.
const oneLine = (help: string) => help.split(/(?<=[.!?])\s/)[0].replace(/`/g, '');
const groupsOf = (list: TypeInfo[]) => {
  const out: { group: string; items: TypeInfo[] }[] = [];
  for (const t of list) (out.find(g => g.group === t.group) ?? (out[out.push({ group: t.group, items: [] }) - 1])).items.push(t);
  return out;
};

export function CatalogPanel({ id, text }: { id: string; text: string }) {
  const [said, setSaid] = useState<{ ok: boolean; message: string } | null>(null);
  const [filter, setFilter] = useState('');
  const { setDraft, pick } = useWorkflows.getState();
  const match = (t: TypeInfo) => !filter.trim() || `${t.type} ${t.label} ${t.help}`.toLowerCase().includes(filter.trim().toLowerCase());
  const sections = useMemo(() => [
    { title: 'Events', note: 'under events:', kind: 'event', groups: groupsOf(eventTypes.filter(match)) },
    { title: 'Actions', note: 'under actions:', kind: 'action', groups: groupsOf(actionTypes.filter(match)) },
  ], [filter]); // eslint-disable-line react-hooks/exhaustive-deps
  const add = (t: TypeInfo) => {
    const r = insertPart(text, t.type);
    if (!r) { setSaid({ ok: false, message: 'The text is not valid YAML yet; fix it, then add.' }); return; }
    setDraft(id, r.text);
    pick(r.id, false);
    setSaid({ ok: true, message: `Added “${r.id}” under ${t.kind}s. Change its TODO fields.` });
  };
  return (
    <section aria-label="Catalog" data-catalog {...stylex.props(s.catalog)}>
      <div {...stylex.props(s.catHead)}>
        <input type="search" aria-label="Filter the catalog" data-catalog-filter placeholder="Filter…" value={filter} onChange={e => setFilter(e.target.value)} {...stylex.props(s.input, s.filter)} />
        {said && <span role={said.ok ? 'status' : 'alert'} data-catalog-said={said.ok ? 'ok' : 'error'} {...stylex.props(s.note, !said.ok && s.bad)}>{said.message}</span>}
      </div>
      <div {...stylex.props(s.catBody)}>
        {sections.map(sec => (
          <div key={sec.kind} data-catalog-section={sec.kind} {...stylex.props(s.catSection)}>
            <h2 {...stylex.props(s.catTitle)}>{sec.title} <span {...stylex.props(s.faint)}>{sec.note}</span></h2>
            {sec.groups.map(g => (
              <div key={g.group} {...stylex.props(s.catGroup)}>
                <h3 {...stylex.props(s.catGroupName)}>{g.group}</h3>
                <ul {...stylex.props(s.catList)}>
                  {g.items.map(t => (
                    <li key={t.type}>
                      <button type="button" data-catalog-item={t.type} title={`Add ${t.type} to ${sec.kind === 'event' ? 'events' : 'actions'}`} onClick={() => add(t)} {...stylex.props(s.catItem)}>
                        <span {...stylex.props(s.catType)}>{t.type}</span>
                        <span {...stylex.props(s.catHelp)}>{oneLine(t.help)}</span>
                      </button>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
            {!sec.groups.length && <p {...stylex.props(s.note)}>Nothing matches.</p>}
          </div>
        ))}
      </div>
    </section>
  );
}

// ---- suggestions while typing ------------------------------------------------
const ROW = 16; // the editor's line height, px
const MAX_SHOWN = 8;

interface Shown { for: string; at: number; s: Suggestions; active: number; moved: boolean }

// A textarea that offers suggestions (workflows/suggest.ts) under the cursor.
// They are only offered: Tab takes the one marked, Enter takes it only after the
// arrows chose it, Esc closes the list, and typing on ignores it.
export function SuggestArea({ value, onText, areaRef, label }: { value: string; onText: (t: string) => void; areaRef: Ref<HTMLTextAreaElement>; label: string }) {
  const own = useRef<HTMLTextAreaElement | null>(null);
  const [shown, setShown] = useState<Shown | null>(null);
  const [pos, setPos] = useState({ left: 0, top: 0, flip: false });
  const setRefs = (el: HTMLTextAreaElement | null) => { own.current = el; if (typeof areaRef === 'function') areaRef(el); else if (areaRef) (areaRef as { current: HTMLTextAreaElement | null }).current = el; };
  const pending = useRef<number | null>(null);
  const open = shown && shown.for === value ? shown : null; // a list made for other text is stale

  const where = (ta: HTMLTextAreaElement, offset: number) => {
    const before = ta.value.slice(0, offset).split('\n');
    const cs = getComputedStyle(ta);
    const ctx = document.createElement('canvas').getContext('2d');
    if (ctx) ctx.font = `${cs.fontSize} ${cs.fontFamily}`;
    const w = ctx ? ctx.measureText('M').width : parseFloat(cs.fontSize) * 0.6;
    const left = parseFloat(cs.paddingLeft) + before[before.length - 1].length * w - ta.scrollLeft;
    const top = parseFloat(cs.paddingTop) + before.length * ROW - ta.scrollTop;
    const lineH = parseFloat(cs.lineHeight) || ROW;
    return { left: Math.max(2, Math.min(left, ta.clientWidth - 250)), top: top - ROW + lineH, flip: top + 180 > ta.clientHeight && top > 190 };
  };
  const compute = (ta: HTMLTextAreaElement, explicit: boolean) => {
    const r = suggest(ta.value, ta.selectionStart, explicit);
    if (!r || ta.selectionStart !== ta.selectionEnd) { setShown(null); return; }
    setPos(where(ta, r.from));
    setShown({ for: ta.value, at: ta.selectionStart, s: r, active: 0, moved: false });
  };
  const take = (n: number) => {
    if (!open) return;
    const item = open.s.items[n];
    if (!item) return;
    const t = value.slice(0, open.s.from) + item.insert + value.slice(open.s.to);
    pending.current = open.s.from + item.insert.length;
    setShown(null);
    onText(t);
  };
  // After the text is taken in, the cursor goes to the end of what was put in.
  useLayoutEffect(() => {
    const ta = own.current;
    if (pending.current != null && ta) { ta.setSelectionRange(pending.current, pending.current); pending.current = null; }
  }, [value]);
  useEffect(() => { if (open) document.querySelector('[data-suggestion][aria-selected=true]')?.scrollIntoView({ block: 'nearest' }); }, [open?.active]); // eslint-disable-line react-hooks/exhaustive-deps

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === ' ' && e.ctrlKey) { e.preventDefault(); compute(e.currentTarget, true); return; }
    if (!open) return;
    const n = open.s.items.length;
    if (e.key === 'ArrowDown') { e.preventDefault(); setShown({ ...open, active: (open.active + 1) % n, moved: true }); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); setShown({ ...open, active: (open.active + n - 1) % n, moved: true }); }
    else if (e.key === 'Tab' && !e.shiftKey) { e.preventDefault(); take(open.active); }
    else if (e.key === 'Enter' && open.moved) { e.preventDefault(); take(open.active); }
    else if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); setShown(null); }
    else if (e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === 'Home' || e.key === 'End' || e.key === 'Enter') setShown(null);
  };
  return (
    <div {...stylex.props(s.suggestWrap)}>
      <textarea ref={setRefs} aria-label={label} data-workflow-text spellCheck={false} wrap="off" value={value}
        aria-autocomplete="list" aria-expanded={!!open} aria-controls={open ? 'workflow-suggestions' : undefined} aria-activedescendant={open ? `suggestion-${open.active}` : undefined}
        onChange={e => { onText(e.target.value); compute(e.target, false); }} onKeyDown={onKey}
        onBlur={() => setShown(null)} onClick={() => setShown(null)} onScroll={() => setShown(null)} {...stylex.props(s.editor)} />
      {open && (
        <div {...stylex.props(s.sgBox)} style={{ left: pos.left, top: pos.flip ? undefined : pos.top, bottom: pos.flip ? `calc(100% - ${pos.top - ROW}px)` : undefined }}>
          <ul role="listbox" id="workflow-suggestions" aria-label="Suggestions" data-suggestions {...stylex.props(s.sgList)}>
            {open.s.items.map((it, n) => (
              <li key={it.insert + n} role="option" id={`suggestion-${n}`} data-suggestion={it.label} aria-selected={n === open.active}
                onMouseDown={e => { e.preventDefault(); take(n); }} onMouseEnter={() => open.active !== n && setShown({ ...open, active: n })}
                {...stylex.props(s.sgItem, n === open.active && s.sgOn)}>
                <span {...stylex.props(s.sgLabel)}>{it.label}</span>
                {it.detail && <span {...stylex.props(s.sgDetail)}>{it.detail}</span>}
              </li>
            ))}
          </ul>
          <div {...stylex.props(s.sgKeys)}>Tab takes it · ↑↓ choose · Esc closes</div>
        </div>
      )}
    </div>
  );
}

const s = stylex.create({
  runBtn: { paddingBlock: 4, paddingInline: 10, borderRadius: 3, borderWidth: 1, borderStyle: 'solid', borderColor: colors.brandLine, color: colors.textStrong, fontSize: 10, flexShrink: 0 },
  runOff: { opacity: 0.45, borderColor: colors.line, cursor: 'help' },
  runData: { paddingBlock: 4, paddingInline: 6, borderRadius: 3, borderWidth: 1, borderStyle: 'solid', borderColor: colors.line, fontSize: 10, fontFamily: fonts.mono, flexShrink: 0 },
  runRow: { display: 'flex', flexDirection: 'column', gap: 6, flexShrink: 0, paddingBlock: 6, borderBlockWidth: 1, borderBlockStyle: 'solid', borderBlockColor: colors.lineFaint },
  col: { display: 'flex', flexDirection: 'column', gap: 3, minWidth: 0 },
  label: { fontSize: 10, color: colors.textMuted },
  mono: { fontFamily: fonts.mono, fontSize: 9, color: colors.textGhost },
  help: { fontSize: 10, color: colors.textGhost, lineHeight: 1.4 },
  note: { margin: 0, color: colors.textMuted, fontSize: 10, lineHeight: 1.45 },
  bad: { color: colors.danger },
  faint: { color: colors.textFaint, fontSize: 10, fontWeight: 400 },
  inline: { paddingBlock: 1, paddingInline: 5, borderRadius: 3, borderWidth: 1, borderStyle: 'solid', borderColor: colors.brandLine, color: colors.textStrong, fontSize: 10 },
  input: { minWidth: 0, width: '100%', boxSizing: 'border-box', backgroundColor: colors.input, color: colors.text, borderWidth: 1, borderStyle: 'solid', borderColor: { default: colors.lineFaint, ':focus': colors.brandLine }, outline: 'none', borderRadius: 3, paddingBlock: { default: 5, [breakpoints.narrow]: 9 }, paddingInline: 7, fontSize: { default: 11, [breakpoints.narrow]: 14 }, fontFamily: 'inherit' },
  monoInput: { fontFamily: fonts.mono, fontSize: { default: 10, [breakpoints.narrow]: 13 } },
  area: { resize: 'vertical', lineHeight: 1.45 },
  filter: { maxWidth: 200 },

  catalog: { display: 'flex', flexDirection: 'column', gap: 6, flexShrink: 0, maxHeight: { default: 'min(300px, 38vh)', [breakpoints.narrow]: '42vh' }, minHeight: 0, borderBlockWidth: 1, borderBlockStyle: 'solid', borderBlockColor: colors.lineFaint, paddingBlock: 6 },
  catHead: { display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap', flexShrink: 0 },
  catBody: { display: 'grid', gridTemplateColumns: { default: 'repeat(2, minmax(0, 1fr))', [breakpoints.narrow]: 'minmax(0, 1fr)' }, gap: 14, overflowY: 'auto', minHeight: 0 },
  catSection: { display: 'flex', flexDirection: 'column', gap: 6, minWidth: 0 },
  catTitle: { margin: 0, fontSize: 11, fontWeight: 600, color: colors.textStrong },
  catGroup: { display: 'flex', flexDirection: 'column', gap: 2 },
  catGroupName: { margin: 0, fontSize: 9, textTransform: 'uppercase', letterSpacing: '0.07em', color: colors.textFaint, fontWeight: 600 },
  catList: { listStyle: 'none', margin: 0, padding: 0, display: 'flex', flexDirection: 'column' },
  catItem: { display: 'flex', flexDirection: 'column', gap: 1, width: '100%', textAlign: 'left', paddingBlock: { default: 3, [breakpoints.narrow]: 8 }, paddingInline: 6, borderRadius: 3, borderWidth: 0, backgroundColor: { default: 'transparent', ':hover': colors.hover }, color: colors.text, cursor: 'pointer', fontFamily: 'inherit' },
  catType: { fontFamily: fonts.mono, fontSize: 10, color: colors.textStrong },
  catHelp: { fontSize: 10, color: colors.textDim, lineHeight: 1.35 },

  suggestWrap: { position: 'relative', flexGrow: 1, minHeight: 0, display: 'flex', flexDirection: 'column' },
  editor: { flexGrow: 1, minHeight: { default: 0, [breakpoints.narrow]: 320 }, width: '100%', boxSizing: 'border-box', resize: 'none', backgroundColor: colors.input, color: colors.text, borderWidth: 1, borderStyle: 'solid', borderColor: { default: colors.lineFaint, ':focus': colors.brandLine }, outline: 'none', borderRadius: 4, padding: 8, fontFamily: fonts.mono, fontSize: { default: 10, [breakpoints.narrow]: 12 }, lineHeight: '16px', tabSize: 2, whiteSpace: 'pre', overflow: 'auto' },
  sgBox: { position: 'absolute', zIndex: 5, width: 'min(380px, calc(100% - 8px))', display: 'flex', flexDirection: 'column', backgroundColor: colors.menu, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineStrong, borderRadius: 4, boxShadow: `0 4px 14px ${colors.shadow}`, overflow: 'hidden' },
  sgList: { listStyle: 'none', margin: 0, padding: 2, maxHeight: MAX_SHOWN * 34, overflowY: 'auto' },
  sgItem: { display: 'flex', flexDirection: 'column', gap: 1, paddingBlock: { default: 3, [breakpoints.narrow]: 8 }, paddingInline: 7, borderRadius: 3, cursor: 'pointer', color: colors.text },
  sgOn: { backgroundColor: colors.selected },
  sgLabel: { fontFamily: fonts.mono, fontSize: 11, color: colors.textStrong },
  sgDetail: { fontSize: 10, color: colors.textDim, lineHeight: 1.35, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
  sgKeys: { fontSize: 9, color: colors.textFaint, paddingBlock: 3, paddingInline: 7, borderTopWidth: 1, borderTopStyle: 'solid', borderTopColor: colors.lineFaint },
});
