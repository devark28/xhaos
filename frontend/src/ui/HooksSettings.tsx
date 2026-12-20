// Settings → Hooks: what Xhaos does by itself when something happens (an
// agent is terminated, has been idle a day...). A hook is "on this event,
// run this action"; the action is a command (approved by you when you turn
// its switch on, then run in the sandbox as the agent could) or the built-in cleaner of
// build caches in the worktrees the agent created. Below the list: the
// cleaner's folders, a shared Cargo target per project, and the log of runs.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button, Info } from './kit.tsx';
import { Toggle } from './AppearanceSettings.tsx';
import { call } from './state/backend.ts';
import { refreshProjects } from './state/projects.ts';
import { toast, errorText, get, useApp } from './state/store.ts';
import {
  ACTION_LABEL, bytesText, cachesText, parseAfter, parseCaches, when,
  type Hook, type HookKind, type HookOverview, type HookRun, type HookRunLog,
} from '../hooks.ts';

const HINT = 'A hook runs by itself when its event happens. A command hook is off until you switch it on and approve the exact command shown, and the scripts it names (bash x.sh, ./x.sh, python3 x.py) are approved by their content: if one changes, the hook does not run and switches itself off until you approve it again. Editing the command turns it off too. It runs inside the sandbox, in the agent’s project, with the agent’s own access (a read-only agent’s hook cannot write) and no secrets. What happened reaches it only as environment variables (XHAOS_AGENT, XHAOS_WORKTREES, XHAOS_EVENT…), never inside the command text.';
const SANDBOX_NOTE = 'It runs by itself when the event happens, inside the sandbox, in the agent’s project, with the agent’s own access (a read-only agent’s hook cannot write) and no secrets. What happened reaches it only as environment variables. Editing the command, or a script it names, turns the hook off and asks again.';
const CLEAN_HINT = 'Removes build caches (the folders listed below) from the git worktrees the agent created with git worktree add, and only those. It never touches source, tracked files, anything uncommitted, other worktrees, or the project’s own folder.';

interface Draft { id: number; name: string; event: string; after: string; projectId: number; action: Hook['action']; command: string; enabled: boolean; saved: string }
const blank = (kinds: HookKind[]): Draft => ({ id: 0, name: '', event: kinds[0]?.kind ?? 'agent.terminated', after: '24h', projectId: 0, action: 'clean_caches', command: '', enabled: true, saved: '' });

