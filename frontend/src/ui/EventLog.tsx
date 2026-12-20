// Settings → Developer → "Keep event log": every event the hook engine emits
// (agent created, started, turn ended, completed, terminated…), whether or
// not a hook matched it, stored per workspace up to a cap. Off by default.
// This is what a hook, or a later workflow, would be handed.
//
// The list is a box of its own height that scrolls inside itself: the newest
// 20, "Show N more" for the next page (the server pages it, the page never
// holds the whole log), a filter by kind and agent once there are more than
// ten, and each row's data clamped to one line until you open it.
import { useEffect, useRef, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { Toggle } from './AppearanceSettings.tsx';
import { call } from './state/backend.ts';
import { errorText, useApp } from './state/store.ts';
import { EVENT_FILTER_FROM, EVENT_PAGE, eventDetail, eventLines, showMore, type EventList, type LoggedEvent } from '../hooks.ts';

const HINT = 'Off by default. When on, each event Xhaos emits is stored in the database (kind, time, agent, project and its data: the same things a hook is given) until the newest events fill the cap. Turning it off stops storing and keeps what is there until you clear it. Event data can name paths and prompts: keep it on only while you need it.';

export function EventLog() {
  const ws = useApp(s => s.active);
  const [meta, setMeta] = useState<EventList | null>(null), [rows, setRows] = useState<LoggedEvent[]>([]);
  const [more, setMore] = useState(false), [note, setNote] = useState(''), [open, setOpen] = useState<Set<number>>(new Set());
  const [kind, setKind] = useState(''), [agent, setAgent] = useState(0), [busy, setBusy] = useState(false);
  const latest = useRef({ ws, kind, agent, top: 0 });
  latest.current = { ws, kind, agent, top: rows[0]?.id ?? 0 };
  const ask = (extra: object) => call<EventList>('hook', 'Events', { workspaceId: ws, kind, agentId: agent, ...extra });

  // The newest page (a new filter or Refresh starts over).
  const load = async () => {
    try {
      const l = await ask({ limit: EVENT_PAGE });
      setMeta(l); setRows(l.events); setMore(l.more); setOpen(new Set());
    } catch (e) { setNote(errorText(e)); }
  };
  useEffect(() => { void load(); }, [ws, kind, agent]);
  // Older ones, from the last row on.
  const older = async () => {
    if (busy || !rows.length) return;
    setBusy(true);
    try {
      const l = await ask({ limit: EVENT_PAGE, beforeId: rows[rows.length - 1]!.id });
      setMeta(l); setRows(r => [...r, ...l.events]); setMore(l.more);
    } catch (e) { setNote(errorText(e)); } finally { setBusy(false); }
  };
  // New events arrive in the background while it is on: add them on top, and leave the older pages and the scroll where they are.
  useEffect(() => {
    if (!meta?.keeping) return;
    const t = setInterval(() => {
      const { ws: w, kind: k, agent: a, top } = latest.current;
      call<EventList>('hook', 'Events', { workspaceId: w, kind: k, agentId: a, afterId: top, limit: 100 }).then(l => {
        if (latest.current.ws !== w || latest.current.kind !== k || latest.current.agent !== a) return;
        if (l.more) { void load(); return; } // more than a poll holds arrived: start over
        setMeta(m => (m ? { ...m, total: l.total, matching: l.matching, kinds: l.kinds, agents: l.agents } : l));
        if (l.events.length) setRows(r => [...l.events, ...r.filter(x => x.id < l.events[l.events.length - 1]!.id)]);
      }, () => {});
    }, 5000);
    return () => clearInterval(t);
  }, [ws, meta?.keeping]);

  const set = (on: boolean) => {
    setNote('');
    call('hook', 'SetEventLog', { workspaceId: ws, on }).then(load, e => setNote(errorText(e)));
  };
  const clear = () => {
    if (!window.confirm('Delete the stored events?')) return;
    setKind(''); setAgent(0);
    call('hook', 'ClearEvents', ws).then(() => { setNote('Cleared.'); return load(); }, e => setNote(errorText(e)));
  };
  const toggleRow = (id: number) => setOpen(o => { const n = new Set(o); if (!n.delete(id)) n.add(id); return n; });
  const filtering = !!kind || agent !== 0;

  return <>
    <Toggle name="event-log" label="Keep event log" hint={HINT} on={meta?.keeping === true} onChange={set} />
    {meta && (meta.keeping || meta.total > 0) && (
      <div data-event-log {...stylex.props(s.root)}>
        <div {...stylex.props(s.head)}>
          <span data-event-count>
            {filtering ? `${meta.matching} match, ${meta.total} stored` : `${meta.total} stored`}
            {meta.total >= meta.cap ? ` (newest ${meta.cap} kept)` : ''}
          </span>
          {note && <span {...stylex.props(s.note)}>{note}</span>}
          <span {...stylex.props(s.spacer)} />
          <Button data-event-refresh onClick={() => void load()}>Refresh</Button>
          <Button data-event-clear disabled={meta.total === 0} onClick={clear}>Clear</Button>
        </div>
        {(meta.total > EVENT_FILTER_FROM || filtering) && (
          <div data-event-filter {...stylex.props(s.filters)}>
            <select aria-label="Filter by event kind" data-event-kind value={kind} onChange={e => setKind(e.target.value)} {...stylex.props(s.select)}>
              <option value="">Every kind</option>
              {meta.kinds.map(k => <option key={k} value={k}>{k}</option>)}
            </select>
            <select aria-label="Filter by agent" data-event-agent value={agent} onChange={e => setAgent(Number(e.target.value))} {...stylex.props(s.select)}>
              <option value={0}>Every agent</option>
              {meta.agents.map(a => <option key={a} value={a}>agent #{a}</option>)}
            </select>
            {filtering && <Button data-event-filter-clear onClick={() => { setKind(''); setAgent(0); }}>Clear filter</Button>}
          </div>
        )}
        {rows.length === 0 && <p data-event-empty {...stylex.props(s.muted)}>{filtering ? 'No stored event matches this filter.' : 'Nothing yet: events appear as agents start, finish and end.'}</p>}
        {rows.length > 0 && (
          <div data-event-list tabIndex={0} aria-label="Stored events" {...stylex.props(s.list)}>
            {rows.map(ev => <EventRow key={ev.id} ev={ev} open={open.has(ev.id)} onToggle={() => toggleRow(ev.id)} />)}
            {more && <div {...stylex.props(s.moreRow)}><Button data-event-more disabled={busy} onClick={() => void older()}>{busy ? 'Loading…' : showMore(meta.matching - rows.length)}</Button></div>}
          </div>
        )}
      </div>
    )}
  </>;
}

function EventRow({ ev, open, onToggle }: { ev: LoggedEvent; open: boolean; onToggle(): void }) {
  const detail = eventDetail(ev);
  return (
    <div data-event={ev.kind} {...stylex.props(s.line)}>
      <span {...stylex.props(s.top)}>
        <span {...stylex.props(s.kind)}>{ev.kind}</span>
        <time dateTime={ev.at} title={new Date(ev.at).toLocaleString()} {...stylex.props(s.time)}>{new Date(ev.at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' })}</time>
        <span {...stylex.props(s.muted)}>{ev.agentId ? `agent #${ev.agentId}` : 'no agent'}{ev.projectId ? ` · project ${ev.projectId}` : ''}</span>
      </span>
      {detail && (open
        ? <button type="button" data-event-detail="open" aria-expanded="true" title="Collapse" onClick={onToggle} {...stylex.props(s.detail, s.full)}>{eventLines(ev).join('\n')}</button>
        : <button type="button" data-event-detail="clamped" aria-expanded="false" title="Show all" onClick={onToggle} {...stylex.props(s.detail, s.clamp)}>{detail}</button>)}
    </div>
  );
}

const s = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 6, fontSize: 11 },
  head: { display: 'flex', alignItems: 'center', gap: 8, color: colors.textMuted, fontSize: 10.5 },
  spacer: { flexGrow: 1 },
  note: { color: colors.textMuted, fontSize: 10 },
  filters: { display: 'flex', alignItems: 'center', gap: 6 },
  select: { minWidth: 0, flexShrink: 1, backgroundColor: colors.sunken, color: colors.text, borderWidth: 0, borderRadius: 3, paddingBlock: 4, paddingInline: 6, fontSize: 10.5, fontFamily: 'inherit' },
  muted: { margin: 0, color: colors.textFaint, fontSize: 10.5, lineHeight: 1.5 },
  list: { maxHeight: 260, overflowY: 'auto', overscrollBehavior: 'contain', borderRadius: 4, backgroundColor: colors.sunken, paddingInline: 8, outlineOffset: 2 },
  line: { display: 'flex', flexDirection: 'column', gap: 2, paddingBlock: 5, borderTopWidth: 1, borderTopStyle: 'solid', borderTopColor: colors.lineFaint, ':first-child': { borderTopWidth: 0 } },
  top: { display: 'flex', alignItems: 'baseline', columnGap: 8 },
  kind: { color: colors.text, fontFamily: 'ui-monospace, monospace', fontSize: 10.5 },
  time: { color: colors.textFaint, fontSize: 10, whiteSpace: 'nowrap' },
  detail: { display: 'block', width: '100%', minWidth: 0, margin: 0, padding: 0, borderWidth: 0, backgroundColor: 'transparent', textAlign: 'left', cursor: 'pointer', color: colors.textMuted, fontFamily: 'ui-monospace, monospace', fontSize: 10 },
  clamp: { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
  full: { whiteSpace: 'pre-wrap', wordBreak: 'break-all', maxHeight: 140, overflowY: 'auto' },
  moreRow: { display: 'flex', justifyContent: 'center', paddingBlock: 6, position: 'sticky', bottom: 0, backgroundColor: colors.sunken },
});
