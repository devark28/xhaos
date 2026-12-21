// Settings → Hooks: what Xhaos does by itself when something happens (an
// agent is terminated, has been idle a day...). A hook is "on this event,
// run this action"; the action is a command (approved by you when you turn
// its switch on, then run in the sandbox as the agent could), the built-in
// cleaner of build caches in the worktrees the agent created, a note to you
// (Notify me, with an optional webhook), a new agent (Start an agent), or a
// move of agents to another model (Switch model). Every event can take every action. Below the list: the log of runs (RunLog.tsx). The
// cleaner's folders and size limit are Settings → Build caches; environment
// variables for the agent's commands are Settings → Command environment.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button, Info } from './kit.tsx';
import { Toggle } from './AppearanceSettings.tsx';
import { call } from './state/backend.ts';
import { openPanel } from './state/panels.ts';
import { toast, errorText, useApp } from './state/store.ts';
import { RunLog } from './RunLog.tsx';
import { modelOptions } from './state/composer.ts';
import { allowNotifications, notificationState } from './state/notify.ts';
import { ACTION_LABEL, ACTIONS, TARGET_LABEL, WHO_LABEL, modelKey, parseAfter, splitModelKey, webhookHost, when, type Hook, type HookAction, type HookKind, type HookOptions, type HookOverview, type MessageTarget, type SwitchWho } from '../hooks.ts';

const HINT = 'A hook runs by itself when its event happens. A command hook is off until you switch it on and approve the exact command shown, and the scripts it names (bash x.sh, ./x.sh, python3 x.py) are approved by their content: if one changes, the hook does not run and switches itself off until you approve it again. Editing the command turns it off too. It runs inside the sandbox, in the agent’s project, with the agent’s own access (a read-only agent’s hook cannot write) and no secrets. What happened reaches it only as environment variables (XHAOS_AGENT, XHAOS_WORKTREES, XHAOS_EVENT…), never inside the command text.';
const SANDBOX_NOTE = 'It runs by itself when the event happens, inside the sandbox, in the agent’s project, with the agent’s own access (a read-only agent’s hook cannot write) and no secrets. What happened reaches it only as environment variables. Editing the command, or a script it names, turns the hook off and asks again.';
const CLEAN_HINT = 'Removes build caches (the folders listed in Settings → Build caches: git-ignored, at most 4 levels below a worktree’s root) from the git worktrees the agent created with git worktree add, and only those. It never touches source, tracked files, anything uncommitted, other worktrees, or the project’s own folder.';

// The one-line help of each new action; $XHAOS_… are the names a command gets too.
const TEMPLATE = 'Names like $XHAOS_EVENT and $XHAOS_AGENT_TITLE work in the text.';
const NOTIFY_HINT = 'A note on this page (and the browser, if allowed); a webhook gets it as JSON.';
const START_HINT = 'Starts an agent like one you start yourself; it cannot start another from this hook.';
const MESSAGE_HINT = 'Wakes the agent like a message from you, shown as from the hook; chains are cut three deep.';
const SWITCH_HINT = 'Moves agents to another model; “back where they were” undoes what a hook moved.';