export function HooksSettings() {
  const ws = useApp(s => s.active), projects = useApp(s => s.projects);
  const [over, setOver] = useState<HookOverview | null>(null), [log, setLog] = useState<HookRunLog | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null), [error, setError] = useState(''), [confirming, setConfirming] = useState(0);
  const [caches, setCaches] = useState(''), [note, setNote] = useState('');

  const load = async () => {
    try {
      const o = await call<HookOverview>('hook', 'Hooks', ws);
      setOver(o); setCaches(cachesText(o.settings.caches));
      setLog(await call<HookRunLog>('hook', 'Runs', { workspaceId: ws, limit: 50 }));
    } catch (e) { setNote(errorText(e)); }
  };
  useEffect(() => { void load(); }, [ws]);
  // Runs happen in the background: look again now and then while the section is open.
  useEffect(() => {
    const t = setInterval(() => { call<HookRunLog>('hook', 'Runs', { workspaceId: ws, limit: 50 }).then(setLog, () => {}); }, 8000);
    return () => clearInterval(t);
  }, [ws]);

  if (!over) return <p {...stylex.props(s.muted)}>{note || 'Loading…'}</p>;
  const scope = (id: number) => (id ? projects.find(p => p.id === id)?.name ?? `project ${id}` : 'every project');
  const act = async <T,>(what: string, run: () => Promise<T>) => {
    try { const out = await run(); await load(); return out; } catch (e) { toast(`Could not ${what}: ${errorText(e)}`); return null; }
  };

  const edit = (h: Hook) => { setError(''); setDraft({ id: h.id, name: h.name, event: h.event, after: h.afterSecs ? `${Math.round(h.afterSecs / 60)}m` : '24h', projectId: h.projectId, action: h.action, command: h.command ?? '', enabled: h.enabled, saved: h.command ?? '' }); };
  const save = async () => {
    if (!draft) return;
    const kind = over.kinds.find(k => k.kind === draft.event);
    let afterSecs = 0;
    if (kind?.delay) {
      const r = parseAfter(draft.after);
      if ('error' in r) { setError(r.error); return; }
      afterSecs = r.seconds;
    }
    if (draft.action === 'command' && !draft.command.trim()) { setError('Write the command to run.'); return; }
    const name = draft.name.trim() || `${ACTION_LABEL[draft.action]}: ${when({ event: draft.event, afterSecs }, over.kinds).toLowerCase()}`;
    const saved = await act('save the hook', () => call<Hook>('hook', 'Save', {
      workspaceId: ws, id: draft.id, projectId: draft.projectId, name, event: draft.event, afterSecs, action: draft.action,
      command: draft.action === 'command' ? draft.command : '', enabled: draft.enabled,
    }));
    if (saved) setDraft(null);
  };
  // A command hook whose command is not approved is off. Turning it on asks first, showing the command, and approves exactly that text.
  const toggle = (h: Hook, on: boolean, approve = false) => act(on ? 'turn the hook on' : 'turn the hook off', () => call('hook', 'SetEnabled', { workspaceId: ws, id: h.id, enabled: on, approve }));
  const switchOf = (h: Hook, on: boolean) => {
    if (on && h.action === 'command' && (!h.approved || changed(h))) { setConfirming(h.id); return; }
    void toggle(h, on);
  };
  const changed = (h: Hook) => (h.changed?.length ?? 0) > 0;
  const saveCaches = async () => {
    const out = await act('save the folders', () => call('hook', 'SetCaches', { workspaceId: ws, caches: parseCaches(caches) }));
    if (out) setNote('Saved.');
  };
  const share = async (id: number, on: boolean) => {
    try { await call('project', 'SetSharedCargoTarget', { workspaceId: get().active, id, on }); await refreshProjects(); }
    catch (e) { toast(`Could not change the project: ${errorText(e)}`); }
  };

  const draftKind = draft ? over.kinds.find(k => k.kind === draft.event) : undefined;
  return (
    <div data-hooks-settings {...stylex.props(s.root)}>
      <p {...stylex.props(s.muted)}>Do something when an agent’s life changes. <Info text={HINT} /></p>

      {over.hooks.length === 0 && <p data-hooks-empty {...stylex.props(s.muted)}>No hooks yet: nothing runs by itself until you add one with “Add a hook…”. To keep Rust builds from filling the disk, add one with the action “Clean build caches”, for example when an agent is terminated.</p>}
      {over.hooks.map(h => (
        <div key={h.id} data-hook={h.id} {...stylex.props(s.item)}>
          <Toggle name={`hook-${h.id}`} label={h.name} on={h.enabled} onChange={on => switchOf(h, on)} />
          <span {...stylex.props(s.muted)}>
            {ACTION_LABEL[h.action]} · when: {when(h, over.kinds).toLowerCase()} · in {scope(h.projectId)}
          </span>
          {h.action === 'command' && <code {...stylex.props(s.code)}>{h.command}</code>}
          {h.action === 'command' && !!h.scripts?.length && <span data-hook-scripts {...stylex.props(s.muted)}>Scripts approved by content: {h.scripts.join(', ')}</span>}
          {h.action === 'command' && !h.approved && confirming !== h.id && <span data-hook-unapproved {...stylex.props(s.muted)}>Off: switch on to approve this command{h.scripts?.length ? ' and its scripts' : ''}.</span>}
          {h.action === 'command' && h.approved && changed(h) && confirming !== h.id && (
            <span data-hook-changed {...stylex.props(s.warn)}>Changed since you approved it: {h.changed?.join(', ')}. It will not run until you approve it again.</span>
          )}
          {confirming === h.id && (
            <div data-hook-confirm {...stylex.props(s.confirm)}>
              <strong {...stylex.props(s.confirmHead)}>{h.approved ? 'Approve the changed script and keep the hook on?' : 'Approve this command and turn the hook on?'}</strong>
              <code data-hook-confirm-command {...stylex.props(s.code, s.codeBox)}>{h.command}</code>
              {!!h.scripts?.length && <span data-hook-confirm-scripts {...stylex.props(s.muted)}>Also approved, by their content as they are now: {h.scripts.join(', ')}. If one changes, the hook stops running and switches itself off.</span>}
              {changed(h) && <span data-hook-confirm-changed {...stylex.props(s.warn)}>Changed since your last approval: {h.changed?.join(', ')}.</span>}
              <span {...stylex.props(s.muted)}>{SANDBOX_NOTE}</span>
              <div {...stylex.props(s.actions)}>
                <Button data-hook-confirm-cancel onClick={() => setConfirming(0)}>Cancel</Button>
                <Button data-hook-confirm-ok onClick={async () => { setConfirming(0); await toggle(h, true, true); }}>Approve and turn on</Button>
              </div>
            </div>
          )}
          <div {...stylex.props(s.actions)}>
            {h.action === 'command' && h.approved && changed(h) && confirming !== h.id && <Button data-hook-reapprove onClick={() => setConfirming(h.id)}>Approve again…</Button>}
            <Button data-hook-edit onClick={() => edit(h)}>Edit</Button>
            <Button data-hook-delete onClick={() => act('delete the hook', () => call('hook', 'Delete', { workspaceId: ws, id: h.id }))}>Delete</Button>
          </div>
        </div>
      ))}

      {draft ? (
        <div data-hook-form {...stylex.props(s.form)}>
          <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Name</span>
            <input data-hook-name value={draft.name} onChange={e => setDraft({ ...draft, name: e.target.value })} placeholder="Named after what it does and when" {...stylex.props(s.input)} /></label>
          <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>When</span>
            <select data-hook-event value={draft.event} onChange={e => setDraft({ ...draft, event: e.target.value })} {...stylex.props(s.input)}>
              {over.kinds.map(k => <option key={k.kind} value={k.kind}>{k.label}</option>)}
            </select></label>
          {draftKind?.delay && <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Idle for<Info text="How long a completed agent must rest, with no new message, before the hook runs: 90m, 24h, 2d. Any new activity starts the count again." /></span>
            <input data-hook-after value={draft.after} onChange={e => setDraft({ ...draft, after: e.target.value })} placeholder="24h" {...stylex.props(s.input)} /></label>}
          <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>In</span>
            <select data-hook-project value={draft.projectId} onChange={e => setDraft({ ...draft, projectId: Number(e.target.value) })} {...stylex.props(s.input)}>
              <option value={0}>Every project</option>
              {projects.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
            </select></label>
          <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Action<Info text={CLEAN_HINT} /></span>
            <select data-hook-action value={draft.action} onChange={e => setDraft({ ...draft, action: e.target.value as Hook['action'] })} {...stylex.props(s.input)}>
              <option value="clean_caches">{ACTION_LABEL.clean_caches}</option>
              <option value="command">{ACTION_LABEL.command}</option>
            </select></label>
          {draft.action === 'command' && <>
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Command</span>
              <textarea data-hook-command rows={3} value={draft.command} onChange={e => setDraft({ ...draft, command: e.target.value })}
                placeholder={'echo "$XHAOS_EVENT for agent $XHAOS_AGENT" >> hooks.log'} {...stylex.props(s.input, s.mono)} /></label>
            <span data-hook-approval-note {...stylex.props(s.muted)}>{draft.id && draft.command.trim() !== draft.saved.trim()
              ? 'You changed the command: the hook goes off when you save, and you approve the new command when you switch it on.'
              : 'A new command starts off. You approve it, seeing the exact text, when you switch the hook on. Scripts it names (bash x.sh, ./x.sh) are approved by their content too.'}</span>
          </>}
          {error && <p data-hook-error {...stylex.props(s.warn)}>{error}</p>}
          <div {...stylex.props(s.actions)}>
            <Button data-hook-cancel onClick={() => setDraft(null)}>Cancel</Button>
            <Button data-hook-save onClick={save}>{draft.id ? 'Save' : 'Add hook'}</Button>
          </div>
        </div>
      ) : (
        <div {...stylex.props(s.actions)}>
          <Button data-hook-add onClick={() => { setError(''); setDraft(blank(over.kinds)); }}>Add a hook…</Button>
        </div>
      )}

      <h4 {...stylex.props(s.head)}>Cache folders<Info text={CLEAN_HINT} /></h4>
      <p {...stylex.props(s.muted)}>The folders the “Clean build caches” action may remove. It is a hook action like any other, so it runs only where you add a hook for it.</p>
      <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Folders<Info text={`One per line, relative to a worktree. “target | Cargo.toml” cleans target only where a Cargo.toml sits beside it. Default: ${cachesText(over.defaultCaches).replace(/\n/g, ', ')}. Source folders and .git are refused.`} /></span>
        <textarea data-hooks-caches rows={5} value={caches} onChange={e => setCaches(e.target.value)} {...stylex.props(s.input, s.mono)} /></label>
      <div {...stylex.props(s.actions)}>
        {note && <span data-hooks-note {...stylex.props(s.note)}>{note}</span>}
        <Button data-hooks-caches-save onClick={saveCaches}>Save folders</Button>
      </div>

      <h4 {...stylex.props(s.head)}>Shared Rust target<Info text="Commands in the project build Rust into one folder (CARGO_TARGET_DIR, kept in the project’s cache outside every worktree) instead of one target/ per worktree. Worktrees reuse each other’s builds, and removing a worktree frees nothing because it holds no build. Applies to commands started afterwards." /></h4>
      {projects.length === 0 && <p {...stylex.props(s.muted)}>No projects.</p>}
      {projects.map(p => <Toggle key={p.id} name={`cargo-${p.id}`} label={p.name} on={!!p.sharedCargoTarget} onChange={on => share(p.id, on)} />)}

      <h4 {...stylex.props(s.head)}>Runs{log && log.bytesFreed > 0 && <span data-hooks-freed {...stylex.props(s.freed)}>{bytesText(log.bytesFreed)} freed</span>}</h4>
      {(!log || log.runs.length === 0) && <p data-hooks-no-runs {...stylex.props(s.muted)}>Nothing has run yet.</p>}
      {log?.runs.map(r => <RunLine key={r.id} run={r} kinds={over.kinds} />)}
    </div>
  );
}

