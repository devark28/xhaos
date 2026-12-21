// Settings → Hooks: what Xhaos does by itself when something happens (an
// agent is terminated, has been idle a day...). A hook is "on this event,
// run this action"; the action is a command (approved by you when you turn
// its switch on, then run in the sandbox as the agent could), the built-in
// cleaner of build caches in the worktrees the agent created, or a list of
// environment variables added to the agent's commands (runs nothing, so no
// approval). Below the list: the log of runs (RunLog.tsx). The cleaner's
// folders and size limit are Settings → Build caches.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button, Info } from './kit.tsx';
import { Toggle } from './AppearanceSettings.tsx';
import { call } from './state/backend.ts';
import { openPanel } from './state/panels.ts';
import { toast, errorText, useApp } from './state/store.ts';
import { RunLog } from './RunLog.tsx';
import { ACTION_LABEL, COMMAND_STARTING, envText, kindsFor, parseAfter, parseEnv, when, type Hook, type HookAction, type HookKind, type HookOverview } from '../hooks.ts';

const HINT = 'A hook runs by itself when its event happens. A command hook is off until you switch it on and approve the exact command shown, and the scripts it names (bash x.sh, ./x.sh, python3 x.py) are approved by their content: if one changes, the hook does not run and switches itself off until you approve it again. Editing the command turns it off too. It runs inside the sandbox, in the agent’s project, with the agent’s own access (a read-only agent’s hook cannot write) and no secrets. What happened reaches it only as environment variables (XHAOS_AGENT, XHAOS_WORKTREES, XHAOS_EVENT…), never inside the command text.';
const SANDBOX_NOTE = 'It runs by itself when the event happens, inside the sandbox, in the agent’s project, with the agent’s own access (a read-only agent’s hook cannot write) and no secrets. What happened reaches it only as environment variables. Editing the command, or a script it names, turns the hook off and asks again.';
const ENV_HINT = 'Adds environment variables to every command the agent runs in the project (every project, or the one you pick), as the command starts, so even its very first command has them. It runs nothing, so it needs no approval. A value may use the names listed below ($XHAOS_PROJECT_CACHE…); Xhaos fills them in itself, and any other $name stays as typed. A command that sets the variable itself keeps its own value. If two hooks set the same variable, the one saved later wins. Some names are refused because they would weaken the sandbox or the secrets: the list is below the field. Commands that hold secrets run in a sealed environment and do not get these variables.';
const CLEAN_HINT = 'Removes build caches (the folders listed in Settings → Build caches: git-ignored, at most 4 levels below a worktree’s root) from the git worktrees the agent created with git worktree add, and only those. It never touches source, tracked files, anything uncommitted, other worktrees, or the project’s own folder.';

interface Draft { id: number; name: string; event: string; after: string; projectId: number; action: HookAction; command: string; env: string; enabled: boolean; saved: string }
const blank = (kinds: HookKind[]): Draft => ({ id: 0, name: '', event: kinds[0]?.kind ?? 'agent.terminated', after: '24h', projectId: 0, action: 'clean_caches', command: '', env: '', enabled: true, saved: '' });