interface Draft {
  id: number; name: string; event: string; after: string; projectId: number; action: HookAction; command: string; enabled: boolean; saved: string;
  message: string; webhookUrl: string; task: string; targetProject: number; model: string; who: SwitchWho; target: MessageTarget; targetAgent: string;
}
const blank = (kinds: HookKind[]): Draft => ({
  id: 0, name: '', event: kinds[0]?.kind ?? 'agent.terminated', after: '24h', projectId: 0, action: 'clean_caches', command: '', enabled: true, saved: '',
  message: '', webhookUrl: '', task: '', targetProject: 0, model: '', who: 'event_agent', target: 'event_agent', targetAgent: '',
});
// optionsOf is what the draft sends for its action (the server drops the rest).
const optionsOf = (d: Draft): HookOptions => {
  const m = splitModelKey(d.model);
  if (d.action === 'notify') return { message: d.message, webhookUrl: d.webhookUrl };
  if (d.action === 'message_agent') return { message: d.message, target: d.target, ...(d.target === 'agent' ? { targetAgent: Number(d.targetAgent) } : {}) };
  if (d.action === 'start_agent') return { task: d.task, projectId: d.targetProject, ...m };
  if (d.action === 'switch_model') return d.who === 'move_back' ? { who: d.who } : { who: d.who, ...m };
  return {};
};
// summary is the one line a listed hook shows of what it does.
const summary = (h: Hook, projects: { id: number; name: string }[]): string => {
  const o = h.options ?? {};
  if (h.action === 'notify') return `${o.message || 'The event and the agent'}${o.webhookUrl ? ` · webhook: ${webhookHost(o.webhookUrl)}` : ''}`;
  if (h.action === 'message_agent') return `To ${o.target === 'agent' ? `agent #${o.targetAgent}` : TARGET_LABEL[o.target ?? 'event_agent'].toLowerCase()}: ${o.message}`;
  if (h.action === 'start_agent') return `${o.provider} ${o.model} in ${o.projectId ? projects.find(p => p.id === o.projectId)?.name ?? `project ${o.projectId}` : 'the event’s project'}: ${o.task}`;
  if (h.action === 'switch_model') return o.who === 'move_back' ? WHO_LABEL.move_back : `${WHO_LABEL[o.who ?? 'event_agent']} → ${o.provider} ${o.model}`;
  return '';
};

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

  const edit = (h: Hook) => { setError(''); setDraft({ id: h.id, name: h.name, event: h.event, after: h.afterSecs ? `${Math.round(h.afterSecs / 60)}m` : '24h', projectId: h.projectId, action: h.action, command: h.command ?? '', enabled: h.enabled, saved: h.command ?? '',
    message: h.options?.message ?? '', webhookUrl: h.options?.webhookUrl ?? '', task: h.options?.task ?? '', targetProject: h.options?.projectId ?? 0,
    model: modelKey(h.options?.provider, h.options?.model), who: h.options?.who ?? 'event_agent', target: h.options?.target ?? 'event_agent', targetAgent: h.options?.targetAgent ? String(h.options.targetAgent) : '' }); };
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
    if (draft.action === 'message_agent' && !draft.message.trim()) { setError('Write the message the agent gets.'); return; }
    if (draft.action === 'message_agent' && draft.target === 'agent' && !(Number(draft.targetAgent) > 0)) { setError('Give the number of the agent to message.'); return; }
    if (draft.action === 'start_agent' && !draft.task.trim()) { setError('Write the task the new agent is given.'); return; }
    if ((draft.action === 'start_agent' || (draft.action === 'switch_model' && draft.who !== 'move_back')) && !draft.model) { setError('Choose a model.'); return; }
    const name = draft.name.trim() || `${ACTION_LABEL[draft.action]}: ${when({ event: draft.event, afterSecs }, over.kinds).toLowerCase()}`;
    const saved = await act('save the hook', () => call<Hook>('hook', 'Save', {
      workspaceId: ws, id: draft.id, projectId: draft.projectId, name, event: draft.event, afterSecs, action: draft.action,
      command: draft.action === 'command' ? draft.command : '', options: optionsOf(draft), enabled: draft.enabled,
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
          {(h.action === 'notify' || h.action === 'start_agent' || h.action === 'switch_model' || h.action === 'message_agent') && <span data-hook-summary {...stylex.props(s.muted)}>{summary(h, projects)}</span>}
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
          <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Action{(draft.action === 'clean_caches') && <Info text={CLEAN_HINT} />}</span>
            <select data-hook-action value={draft.action} onChange={e => setDraft({ ...draft, action: e.target.value as HookAction })} {...stylex.props(s.input)}>
              {ACTIONS.map(a => <option key={a} value={a}>{ACTION_LABEL[a]}</option>)}
            </select></label>
          {draft.action === 'clean_caches' && <span data-hook-caches-link {...stylex.props(s.muted)}>Removes only git-ignored cache folders, up to 4 levels below the worktree. Folders and size limit: <button type="button" data-open-build-caches onClick={() => openPanel('settings', { section: 'build-caches' })} {...stylex.props(s.link)}>Settings → Build caches</button>.</span>}
          {draft.action === 'command' && <>
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Command</span>
              <textarea data-hook-command rows={3} value={draft.command} onChange={e => setDraft({ ...draft, command: e.target.value })}
                placeholder={'echo "$XHAOS_EVENT for agent $XHAOS_AGENT" >> hooks.log'} {...stylex.props(s.input, s.mono)} /></label>
            <span data-hook-approval-note {...stylex.props(s.muted)}>{draft.id && draft.command.trim() !== draft.saved.trim()
              ? 'You changed the command: the hook goes off when you save, and you approve the new command when you switch it on.'
              : 'A new command starts off. You approve it, seeing the exact text, when you switch the hook on. Scripts it names (bash x.sh, ./x.sh) are approved by their content too.'}</span>
          </>}
          {draft.action === 'notify' && <>
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Message</span>
              <input data-hook-message value={draft.message} onChange={e => setDraft({ ...draft, message: e.target.value })} placeholder="$XHAOS_EVENT: $XHAOS_AGENT_TITLE" {...stylex.props(s.input)} /></label>
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Webhook</span>
              <input data-hook-webhook value={draft.webhookUrl} onChange={e => setDraft({ ...draft, webhookUrl: e.target.value })} placeholder="https://… (optional)" {...stylex.props(s.input)} /></label>
            <span data-hook-notify-hint {...stylex.props(s.muted)}>{NOTIFY_HINT} {TEMPLATE}</span>
            {notificationState() === 'default' && <span {...stylex.props(s.muted)}>Browser notifications are not allowed yet. <button type="button" data-allow-notifications onClick={() => { void allowNotifications().then(() => setDraft({ ...draft })); }} {...stylex.props(s.link)}>Allow</button></span>}
          </>}
          {draft.action === 'start_agent' && <>
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Project</span>
              <select data-hook-target-project value={draft.targetProject} onChange={e => setDraft({ ...draft, targetProject: Number(e.target.value) })} {...stylex.props(s.input)}>
                <option value={0}>The event’s project</option>
                {projects.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
              </select></label>
            <ModelRow draft={draft} setDraft={setDraft} />
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Task</span>
              <textarea data-hook-task rows={3} value={draft.task} onChange={e => setDraft({ ...draft, task: e.target.value })}
                placeholder="Look into why $XHAOS_AGENT_TITLE stopped" {...stylex.props(s.input)} /></label>
            <span data-hook-start-hint {...stylex.props(s.muted)}>{START_HINT} {TEMPLATE}</span>
          </>}
          {draft.action === 'message_agent' && <>
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Agent</span>
              <select data-hook-target value={draft.target} onChange={e => setDraft({ ...draft, target: e.target.value as MessageTarget })} {...stylex.props(s.input)}>
                {(Object.keys(TARGET_LABEL) as MessageTarget[]).map(t => <option key={t} value={t}>{TARGET_LABEL[t]}</option>)}
              </select></label>
            {draft.target === 'agent' && <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Number</span>
              <input data-hook-target-agent inputMode="numeric" value={draft.targetAgent} onChange={e => setDraft({ ...draft, targetAgent: e.target.value.replace(/\D/g, '') })} placeholder="12" {...stylex.props(s.input)} /></label>}
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Message</span>
              <textarea data-hook-agent-message rows={3} value={draft.message} onChange={e => setDraft({ ...draft, message: e.target.value })}
                placeholder="Agent $XHAOS_AGENT stopped: check on it" {...stylex.props(s.input)} /></label>
            <span data-hook-message-hint {...stylex.props(s.muted)}>{MESSAGE_HINT} {TEMPLATE}</span>
          </>}
          {draft.action === 'switch_model' && <>
            <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Which</span>
              <select data-hook-who value={draft.who} onChange={e => setDraft({ ...draft, who: e.target.value as SwitchWho })} {...stylex.props(s.input)}>
                {(Object.keys(WHO_LABEL) as SwitchWho[]).map(w => <option key={w} value={w}>{WHO_LABEL[w]}</option>)}
              </select></label>
            {draft.who !== 'move_back' && <ModelRow draft={draft} setDraft={setDraft} />}
            <span data-hook-switch-hint {...stylex.props(s.muted)}>{SWITCH_HINT}</span>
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

function ModelRow({ draft, setDraft }: { draft: Draft; setDraft: (d: Draft) => void }) {
  const choices = modelOptions();
  const known = choices.some(c => modelKey(c.provider, c.model) === draft.model);
  return (
    <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Model</span>
      <select data-hook-model value={draft.model} onChange={e => setDraft({ ...draft, model: e.target.value })} {...stylex.props(s.input)}>
        <option value="">Choose a model…</option>
        {draft.model && !known && <option value={draft.model}>{draft.model.replace('|', ' ')}</option>}
        {choices.map(c => <option key={c.id} value={modelKey(c.provider, c.model)}>{c.label}</option>)}
      </select></label>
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
