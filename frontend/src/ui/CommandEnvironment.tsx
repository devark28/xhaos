// Settings → Command environment: NAME=value lines every shell command of an
// agent gets, for every project and, if you like, for one project on its own
// (package cmdenv). A standing setting, not a hook: nothing triggers it. The
// server checks the lines and names a refused variable in the save error.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { call } from './state/backend.ts';
import { errorText, useApp } from './state/store.ts';
import { linesOf, type CommandEnvironment as Lists } from '../hooks.ts';

const HINT = 'One NAME=value per line. $XHAOS_PROJECT_CACHE and the other $XHAOS_… names are filled in.';

// One list: its text, its own Save, and the save error under it.
function List({ id, label, saved, projectId, onSaved }: { id: string; label: string; saved: string; projectId: number; onSaved: (lists: Lists) => void }) {
  const ws = useApp(s => s.active);
  const [text, setText] = useState(saved), [error, setError] = useState(''), [note, setNote] = useState('');
  useEffect(() => { setText(saved); setError(''); setNote(''); }, [saved, projectId]);
  const save = async () => {
    setNote('');
    try {
      onSaved(await call<Lists>('cmdenv', 'SetCommandEnvironment', { workspaceId: ws, projectId, lines: text }));
      setError(''); setNote('Saved.');
    } catch (e) { setError(errorText(e)); }
  };
  return (
    <div {...stylex.props(s.list)}>
      <textarea data-env-lines={id} rows={Math.min(10, Math.max(4, text.split("\n").length + 1))} value={text} onChange={e => { setText(e.target.value); setNote(''); }} aria-label={label} spellCheck={false}
        placeholder={'CARGO_TARGET_DIR=$XHAOS_PROJECT_CACHE/cargo-target'} {...stylex.props(s.input, s.mono)} />
      {error && <p data-env-error {...stylex.props(s.warn)}>{error}</p>}
      <div {...stylex.props(s.actions)}>
        {note && <span data-env-note {...stylex.props(s.note)}>{note}</span>}
        <Button data-env-save={id} disabled={text.trim() === saved.trim()} onClick={() => void save()}>Save</Button>
      </div>
    </div>
  );
}

export function CommandEnvironment() {
  const ws = useApp(s => s.active), projects = useApp(s => s.projects);
  const [lists, setLists] = useState<Lists | null>(null), [note, setNote] = useState(''), [project, setProject] = useState(0);
  useEffect(() => {
    setLists(null);
    void call<Lists>('cmdenv', 'CommandEnvironment', ws).then(setLists, e => setNote(errorText(e)));
  }, [ws]);
  if (!lists) return <p {...stylex.props(s.muted)}>{note || 'Loading…'}</p>;
  const chosen = projects.some(p => p.id === project) ? project : projects[0]?.id ?? 0;
  const has = (id: number) => linesOf(lists, id).trim() !== '';
  return (
    <div data-command-environment {...stylex.props(s.root)}>
      <p {...stylex.props(s.muted)}>{HINT}</p>
      <span {...stylex.props(s.label)}>Every project</span>
      <List id="every" label="Variables for every project, one NAME=value per line" saved={lists.every} projectId={0} onSaved={setLists} />
      {chosen !== 0 && <>
        <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>One project</span>
          <select data-env-project value={chosen} onChange={e => setProject(Number(e.target.value))} aria-label="Project" {...stylex.props(s.input)}>
            {projects.map(p => <option key={p.id} value={p.id}>{p.name}{has(p.id) ? ' •' : ''}</option>)}
          </select></label>
        <List id="project" label="Variables for this project only, one NAME=value per line" saved={linesOf(lists, chosen)} projectId={chosen} onSaved={setLists} />
      </>}
    </div>
  );
}

const s = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 6, marginBottom: 12, fontSize: 11 },
  muted: { margin: 0, color: colors.textFaint, fontSize: 10.5, lineHeight: 1.5 },
  list: { display: 'flex', flexDirection: 'column', gap: 6 },
  row: { display: 'grid', gridTemplateColumns: '90px 1fr', alignItems: 'center', gap: 8, marginTop: 6 },
  label: { color: colors.textFaint, fontSize: 10 },
  input: { minWidth: 0, backgroundColor: colors.input, color: colors.text, borderWidth: 0, borderRadius: 3, paddingBlock: 5, paddingInline: 7, fontSize: 11, fontFamily: 'inherit' },
  mono: { fontFamily: 'ui-monospace, monospace', resize: 'vertical' },
  warn: { margin: 0, color: colors.warn, fontSize: 10.5, overflowWrap: 'anywhere' },
  actions: { display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 8 },
  note: { flexGrow: 1, minWidth: 0, color: colors.textMuted, fontSize: 10 },
});
