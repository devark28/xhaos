// The New agent form: the way to start an agent in a project by hand, now that
// the composer's text box talks to the supervisor. It sits above the agents
// (Escape or Cancel closes it) and makes the same top-level agent the composer
// used to: a project, a model, a task. /new <task> in the chat still does it too.
import { useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors, fonts } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { useApp } from './state/store.ts';
import { modelOptions, currentChoice } from './state/composer.ts';
import { closeNewAgent, startAgent } from './state/supervisor.ts';

export function NewAgentForm() {
  const open = useApp(s => s.newAgentOpen);
  const projects = useApp(s => s.projects);
  const attached = useApp(s => s.attachedProject);
  const backend = useApp(s => s.backendVersion !== null);
  useApp(s => s.providers); // the model choices follow the providers
  const [project, setProject] = useState(0);
  const [model, setModel] = useState('');
  const [busy, setBusy] = useState(false);
  const task = useRef<HTMLTextAreaElement>(null);
  const options = modelOptions();
  const chosen = options.some(o => o.id === model) ? model : currentChoice()?.id || '';
  const where = projects.some(p => p.id === project) ? project : attached || projects[0]?.id || 0;
  useEffect(() => { if (open) task.current?.focus({ preventScroll: true }); }, [open]);
  if (!open) return null;
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    const made = await startAgent(task.current!.value, where, chosen);
    setBusy(false);
    if (made) task.current!.value = '';
  };
  const onKey = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key === 'Escape') { event.preventDefault(); closeNewAgent(); }
    if (event.key === 'Enter' && (event.ctrlKey || event.metaKey)) { event.preventDefault(); void submit(event); }
  };
  return (
    <form id="new-agent-form" aria-label="New agent" onSubmit={submit} onKeyDown={onKey} inert={busy || undefined} {...stylex.props(f.root)}>
      <textarea ref={task} name="task" rows={3} aria-label="Task for the new agent" placeholder="Describe the task. Ctrl+Enter starts it." {...stylex.props(f.task)} />
      <div {...stylex.props(f.row)}>
        <label {...stylex.props(f.label)}>Project
          <select name="project" aria-label="Project the agent works in" value={where} onChange={event => setProject(Number(event.target.value))} {...stylex.props(f.select)}>
            {projects.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
            {!projects.length && <option value={0}>No project yet (Files tab)</option>}
          </select>
        </label>
        <label {...stylex.props(f.label)}>Model
          <select name="profile" id="model-pick" aria-label="Model for the new agent" value={chosen} onChange={event => setModel(event.target.value)} {...stylex.props(f.select)}>
            {options.length ? options.map(o => <option key={o.id} value={o.id}>{o.label}</option>) : <option value="">No model provider</option>}
          </select>
        </label>
        <span {...stylex.props(f.grow)} />
        <Button id="cancel-new-agent" onClick={closeNewAgent} sx={f.action}>Cancel</Button>
        <Button variant="send" type="submit" id="start-agent" disabled={!backend || !options.length} sx={f.action}>Start agent</Button>
      </div>
    </form>
  );
}

const f = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 8, marginInline: 16, marginBottom: 10, padding: 10, flexShrink: 0, borderWidth: 1, borderStyle: 'solid', borderColor: colors.brandLine, borderRadius: 4, backgroundColor: colors.card },
  task: { width: '100%', boxSizing: 'border-box', resize: 'vertical', minHeight: 54, padding: 8, borderWidth: 1, borderStyle: 'solid', borderColor: colors.line, borderRadius: 3, backgroundColor: colors.input, color: colors.text, fontFamily: fonts.mono, fontSize: 11, lineHeight: 1.6 },
  row: { display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 8 },
  label: { display: 'flex', alignItems: 'center', gap: 6, minWidth: 0, fontSize: 10, color: colors.textFaint },
  select: { minWidth: 0, maxWidth: 200, fontSize: 10, color: colors.textSub, backgroundColor: colors.input, borderWidth: 1, borderStyle: 'solid', borderColor: colors.line, borderRadius: 3, paddingBlock: 4, paddingInline: 4 },
  grow: { flexGrow: 1 },
  // Buttons keep their text on one line and their width; the row wraps instead.
  action: { flexShrink: 0, whiteSpace: 'nowrap' },
});
