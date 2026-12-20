// Settings → Developer → "Keep event log": every event the hook engine emits
// (agent created, started, turn ended, completed, terminated…), whether or
// not a hook matched it, stored per workspace up to a cap. Off by default.
// This is what a hook, or a later workflow, would be handed.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { Toggle } from './AppearanceSettings.tsx';
import { call } from './state/backend.ts';
import { errorText, useApp } from './state/store.ts';
import { eventDetail, type EventList } from '../hooks.ts';

const HINT = 'Off by default. When on, each event Xhaos emits is stored in the database (kind, time, agent, project and its data: the same things a hook is given) until the newest events fill the cap. Turning it off stops storing and keeps what is there until you clear it. Event data can name paths and prompts: keep it on only while you need it.';

export function EventLog() {
  const ws = useApp(s => s.active);
  const [list, setList] = useState<EventList | null>(null), [note, setNote] = useState('');
  const load = () => call<EventList>('hook', 'Events', { workspaceId: ws, limit: 100 }).then(setList, e => setNote(errorText(e)));
  useEffect(() => { void load(); }, [ws]);
  // New events arrive in the background while it is on.
  useEffect(() => {
    if (!list?.keeping) return;
    const t = setInterval(() => { void load(); }, 5000);
    return () => clearInterval(t);
  }, [ws, list?.keeping]);
  const set = (on: boolean) => {
    setNote('');
    call('hook', 'SetEventLog', { workspaceId: ws, on }).then(load, e => setNote(errorText(e)));
  };
  const clear = () => {
    if (!window.confirm('Delete the stored events?')) return;
    call('hook', 'ClearEvents', ws).then(() => { setNote('Cleared.'); return load(); }, e => setNote(errorText(e)));
  };
  return <>
    <Toggle name="event-log" label="Keep event log" hint={HINT} on={list?.keeping === true} onChange={set} />
    {list && (list.keeping || list.total > 0) && (
      <div data-event-log {...stylex.props(s.root)}>
        <div {...stylex.props(s.head)}>
          <span data-event-count>{list.total} stored{list.total >= list.cap ? ` (newest ${list.cap} kept)` : ''}{list.total > list.events.length ? `, newest ${list.events.length} shown` : ''}</span>
          {note && <span {...stylex.props(s.note)}>{note}</span>}
          <span {...stylex.props(s.spacer)} />
          <Button data-event-refresh onClick={() => void load()}>Refresh</Button>
          <Button data-event-clear disabled={list.total === 0} onClick={clear}>Clear</Button>
        </div>
        {list.events.length === 0 && <p data-event-empty {...stylex.props(s.muted)}>Nothing yet: events appear as agents start, finish and end.</p>}
        {list.events.map(ev => (
          <div key={ev.id} data-event={ev.kind} {...stylex.props(s.line)}>
            <span {...stylex.props(s.kind)}>{ev.kind}</span>
            <time dateTime={ev.at} title={new Date(ev.at).toLocaleString()} {...stylex.props(s.time)}>{new Date(ev.at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' })}</time>
            <span {...stylex.props(s.muted)}>{ev.agentId ? `agent #${ev.agentId}` : 'no agent'}{ev.projectId ? ` · project ${ev.projectId}` : ''}</span>
            {eventDetail(ev) && <code {...stylex.props(s.detail)}>{eventDetail(ev)}</code>}
          </div>
        ))}
      </div>
    )}
  </>;
}

const s = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 2, fontSize: 11 },
  head: { display: 'flex', alignItems: 'center', gap: 8, color: colors.textMuted, fontSize: 10.5 },
  spacer: { flexGrow: 1 },
  note: { color: colors.textMuted, fontSize: 10 },
  muted: { margin: 0, color: colors.textFaint, fontSize: 10.5, lineHeight: 1.5 },
  line: { display: 'flex', flexWrap: 'wrap', alignItems: 'baseline', columnGap: 8, paddingBlock: 4, borderTopWidth: 1, borderTopStyle: 'solid', borderTopColor: colors.lineFaint },
  kind: { color: colors.text, fontFamily: 'ui-monospace, monospace', fontSize: 10.5 },
  time: { color: colors.textFaint, fontSize: 10, whiteSpace: 'nowrap' },
  detail: { flexBasis: '100%', color: colors.textMuted, fontFamily: 'ui-monospace, monospace', fontSize: 10, whiteSpace: 'pre-wrap', wordBreak: 'break-all' },
});
