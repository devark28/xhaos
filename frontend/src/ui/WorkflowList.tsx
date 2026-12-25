// The Workflows panel (right side): the workflows, each with a ⋯ menu, and the
// latest runs. The page for the open one (canvas, text, runs) is in the main
// panel (Workflows.tsx), which needs the room. On a server these are its workflows; without one, the prototype's fixtures.
import { useMemo, useState, type FormEvent } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { ConfirmDialog } from './Confirm.tsx';
import { Shell } from './Panels.tsx';
import { Dot, allRuns, runsOf, statusWord, when } from './WorkflowBits.tsx';
import { toast } from './state/store.ts';
import { showWorkflowPage } from './state/panels.ts';
import { parseWorkflow } from '../workflows/model.ts';
import { isOn, useWorkflows, type Tab } from '../workflows/store.ts';
import { useWorkflowsLive } from './WorkflowsLive.ts';

const closeMenu = (event: { currentTarget: HTMLElement }) => { const m = event.currentTarget.closest('details'); if (m) m.open = false; };

function download(name: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: 'application/yaml' }));
  const a = document.createElement('a');
  a.href = url; a.download = name; a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export default function WorkflowsPanel() {
  const { order, draft, selected, open, openRun, create } = useWorkflows();
  useWorkflowsLive();
  return (
    <Shell title="Workflows" action={<Button id="new-workflow" onClick={() => { create(); showWorkflowPage(); }}>New workflow</Button>}>
      <List order={order} draft={draft} selected={selected} open={id => { open(id); showWorkflowPage(); }} />
      <h3 {...stylex.props(s.h3)}>Recent runs</h3>
      <ul data-recent-runs {...stylex.props(s.ul)}>
        {allRuns().filter(r => order.includes(r.workflow)).slice(0, 6).map(({ run, workflow }) => (
          <li key={run.id}>
            <button type="button" data-recent-run={run.id} onClick={() => { openRun(workflow, run.id); showWorkflowPage(); }} {...stylex.props(s.run)}>
              <span {...stylex.props(s.line)}><Dot status={run.status} /><span {...stylex.props(s.runName)}>{parseWorkflow(draft[workflow] ?? '').workflow?.name ?? workflow}</span></span>
              <span {...stylex.props(s.meta)}>{run.id} · {when(run.startedAt)} · {statusWord[run.status]}</span>
            </button>
          </li>
        ))}
      </ul>
    </Shell>
  );
}

function List({ order, draft, selected, open }: { order: string[]; draft: Record<string, string>; selected: string | null; open(id: string, tab?: Tab): void }) {
  const names = useMemo(() => Object.fromEntries(order.map(id => [id, parseWorkflow(draft[id]).workflow])), [order, draft]);
  const [renaming, setRenaming] = useState<string | null>(null);
  const [name, setName] = useState('');
  const [deleting, setDeleting] = useState<string | null>(null);
  const { setEnabled, rename, duplicate, remove, openRun } = useWorkflows.getState();
  const live = useWorkflows(w => w.live), switched = useWorkflows(w => w.on);
  useWorkflows(w => w.runs);
  const isOnNow = (id: string, w: { enabled: boolean }) => isOn({ live, on: switched }, id, w.enabled);
  const asked = deleting && order.includes(deleting) ? deleting : null;
  if (!order.length) return <p {...stylex.props(s.muted)}>No workflows yet. New workflow makes one you can change.</p>;
  const save = (id: string, event: FormEvent) => { event.preventDefault(); setRenaming(null); if (name.trim()) rename(id, name); else toast('A workflow needs a name.'); };
  return (
    <>
      <ul data-workflow-list aria-label="Workflows" {...stylex.props(s.ul, s.rows)}>
        {order.map(id => {
          const w = names[id];
          const runs = runsOf(id);
          const running = runs.filter(r => r.status === 'running' || r.status === 'waiting').length;
          const latest = runs[0];
          const on = selected === id;
          return (
            <li key={id} data-workflow-item={id} aria-current={on || undefined} {...stylex.props(s.row, on && s.rowOn)}>
              {renaming === id ? (
                <form onSubmit={e => save(id, e)} {...stylex.props(s.line)}>
                  <input aria-label="Workflow name" autoFocus value={name} onChange={e => setName(e.target.value)} onKeyDown={e => { if (e.key === 'Escape') setRenaming(null); }} {...stylex.props(s.input)} />
                  <Button type="submit" data-save-workflow={id}>Save</Button>
                  <Button onClick={() => setRenaming(null)}>Cancel</Button>
                </form>
              ) : (
                <div {...stylex.props(s.line)}>
                  {latest && <Dot status={running ? 'waiting' : latest.status} />}
                  <button type="button" data-open-workflow={id} onClick={() => open(id)} title="Open" {...stylex.props(s.name)}>{w?.name ?? id}</button>
                  {w && !isOnNow(id, w) && <span {...stylex.props(s.tag)}>off</span>}
                  <details data-agent-menu={`workflow-${id}`} {...stylex.props(s.menu)}>
                    <summary aria-label={`Actions for ${w?.name ?? id}`} title="Workflow actions" data-workflow-menu={id} {...stylex.props(s.summary)}>
                      <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="1.7" /><circle cx="12" cy="12" r="1.7" /><circle cx="19" cy="12" r="1.7" /></svg>
                    </summary>
                    <div {...stylex.props(s.items)}>
                      {w && <Button variant="menu" data-menu-toggle={id} onClick={e => { closeMenu(e); setEnabled(id, !isOnNow(id, w)); if (!live) toast(isOnNow(id, w) ? `${w.name} is off. It starts no new runs.` : `${w.name} is on.`); }}>{isOnNow(id, w) ? 'Disable' : 'Enable'}</Button>}
                      <Button variant="menu" data-menu-open={id} onClick={e => { closeMenu(e); open(id); }}>Open</Button>
                      <Button variant="menu" data-menu-text={id} onClick={e => { closeMenu(e); open(id, 'text'); showWorkflowPage(); }}>Edit as text</Button>
                      <Button variant="menu" data-menu-runs={id} onClick={e => { closeMenu(e); openRun(id, null); showWorkflowPage(); }}>View runs{runs.length ? ` (${runs.length})` : ''}</Button>
                      <div role="separator" {...stylex.props(s.divider)} />
                      <Button variant="menu" data-menu-rename={id} onClick={e => { closeMenu(e); setName(w?.name ?? id); setRenaming(id); }}>Rename</Button>
                      <Button variant="menu" data-menu-duplicate={id} onClick={e => { closeMenu(e); duplicate(id); showWorkflowPage(); toast('Copied. The copy is off until you switch it on.'); }}>Duplicate</Button>
                      <div role="separator" {...stylex.props(s.divider)} />
                      <Button variant="menu" data-menu-copy={id} onClick={e => { closeMenu(e); void navigator.clipboard?.writeText(draft[id]).then(() => toast('YAML copied.'), () => toast('Could not copy. Export the file instead.')); }}>Copy YAML</Button>
                      <Button variant="menu" data-menu-export={id} onClick={e => { closeMenu(e); download(`${id}.yaml`, draft[id]); }}>Export YAML</Button>
                      <div role="separator" {...stylex.props(s.divider)} />
                      <Button variant="menu" data-menu-delete={id} onClick={e => { closeMenu(e); setDeleting(id); }}>Delete…</Button>
                    </div>
                  </details>
                </div>
              )}
              <span {...stylex.props(s.meta)}>{runs.length} {runs.length === 1 ? 'run' : 'runs'}{running ? ` · ${running} active` : ''}</span>
            </li>
          );
        })}
      </ul>
      <ConfirmDialog open={asked !== null} title="Delete workflow" action="Delete" focusCancel
        text={asked ? `Delete “${names[asked]?.name ?? asked}”? Its text and run history are removed${runsOf(asked).some(r => r.status === 'running' || r.status === 'waiting') ? ', and its active runs stop' : ''}. This cannot be undone.` : ''}
        onConfirm={() => { if (asked) { remove(asked); toast('Workflow deleted.'); } setDeleting(null); }} onCancel={() => setDeleting(null)} />
    </>
  );
}

