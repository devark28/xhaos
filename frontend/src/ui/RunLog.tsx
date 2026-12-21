// The run log of Settings → Hooks: what each hook did, newest first. Built
// like the developer event log: the newest 10, "Show N more" for the next
// page (the server pages it; the page never holds the whole log), a filter by
// status and hook once there are more than ten, a box of its own height that
// scrolls inside itself, and each message clamped to one line until opened.
// It reloads its first page when the server says a run was logged (a tiny
// note on the shared stream), only while the section is open.
import { useEffect, useRef, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { call } from './state/backend.ts';
import { useHookLive } from './state/hooklive.ts';
import { errorText, useApp } from './state/store.ts';
import { ACTION_LABEL, RUN_FILTER_FROM, RUN_PAGE, bytesText, mergeTop, showMore, type Hook, type HookKind, type HookRun, type HookRunLog } from '../hooks.ts';

export function RunLog({ kinds }: { kinds: HookKind[] }) {
  const ws = useApp(s => s.active);
  const [meta, setMeta] = useState<HookRunLog | null>(null), [rows, setRows] = useState<HookRun[]>([]);
  const [more, setMore] = useState(false), [note, setNote] = useState(''), [open, setOpen] = useState<Set<number>>(new Set());
  const [status, setStatus] = useState(''), [hookId, setHookId] = useState(0), [busy, setBusy] = useState(false);
  const latest = useRef({ ws, status, hookId });
  latest.current = { ws, status, hookId };
  const ask = (extra: object) => call<HookRunLog>('hook', 'Runs', { workspaceId: ws, status, hookId, ...extra });

  // The newest page (a new filter starts over).
  const load = async () => {
    try {
      const l = await ask({ limit: RUN_PAGE });
      setMeta(l); setRows(l.runs); setMore(l.more); setOpen(new Set()); setNote('');
    } catch (e) { setNote(errorText(e)); }
  };
  useEffect(() => { void load(); }, [ws, status, hookId]);
  const older = async () => {
    if (busy || !rows.length) return;
    setBusy(true);
    try {
      const l = await ask({ limit: RUN_PAGE, beforeId: rows[rows.length - 1]!.id });
      setMeta(l); setRows(r => [...r, ...l.runs]); setMore(l.more);
    } catch (e) { setNote(errorText(e)); } finally { setBusy(false); }
  };
  // A run was logged: fetch the first page again and put what is new on top.
  useHookLive('runs', () => {
    const { ws: w, status: st, hookId: h } = latest.current;
    call<HookRunLog>('hook', 'Runs', { workspaceId: w, status: st, hookId: h, limit: RUN_PAGE }).then(l => {
      if (latest.current.ws !== w || latest.current.status !== st || latest.current.hookId !== h) return;
      setMeta(l);
      setRows(r => { const m = mergeTop(r, l.runs); if (m.reset) setMore(l.more); return m.rows; });
    }, () => {});
  });

  const toggleRow = (id: number) => setOpen(o => { const n = new Set(o); if (!n.delete(id)) n.add(id); return n; });
  const filtering = !!status || hookId !== 0;
  if (!meta) return <p {...stylex.props(s.muted)}>{note || 'Loading…'}</p>;
  return (
    <div data-run-log {...stylex.props(s.root)}>
      <div {...stylex.props(s.head)}>
        <span data-run-count>{filtering ? `${meta.matching} match, ${meta.total} logged` : `${meta.total} logged`}</span>
        {note && <span {...stylex.props(s.note)}>{note}</span>}
        <span {...stylex.props(s.spacer)} />
        {meta.bytesFreed > 0 && <span data-hooks-freed {...stylex.props(s.freed)}>{bytesText(meta.bytesFreed)} freed</span>}
      </div>
      {(meta.total > RUN_FILTER_FROM || filtering) && (
        <div data-run-filter {...stylex.props(s.filters)}>
          <select aria-label="Filter by status" data-run-status value={status} onChange={e => setStatus(e.target.value)} {...stylex.props(s.select, s.selectStatus)}>
            <option value="">Every status</option>
            {meta.statuses.map(v => <option key={v} value={v}>{v}</option>)}
          </select>
          <select aria-label="Filter by hook" data-run-hook value={hookId} onChange={e => setHookId(Number(e.target.value))} {...stylex.props(s.select, s.selectHook)}>
            <option value={0}>Every hook</option>
            {meta.hooks.map(h => <option key={h.id} value={h.id}>{h.name}</option>)}
          </select>
          {filtering && <Button data-run-filter-clear onClick={() => { setStatus(''); setHookId(0); }}>Clear filter</Button>}
        </div>
      )}
      {rows.length === 0 && <p data-hooks-no-runs {...stylex.props(s.muted)}>{filtering ? 'No run matches this filter.' : 'Nothing has run yet.'}</p>}
      {rows.length > 0 && (
        <div data-run-list tabIndex={0} aria-label="Hook runs" {...stylex.props(s.list)}>
          {rows.map(r => <RunLine key={r.id} run={r} kinds={kinds} open={open.has(r.id)} onToggle={() => toggleRow(r.id)} />)}
        </div>
      )}
      {/* Below the box, not inside it: nothing scrolls behind the button. */}
      {rows.length > 0 && more && <div {...stylex.props(s.moreRow)}><Button data-run-more disabled={busy} onClick={() => void older()}>{busy ? 'Loading…' : showMore(meta.matching - rows.length, RUN_PAGE)}</Button></div>}
    </div>
  );
}

function RunLine({ run, kinds, open, onToggle }: { run: HookRun; kinds: HookKind[]; open: boolean; onToggle(): void }) {
  const at = new Date(run.at);
  return (
    <div data-hook-run={run.status} {...stylex.props(s.run)}>
      <span {...stylex.props(s.runHead)}>
        <span {...stylex.props(s.status, run.status === 'ok' ? s.ok : run.status === 'failed' ? s.bad : run.status === 'blocked' ? s.blocked : s.skipped)}>{run.status}</span>
        <span title={run.hookName} {...stylex.props(s.runName)}>{run.hookName}</span>
        {run.bytesFreed > 0 && <span data-run-freed {...stylex.props(s.freed)}>{bytesText(run.bytesFreed)} freed</span>}
        <time dateTime={run.at} title={at.toLocaleString()} {...stylex.props(s.time)}>{at.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}</time>
      </span>
      <span {...stylex.props(s.muted)}>{kinds.find(k => k.kind === run.event)?.label ?? run.event}{run.agentId ? ` · agent #${run.agentId}` : ''} · {ACTION_LABEL[run.action as Hook['action']] ?? run.action} · {run.millis} ms</span>
      {run.message && (open
        ? <button type="button" data-run-message="open" aria-expanded="true" title="Collapse" onClick={onToggle} {...stylex.props(s.message, s.full)}>{run.message}</button>
        : <button type="button" data-run-message="clamped" aria-expanded="false" title="Show all" onClick={onToggle} {...stylex.props(s.message, s.clamp)}>{run.message}</button>)}
    </div>
  );
}

const s = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 6, fontSize: 11 },
  head: { display: 'flex', alignItems: 'center', gap: 8, color: colors.textMuted, fontSize: 10.5 },
  spacer: { flexGrow: 1 },
  note: { color: colors.textMuted, fontSize: 10 },
  freed: { marginLeft: 'auto', color: colors.effectRead, fontSize: 10 },
  filters: { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 6 },
  // The status select keeps the width of its longest option; the hook select
  // takes what is left (at least 9rem) and wraps below on a narrow screen.
  selectStatus: { flexShrink: 0 },
  selectHook: { flexGrow: 1, flexShrink: 1, flexBasis: '9rem', minWidth: 0, maxWidth: '100%' },
  select: { backgroundColor: colors.sunken, color: colors.text, borderWidth: 0, borderRadius: 3, paddingBlock: 4, paddingInline: 6, fontSize: 10.5, fontFamily: 'inherit' },
  muted: { margin: 0, color: colors.textFaint, fontSize: 10.5, lineHeight: 1.5 },
  list: { maxHeight: 260, overflowY: 'auto', overscrollBehavior: 'contain', borderRadius: 4, backgroundColor: colors.sunken, paddingInline: 8, outlineOffset: 2 },
  run: { display: 'flex', flexDirection: 'column', gap: 2, paddingBlock: 5, borderTopWidth: 1, borderTopStyle: 'solid', borderTopColor: colors.lineFaint, ':first-child': { borderTopWidth: 0 } },
  runHead: { display: 'flex', alignItems: 'baseline', gap: 6 },
  runName: { flexGrow: 1, minWidth: 0, color: colors.text, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
  status: { fontSize: 9.5, textTransform: 'uppercase', letterSpacing: 0.4 },
  ok: { color: colors.effectRead },
  bad: { color: colors.danger },
  skipped: { color: colors.textFaint },
  blocked: { color: colors.warn },
  time: { color: colors.textFaint, fontSize: 10, whiteSpace: 'nowrap' },
  message: { display: 'block', width: '100%', minWidth: 0, margin: 0, padding: 0, borderWidth: 0, backgroundColor: 'transparent', textAlign: 'left', cursor: 'pointer', color: colors.textMuted, fontFamily: 'inherit', fontSize: 10.5 },
  clamp: { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
  full: { whiteSpace: 'pre-wrap', wordBreak: 'break-word', maxHeight: 140, overflowY: 'auto' },
  moreRow: { display: 'flex', justifyContent: 'center' },
});