function RunLine({ run, kinds }: { run: HookRun; kinds: HookKind[] }) {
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
      {run.message && <span {...stylex.props(s.message)}>{run.message}</span>}
    </div>
  );
}

const s = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 6, marginBottom: 12, fontSize: 11 },
  muted: { margin: 0, color: colors.textFaint, fontSize: 10.5, lineHeight: 1.5 },
  head: { margin: 0, marginTop: 10, fontSize: 11, fontWeight: 600, color: colors.textSub, display: 'flex', alignItems: 'center', gap: 6 },
  item: { display: 'flex', flexDirection: 'column', gap: 3, padding: 8, borderRadius: 4, backgroundColor: colors.sunken },
  code: { fontFamily: 'ui-monospace, monospace', fontSize: 10, color: colors.textMuted, whiteSpace: 'pre-wrap', wordBreak: 'break-all' },
  warn: { margin: 0, color: colors.warn, fontSize: 10.5 },
  form: { display: 'flex', flexDirection: 'column', gap: 6, padding: 8, borderRadius: 4, backgroundColor: colors.sunken, borderWidth: 1, borderStyle: 'solid', borderColor: colors.line },
  row: { display: 'grid', gridTemplateColumns: '90px 1fr', alignItems: 'center', gap: 8 },
  label: { color: colors.textFaint, fontSize: 10 },
  input: { minWidth: 0, backgroundColor: colors.input, color: colors.text, borderWidth: 0, borderRadius: 3, paddingBlock: 5, paddingInline: 7, fontSize: 11, fontFamily: 'inherit' },
  mono: { fontFamily: 'ui-monospace, monospace', resize: 'vertical' },
  confirm: { display: 'flex', flexDirection: 'column', gap: 6, padding: 8, borderRadius: 4, backgroundColor: colors.card, borderWidth: 1, borderStyle: 'solid', borderColor: colors.line },
  confirmHead: { color: colors.text, fontSize: 11, fontWeight: 600 },
  codeBox: { padding: 6, borderRadius: 3, backgroundColor: colors.sunken },
  actions: { display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 8 },
  note: { flexGrow: 1, minWidth: 0, color: colors.textMuted, fontSize: 10, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
  freed: { marginLeft: 'auto', color: colors.effectRead, fontSize: 10 },
  run: { display: 'flex', flexDirection: 'column', gap: 2, paddingBlock: 5, borderTopWidth: 1, borderTopStyle: 'solid', borderTopColor: colors.lineFaint },
  runHead: { display: 'flex', alignItems: 'baseline', gap: 6 },
  runName: { flexGrow: 1, minWidth: 0, color: colors.text, overflowWrap: 'anywhere' },
  status: { fontSize: 9.5, textTransform: 'uppercase', letterSpacing: 0.4 },
  ok: { color: colors.effectRead },
  bad: { color: colors.danger },
  skipped: { color: colors.textFaint },
  blocked: { color: colors.warn },
  time: { color: colors.textFaint, fontSize: 10, whiteSpace: 'nowrap' },
  message: { color: colors.textMuted, fontSize: 10.5, whiteSpace: 'pre-wrap', wordBreak: 'break-word', maxHeight: 90, overflow: 'auto' },
});