const s = stylex.create({
  ul: { listStyle: 'none', margin: 0, padding: 0, display: 'flex', flexDirection: 'column', gap: 2 },
  rows: { gap: 6 },
  muted: { color: colors.textFaint, fontSize: 12, margin: 0 },
  h3: { margin: 0, marginTop: 14, marginBottom: 4, fontSize: 10, fontWeight: 500, color: colors.textFaint, textTransform: 'uppercase', letterSpacing: '0.06em' },
  row: { display: 'flex', flexDirection: 'column', gap: 2, paddingBlock: 6, paddingInline: 8, borderRadius: 4, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineFaint },
  rowOn: { borderColor: colors.brand },
  line: { display: 'flex', alignItems: 'center', gap: 7, minWidth: 0 },
  name: { fontSize: 12, color: colors.text, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0, textAlign: 'left', backgroundColor: 'transparent', borderWidth: 0, padding: 0, cursor: 'pointer', fontFamily: 'inherit', textDecoration: { default: 'none', ':hover': 'underline' } },
  tag: { fontSize: 9, color: colors.textMuted, backgroundColor: colors.chip, borderRadius: 2, paddingInline: 4, paddingBlock: 1, flexShrink: 0 },
  meta: { color: colors.textFaint, fontSize: 10, overflowWrap: 'anywhere' },
  input: { flexGrow: 1, minWidth: 0, fontSize: 12, padding: '4px 6px', borderRadius: 3, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineFaint, backgroundColor: 'transparent', color: 'inherit' },
  run: { display: 'flex', flexDirection: 'column', gap: 2, width: '100%', textAlign: 'left', paddingBlock: 6, paddingInline: 8, borderRadius: 3, borderWidth: 0, backgroundColor: { default: 'transparent', ':hover': colors.hover }, color: colors.text, cursor: 'pointer', fontFamily: 'inherit', fontSize: 11 },
  runName: { color: colors.textStrong, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis', minWidth: 0 },
  menu: { position: 'relative', flexShrink: 0, marginLeft: 'auto' },
  summary: { display: 'flex', alignItems: 'center', justifyContent: 'center', width: 28, height: 28, cursor: 'pointer', listStyle: 'none', borderRadius: 3, color: { default: colors.textDim, ':hover': colors.text }, backgroundColor: { default: null, ':hover': colors.hover } },
  items: { position: 'absolute', right: 0, top: 'calc(100% + 3px)', minWidth: 175, width: 'max-content', maxWidth: 'min(300px, calc(100vw - 32px))', padding: 4, backgroundColor: colors.selected, borderRadius: 4, boxShadow: `0 6px 20px ${colors.shadow}`, zIndex: 40 },
  divider: { height: 1, marginBlock: 4, marginInline: 6, backgroundColor: colors.line },
});