export function HooksSettings() {
  const ws = useApp(s => s.active), projects = useApp(s => s.projects);
  const [over, setOver] = useState<HookOverview | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null), [error, setError] = useState(''), [confirming, setConfirming] = useState(0);
  const [note, setNote] = useState('');

  const load = async () => {
    try { setOver(await call<HookOverview>('hook', 'Hooks', ws)); } catch (e) { setNote(errorText(e)); }
  };
  useEffect(() => { void load(); }, [ws]);

  if (!over) return <p {...stylex.props(s.muted)}>{note || 'Loading…'}</p>;
  const scope = (id: number) => (id ? projects.find(p => p.id === id)?.name ?? `project ${id}` : 'every project');
  const act = async <T,>(what: string, run: () => Promise<T>) => {
    try { const out = await run(); await load(); return out; } catch (e) { toast(`Could not ${what}: ${errorText(e)}`); return null; }
  };

  const edit = (h: Hook) => { setError(''); setDraft({ id: h.id, name: h.name, event: h.event, after: h.afterSecs ? `${Math.round(h.afterSecs / 60)}m` : '24h', projectId: h.projectId, action: h.action, command: h.command ?? '', env: envText(h.env ?? []), enabled: h.enabled, saved: h.command ?? '' }); };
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
    let env: { name: string; value: string }[] = [];
    if (draft.action === 'set_env') {
      const r = parseEnv(draft.env);
      if ('error' in r) { setError(r.error); return; }
      if (!r.list.length) { setError('Write at least one NAME=value, like MY_CACHE_DIR=$XHAOS_PROJECT_CACHE/mine.'); return; }
      env = r.list;
    }
    const name = draft.name.trim() || (draft.action === 'set_env'
      ? `${ACTION_LABEL.set_env}: ${env.map(v => v.name).join(', ')}`
      : `${ACTION_LABEL[draft.action]}: ${when({ event: draft.event, afterSecs }, over.kinds).toLowerCase()}`);
    const saved = await act('save the hook', () => call<Hook>('hook', 'Save', {
      workspaceId: ws, id: draft.id, projectId: draft.projectId, name, event: draft.action === 'set_env' ? COMMAND_STARTING : draft.event, afterSecs, action: draft.action,
      command: draft.action === 'command' ? draft.command : '', env, enabled: draft.enabled,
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
  const draftKind = draft ? over.kinds.find(k => k.kind === draft.event) : undefined;
  return (
    <div data-hooks-settings {...stylex.props(s.root)}>
      <p {...stylex.props(s.muted)}>Do something when an agent’s life changes. <Info text={HINT} /></p>

      {over.hooks.length === 0 && <p data-hooks-empty {...stylex.props(s.muted)}>No hooks yet: nothing runs by itself until you add one with “Add a hook…”. To keep build output from filling the disk, add one with the action “Clean build caches”, for example when an agent is terminated.</p>}
      {over.hooks.map(h => (
        <div key={h.id} data-hook={h.id} {...stylex.props(s.item)}>
          <Toggle name={`hook-${h.id}`} label={h.name} on={h.enabled} onChange={on => switchOf(h, on)} />
          <span {...stylex.props(s.muted)}>
            {ACTION_LABEL[h.action]} · when: {when(h, over.kinds).toLowerCase()} · in {scope(h.projectId)}
          </span>
          {h.action === 'command' && <code {...stylex.props(s.code)}>{h.command}</code>}
          {h.action === 'set_env' && <code data-hook-env {...stylex.props(s.code)}>{envText(h.env ?? [])}</code>}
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
              {kindsFor(draft.action, over.kinds).map(k => <option key={k.kind} value={k.kind}>{k.label}</option>)}
            </select></label>
          {draftKind?.delay && <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Idle for<Info text="How long a completed agent must rest, with no new message, before the hook runs: 90m, 24h, 2d. Any new activity starts the count again." /></span>
            <input data-hook-after value={draft.after} onChange={e => setDraft({ ...draft, after: e.target.value })} placeholder="24h" {...stylex.props(s.input)} /></label>}
          <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>In</span>
            <select data-hook-project value={draft.projectId} onChange={e => setDraft({ ...draft, projectId: Number(e.target.value) })} {...stylex.props(s.input)}>
              <option value={0}>Every project</option>
              {projects.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
            </select></label>
          <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Action<Info text={draft.action === 'set_env' ? ENV_HINT : CLEAN_HINT} /></span>
            <select data-hook-action value={draft.action} onChange={e => { const action = e.target.value as HookAction; setDraft({ ...draft, action, event: kindsFor(action, over.kinds).some(k => k.kind === draft.event) ? draft.event : kindsFor(action, over.kinds)[0]?.kind ?? draft.event }); }} {...stylex.props(s.input)}>
              <option value="clean_caches">{ACTION_LABEL.clean_caches}</option>
              <option value="command">{ACTION_LABEL.command}</option>
              <option value="set_env">{ACTION_LABEL.set_env}</option>
            </select></label>
          {draft.action === 'clean_caches' && <span data-hook-caches-link {...stylex.props(s.muted)}>Removes only git-ignored cache folders, up to 4 levels below the worktree. Folders and size limit: <button type="button" data-open-build-caches onClick={() => openPanel('settings', { section: 'build-caches' })} {...stylex.props(s.link)}>Settings → Build caches</button>.</span>}
          {draft.action === 'set_env' && <>
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Variables<Info text={ENV_HINT} /></span>
              <textarea data-hook-env-input rows={4} value={draft.env} onChange={e => setDraft({ ...draft, env: e.target.value })} aria-label="Environment variables, one NAME=value per line" spellCheck={false}
                placeholder={'MY_CACHE_DIR=$XHAOS_PROJECT_CACHE/mine'} {...stylex.props(s.input, s.mono)} /></label>
            <span data-hook-env-names {...stylex.props(s.muted)}>One NAME=value per line. In a value, Xhaos fills in: {over.variables.map(v => `$${v.name} (${v.meaning})`).join('; ')}. Anything else with a $ stays as typed. It runs nothing and needs no approval; it applies as each command starts, and a command that sets the variable itself keeps its own value. With two hooks setting the same variable, the one saved later wins. Commands that hold secrets do not get these.</span>
            <span data-hook-env-refused {...stylex.props(s.muted)}>Refused, because they would weaken the sandbox or the secrets: {over.refusedEnv.join(', ')}.</span>
          </>}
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

      <h4 {...stylex.props(s.head)}>Runs</h4>
      <RunLog kinds={over.kinds} />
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
  link: { padding: 0, borderWidth: 0, backgroundColor: 'transparent', color: colors.textSub, textDecorationLine: 'underline', cursor: 'pointer', fontFamily: 'inherit', fontSize: 'inherit' },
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
