// The Workflows page (main panel; PROTOTYPE, on fixtures: nothing here runs or
// is saved). The list of workflows is in the side panel (WorkflowList.tsx).
//
// The text is the source of truth. This page reads it with the checker in
// workflows/model.ts, draws it as a graph (WorkflowCanvas.tsx), and writes
// every edit back into the text (workflows/edit.ts). The canvas, the card's
// parameters, the text beside the canvas and a run's history all read the
// same parsed text.
import { useEffect, useMemo, useRef, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { parse, stringify } from 'yaml';
import { colors, fonts, breakpoints } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { Icon } from './Icon.tsx';
import { useNarrow } from './narrow.ts';
import { Canvas as CanvasFlow, type CardState } from './WorkflowCanvas.tsx';
import { CanvasOwn } from './WorkflowCanvasOwn.tsx';
import { Dot, WfIcon, runLength, runsOf, statusWord, took, when } from './WorkflowBits.tsx';
import { openPanel } from './state/panels.ts';
import { actionInfo, eventInfo, type Param } from '../workflows/catalog.ts';
import type { Run, StepRecord } from '../workflows/fixtures.ts';
import { kindLabel, parseWorkflow, toList, typeLabel, type Parsed } from '../workflows/model.ts';
import { paramsOf, pathOf, removeCard, setField } from '../workflows/edit.ts';
import { edited, useWorkflows, type Engine, type Tab } from '../workflows/store.ts';

// ---- the page ----------------------------------------------------------------
export default function Workflows() {
  const narrow = useNarrow();
  const selected = useWorkflows(w => w.selected);
  const order = useWorkflows(w => w.order);
  const open = useWorkflows(w => w.open);
  useEffect(() => { if (!narrow && !selected && order.length) open(order[0]); }, [narrow, selected, order, open]);
  return (
    <div id="workflows" data-workflows {...stylex.props(s.root)}>
      {selected && order.includes(selected)
        ? <Detail id={selected} />
        : <p data-workflows-none {...stylex.props(s.hint, s.none)}>{order.length ? 'Pick a workflow in the Workflows panel.' : 'No workflows. New workflow, in the Workflows panel, makes one.'}</p>}
    </div>
  );
}

// While the two canvases are compared, a switch in the tab bar picks the one that draws.
type CanvasProps = Parameters<typeof CanvasFlow>[0];
function Canvas(props: CanvasProps) {
  const engine = useWorkflows(w => w.engine);
  return engine === 'own' ? <CanvasOwn {...props} /> : <CanvasFlow {...props} />;
}
function EngineSwitch() {
  const engine = useWorkflows(w => w.engine);
  const setEngine = useWorkflows(w => w.setEngine);
  return (
    <span role="group" aria-label="Canvas engine (for the comparison)" data-engine-switch {...stylex.props(s.engine)}>
      {([['flow', 'React Flow'], ['own', 'Own']] as [Engine, string][]).map(([e, label]) => <button key={e} type="button" data-engine={e} aria-pressed={engine === e} onClick={() => setEngine(e)} {...stylex.props(s.engineBtn, engine === e && s.engineOn)}>{label}</button>)}
    </span>
  );
}

// ---- one workflow ----------------------------------------------------------
const desktopTabs: [Tab, string][] = [['canvas', 'Canvas'], ['text', 'Canvas + text'], ['runs', 'Runs']];
const phoneTabs: [Tab, string][] = [['canvas', 'Canvas'], ['card', 'Card'], ['text', 'Text'], ['runs', 'Runs']];

function Detail({ id }: { id: string }) {
  const narrow = useNarrow();
  const text = useWorkflows(w => w.draft[id]);
  const isEdited = useWorkflows(w => edited(w, id));
  const tab = useWorkflows(w => w.tab);
  const { setTab, save, revert, setEnabled } = useWorkflows.getState();
  const parsed = useMemo(() => parseWorkflow(text), [text]);
  const w = parsed.workflow;
  const errors = parsed.problems.filter(p => p.level === 'error').length;
  const tabs = narrow ? phoneTabs : desktopTabs;
  const shown: Tab = !narrow && tab === 'card' ? 'canvas' : tab;
  const card = useWorkflows(w => w.card);
  const pick = useWorkflows(w => w.pick);
  const pickCard = useMemo(() => (c: string | null) => pick(c, narrow), [pick, narrow]);
  return (
    <section aria-label={w?.name ?? id} data-workflow-detail={id} {...stylex.props(s.detail)}>
      <header {...stylex.props(s.head)}>
        {narrow && <Button variant="icon" aria-label="All workflows" data-workflows-back onClick={() => openPanel('workflows')}><span {...stylex.props(s.flip)}><Icon name="arrow" size={14} /></span></Button>}
        <div {...stylex.props(s.headText)}>
          <h1 {...stylex.props(s.h1)}>{w?.name ?? id}{isEdited && <span title="Edited, not saved" data-edited {...stylex.props(s.edited)}> ●</span>}</h1>
          <span {...stylex.props(s.mono)}>{w?.id ?? id}{w?.migratedFrom ? ` · from ${w.migratedFrom}` : ''}</span>
        </div>
        {w && <Button data-workflow-enabled aria-pressed={w.enabled} chosen={w.enabled} onClick={() => setEnabled(id, !w.enabled)} sx={s.toggle}>{w.enabled ? 'Enabled' : 'Off'}</Button>}
      </header>
      {w?.description && <p data-workflow-description {...stylex.props(s.description)}>{w.description}</p>}
      <div role="tablist" aria-label="View" {...stylex.props(s.tabs)}>
        {tabs.map(([t, label]) => (
          <button key={t} type="button" role="tab" data-workflow-tab={t} aria-selected={shown === t} onClick={() => setTab(t)} {...stylex.props(s.tab, shown === t && s.tabOn)}>{label}</button>
        ))}
        <EngineSwitch />
        {errors > 0 && <span data-problem-count {...stylex.props(s.problemChip)}>{errors} {errors === 1 ? 'problem' : 'problems'}</span>}
        {isEdited && !narrow && <span {...stylex.props(s.tabsEnd)}><Button data-workflow-revert onClick={() => revert(id)}>Revert</Button><Button variant="allow" data-workflow-save disabled={!parsed.ok} onClick={() => save(id)}>Save</Button></span>}
      </div>
      {isEdited && narrow && <div {...stylex.props(s.saveBar)}><span {...stylex.props(s.faint)}>Edited, not saved</span><span {...stylex.props(s.tabsEnd)}><Button data-workflow-revert onClick={() => revert(id)}>Revert</Button><Button variant="allow" data-workflow-save disabled={!parsed.ok} onClick={() => save(id)}>Save</Button></span></div>}
      {shown === 'runs' ? <RunsView id={id} parsed={parsed} />
        : shown === 'text' ? <div {...stylex.props(s.split, s.splitText)}>{(!narrow) && <Canvas id={id} parsed={parsed} selected={card} onPick={pickCard} />}<TextView id={id} text={text} parsed={parsed} /></div>
        : shown === 'card' ? <Inspector id={id} text={text} parsed={parsed} />
        : <div {...stylex.props(s.split)}><Canvas id={id} parsed={parsed} selected={card} onPick={pickCard} />{!narrow && <Inspector id={id} text={text} parsed={parsed} />}</div>}
    </section>
  );
}

// ---- the card's parameters -------------------------------------------------
function valueText(v: unknown, p: Param): string {
  if (v == null) return '';
  if (p.name === 'after') return toList(v).join(', ');
  if (p.type === 'object') return typeof v === 'string' ? v : stringify(v, { collectionStyle: 'flow', lineWidth: 0 }).trim();
  return String(v);
}

function Inspector({ id, text, parsed }: { id: string; text: string; parsed: Parsed }) {
  const cardId = useWorkflows(w => w.card);
  const { setDraft, pick } = useWorkflows.getState();
  const card = parsed.workflow?.cards.find(c => c.id === cardId);
  if (!card) return <aside data-inspector="empty" {...stylex.props(s.pane, s.inspector)}><p {...stylex.props(s.hint)}>Select a card to see and change its parameters. Each change is written into the text.</p></aside>;
  const info = card.kind === 'event' ? eventInfo(card.type) : card.kind === 'action' ? actionInfo(card.type) : undefined;
  const params = paramsOf(card);
  const problems = parsed.problems.filter(p => p.card === card.id);
  const get = (p: Param) => { const path = pathOf(card, p.name); return path.length === 2 ? card.data.with?.[path[1]] : card.data[p.name]; };
  const fields = card.kind === 'trigger' ? [{ name: 'event', help: 'the event that matched (its payload)' }, { name: 'matched', help: 'how many events matched' }] : info?.fields ?? [];
  const prefix = card.kind === 'event' ? 'event' : `steps.${card.id}`;
  const commit = (p: Param, raw: string) => {
    let value: unknown = raw.trim();
    if (p.type === 'number') value = raw.trim() === '' ? '' : Number(raw);
    else if (p.name === 'after') { const list = raw.split(',').map(x => x.trim()).filter(Boolean); value = list.length > 1 ? list : list[0] ?? ''; }
    else if (p.type === 'object' && raw.trim()) { try { value = parse(raw); } catch { return; } }
    else if (p.type === 'text') value = raw.replace(/\s+$/, '');
    if (JSON.stringify(value ?? '') === JSON.stringify(get(p) ?? '')) return;
    setDraft(id, setField(text, card, p.name, value));
  };
  return (
    <aside data-inspector={card.id} aria-label={`Card ${card.id}`} {...stylex.props(s.pane, s.inspector)}>
      <div {...stylex.props(s.inspHead)}>
        <WfIcon kind={card.kind} size={13} /><span {...stylex.props(s.kind)}>{kindLabel[card.kind]}</span>
        <span {...stylex.props(s.cardId)}>{card.id}</span>
        <Button variant="icon" aria-label="Close" onClick={() => pick(null)} sx={s.inspClose}><Icon name="close" size={12} /></Button>
      </div>
      <h3 {...stylex.props(s.h3)}><WfIcon kind={card.kind} type={card.kind === 'trigger' ? undefined : card.type} size={15} /> {typeLabel(card)}{card.kind !== 'trigger' && <span {...stylex.props(s.mono)}> {card.type}</span>}</h3>
      <p {...stylex.props(s.hint)}>{info?.help ?? (card.kind === 'trigger' ? 'Starts a run when the event matches. With `after`, it makes a run wait here for the event.' : '')}</p>
      {info?.approval && <p data-approval-note {...stylex.props(s.note)}>{info.approval === 'ask' ? 'Each run asks you first (Questions).' : 'The exact text is approved when you enable the workflow, and again after an edit.'}</p>}
      {problems.map(p => <p key={p.message} role="alert" data-card-problem {...stylex.props(s.problem)}>{p.message}</p>)}
      <div {...stylex.props(s.fields)}>
        {params.map(p => {
          const value = valueText(get(p), p);
          const key = `${card.id}:${p.name}:${value}`;
          return (
            <label key={key} data-param={p.name} {...stylex.props(s.field)}>
              <span {...stylex.props(s.label)}>{p.name}{p.required && <span {...stylex.props(s.req)}> *</span>}<span {...stylex.props(s.paramType)}> {p.type === 'enum' ? '' : p.type}</span></span>
              {p.type === 'enum'
                ? <select defaultValue={value} onChange={e => commit(p, e.target.value)} {...stylex.props(s.input)}><option value="">{p.required ? 'Choose…' : 'default'}</option>{p.options!.map(o => <option key={o}>{o}</option>)}</select>
                : p.type === 'text' || p.type === 'object'
                  ? <textarea rows={p.type === 'text' ? Math.min(7, Math.max(2, value.split('\n').length)) : 2} spellCheck={false} defaultValue={value} onBlur={e => commit(p, e.target.value)} {...stylex.props(s.input, s.area, p.type === 'object' && s.monoInput)} />
                  : <input type="text" spellCheck={false} defaultValue={value} placeholder={p.required ? 'required' : ''} onBlur={e => commit(p, e.target.value)} onKeyDown={e => { if (e.key === 'Enter') (e.target as HTMLInputElement).blur(); }} {...stylex.props(s.input, (p.type === 'expr' || p.type === 'duration' || p.type === 'model') && s.monoInput)} />}
              <span {...stylex.props(s.help)}>{p.help}</span>
            </label>
          );
        })}
      </div>
      {fields.length > 0 && (
        <div data-handed-on {...stylex.props(s.handed)}>
          <span {...stylex.props(s.label)}>Later cards can read</span>
          {fields.map(f => <span key={f.name} title={f.help} {...stylex.props(s.badge, s.mono)}>{prefix}.{f.name}</span>)}
        </div>
      )}
      <Button data-card-delete onClick={() => { setDraft(id, removeCard(text, card)); pick(null); }} sx={s.delete}>Delete this card</Button>
    </aside>
  );
}

// ---- the text --------------------------------------------------------------
function TextView({ id, text, parsed }: { id: string; text: string; parsed: Parsed }) {
  const area = useRef<HTMLTextAreaElement>(null);
  const cardId = useWorkflows(w => w.card);
  const setDraft = useWorkflows.getState().setDraft;
  const card = parsed.workflow?.cards.find(c => c.id === cardId);
  // Picking a card on the canvas selects its lines in the text.
  useEffect(() => {
    const ta = area.current;
    if (!ta || !card) return;
    const lines = text.split('\n');
    const start = lines.slice(0, card.line - 1).join('\n').length + (card.line > 1 ? 1 : 0);
    const end = lines.slice(0, card.endLine).join('\n').length;
    ta.focus({ preventScroll: true });
    ta.setSelectionRange(start, end);
    ta.scrollTop = Math.max(0, (card.line - 3) * LINE);
  }, [card?.id, card?.line]); // eslint-disable-line react-hooks/exhaustive-deps
  const goto = (line?: number) => { const ta = area.current; if (!ta || !line) return; ta.scrollTop = Math.max(0, (line - 3) * LINE); };
  return (
    <div data-text-view {...stylex.props(s.pane, s.textPane)}>
      <textarea ref={area} aria-label="Workflow text (YAML)" data-workflow-text spellCheck={false} wrap="off" value={text} onChange={e => setDraft(id, e.target.value)} {...stylex.props(s.editor)} />
      <ul aria-label="Problems" data-problems {...stylex.props(s.problems)}>
        {parsed.problems.length === 0 && <li data-no-problems {...stylex.props(s.okLine)}>✓ Valid. Schema: docs/workflows.schema.json</li>}
        {parsed.problems.map((p, i) => (
          <li key={i}><button type="button" data-problem={p.level} onClick={() => goto(p.line)} {...stylex.props(s.problemRow, p.level === 'warning' && s.warnRow)}>
            <span {...stylex.props(s.problemLine)}>{p.line ? `line ${p.line}` : p.level}</span> {p.message}
          </button></li>
        ))}
      </ul>
    </div>
  );
}
const LINE = 16;

// ---- runs and a run's history ----------------------------------------------
function RunsView({ id, parsed }: { id: string; parsed: Parsed }) {
  const narrow = useNarrow();
  const runs = runsOf(id);
  const runId = useWorkflows(w => w.runId);
  const run = runs.find(r => r.id === runId) ?? (narrow ? undefined : runs[0]);
  const { openRun } = useWorkflows.getState();
  if (!runs.length) return <div {...stylex.props(s.pane)}><p {...stylex.props(s.hint)}>No runs yet. A run starts when a trigger of this workflow matches an event.</p></div>;
  return (
    <div data-runs {...stylex.props(s.runs)}>
      {(!narrow || !run) && (
        <ul aria-label="Runs" {...stylex.props(s.runList)}>
          {runs.map(r => (
            <li key={r.id}>
              <button type="button" data-run={r.id} aria-current={run?.id === r.id || undefined} onClick={() => openRun(id, r.id)} {...stylex.props(s.item, run?.id === r.id && s.itemOn)}>
                <span {...stylex.props(s.itemTop)}><Dot status={r.status} /><span {...stylex.props(s.itemName)}>{r.id}</span><span {...stylex.props(s.faint)}>{statusWord[r.status]}</span></span>
                <span {...stylex.props(s.itemMeta)}>{when(r.startedAt)}{runLength(r) ? ` · ${runLength(r)}` : ''}</span>
                <span {...stylex.props(s.itemMeta, s.clamp)}>{r.cause}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
      {run && <RunDetail run={run} parsed={parsed} />}
    </div>
  );
}

function stateOf(run: Run): Record<string, CardState> {
  const out: Record<string, CardState> = {};
  for (const st of run.steps) out[st.card] = { status: st.status, visits: Math.max(st.visit, out[st.card]?.visits ?? 0) };
  return out;
}

function RunDetail({ run, parsed }: { run: Run; parsed: Parsed }) {
  const narrow = useNarrow();
  const [view, setView] = useState<'history' | 'canvas'>('history');
  const { openRun } = useWorkflows.getState();
  const wf = run.workflow;
  return (
    <div data-run-detail={run.id} {...stylex.props(s.runDetail)}>
      {narrow && <Button data-runs-back onClick={() => openRun(wf, null)} sx={s.backLink}>← All runs</Button>}
      <div {...stylex.props(s.runHead)}>
        <span {...stylex.props(s.runTitle)}><Dot status={run.status} /> {run.id} <span {...stylex.props(s.faint)}>{statusWord[run.status]}</span></span>
        <span {...stylex.props(s.itemMeta)}>Started {when(run.startedAt)}{run.endedAt ? ` · ended ${when(run.endedAt)} (${runLength(run)})` : ''}</span>
        <span {...stylex.props(s.runCause)}>{run.cause}</span>
        {run.agents.length > 0 && <span {...stylex.props(s.itemMeta)}>Agents: {run.agents.map(a => `#${a}`).join(', ')}</span>}
      </div>
      {run.why && <p role="note" data-run-why {...stylex.props(s.why)}><strong>Why it stopped.</strong> {run.why}</p>}
      {run.where && <p data-run-where {...stylex.props(s.waitingAt)}>Now at <code {...stylex.props(s.mono)}>{run.where}</code>.</p>}
      <div role="tablist" aria-label="Run view" {...stylex.props(s.tabs, s.subTabs)}>
        <button type="button" role="tab" aria-selected={view === 'history'} data-run-view="history" onClick={() => setView('history')} {...stylex.props(s.tab, view === 'history' && s.tabOn)}>History</button>
        <button type="button" role="tab" aria-selected={view === 'canvas'} data-run-view="canvas" onClick={() => setView('canvas')} {...stylex.props(s.tab, view === 'canvas' && s.tabOn)}>On the canvas</button>
      </div>
      {view === 'history'
        ? <ol data-history {...stylex.props(s.history)}>{run.steps.map((st, i) => <Step key={i} step={st} />)}</ol>
        : <Canvas parsed={parsed} states={stateOf(run)} selected={null} onPick={() => {}} height={narrow ? 460 : 520} />}
    </div>
  );
}

function Step({ step }: { step: StepRecord }) {
  const out = Object.entries(step.out ?? {});
  return (
    <li data-step={step.card} data-step-status={step.status} {...stylex.props(s.step)}>
      <span {...stylex.props(s.stepRail)}><Dot status={step.status} /></span>
      <div {...stylex.props(s.stepBody)}>
        <div {...stylex.props(s.stepTop)}>
          <span {...stylex.props(s.cardId, s.stepName)}>{step.card}</span>
          {step.visit > 1 && <span {...stylex.props(s.tag)}>visit {step.visit}</span>}
          <span {...stylex.props(s.faint)}>{statusWord[step.status]}</span>
          <span {...stylex.props(s.stepTime)}>{when(step.at)}{step.ms ? ` · ${took(step.ms)}` : ''}</span>
        </div>
        <span {...stylex.props(s.stepNote)}>{step.note}</span>
        {out.length > 0 && <span {...stylex.props(s.badges)}>{out.map(([k, v]) => <span key={k} {...stylex.props(s.badge, s.mono)}>{k}: {String(v)}</span>)}</span>}
      </div>
    </li>
  );
}

// ---- styles ----------------------------------------------------------------
const s = stylex.create({
  root: { flexGrow: 1, minHeight: 0, minWidth: 0, display: 'flex', flexDirection: { default: 'row', [breakpoints.narrow]: 'column' }, gap: { default: 14, [breakpoints.narrow]: 0 }, overflow: 'hidden', paddingTop: 4, color: colors.text, fontSize: 11 },
  item: { display: 'flex', flexDirection: 'column', gap: 3, width: '100%', textAlign: 'left', paddingBlock: { default: 7, [breakpoints.narrow]: 11 }, paddingInline: 8, borderRadius: 4, borderWidth: 0, color: colors.text, backgroundColor: { default: 'transparent', ':hover': colors.hover }, cursor: 'pointer', fontFamily: 'inherit', fontSize: 11 },
  itemOn: { backgroundColor: colors.selected },
  itemTop: { display: 'flex', alignItems: 'center', gap: 7, minWidth: 0 },
  itemName: { color: colors.textStrong, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis', minWidth: 0 },
  itemMeta: { color: colors.textFaint, fontSize: 10, overflowWrap: 'anywhere' },
  clamp: { display: '-webkit-box', WebkitLineClamp: 2, WebkitBoxOrient: 'vertical', overflow: 'hidden' },
  tag: { fontSize: 9, color: colors.textMuted, backgroundColor: colors.chip, borderRadius: 3, paddingInline: 4, paddingBlock: 1, flexShrink: 0 },
  faint: { color: colors.textFaint, fontSize: 10 },
  mono: { fontFamily: fonts.mono, fontSize: 10, color: colors.textFaint },
  flip: { display: 'inline-flex', transform: 'scaleX(-1)' },

  detail: { flexGrow: 1, minWidth: 0, minHeight: 0, display: 'flex', flexDirection: 'column', gap: 6 },
  head: { display: 'flex', alignItems: 'center', gap: 8, minWidth: 0, flexShrink: 0 },
  headText: { display: 'flex', flexDirection: 'column', minWidth: 0, flexGrow: 1 },
  h1: { margin: 0, fontSize: 14, fontWeight: 600, color: colors.textStrong, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' },
  edited: { color: colors.brand },
  toggle: { paddingBlock: 4, paddingInline: 9, borderRadius: 3, borderWidth: 1, borderStyle: 'solid', borderColor: colors.line, fontSize: 10, flexShrink: 0 },
  description: { margin: 0, flexShrink: 0, color: colors.textDim, fontSize: 11, lineHeight: 1.45, display: '-webkit-box', WebkitLineClamp: 3, WebkitBoxOrient: 'vertical', overflow: 'hidden' },
  tabs: { display: 'flex', alignItems: 'center', gap: 2, flexWrap: 'wrap', borderBottomWidth: 1, borderBottomStyle: 'solid', borderBottomColor: colors.lineSoft, flexShrink: 0 },
  subTabs: { marginTop: 2 },
  tab: { paddingBlock: { default: 5, [breakpoints.narrow]: 9 }, paddingInline: { default: 9, [breakpoints.narrow]: 8 }, borderWidth: 0, borderBottomWidth: 2, borderBottomStyle: 'solid', borderBottomColor: 'transparent', backgroundColor: 'transparent', color: colors.textDim, fontFamily: 'inherit', fontSize: 11, cursor: 'pointer' },
  tabOn: { color: colors.textStrong, borderBottomColor: colors.brand },
  tabsEnd: { marginLeft: 'auto', display: 'flex', alignItems: 'center', gap: 6 },
  saveBar: { display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 },
  problemChip: { marginLeft: 8, fontSize: 10, color: colors.danger, backgroundColor: colors.chip, borderRadius: 3, paddingInline: 6, paddingBlock: 2 },

  split: { flexGrow: 1, minHeight: 0, display: 'grid', gridTemplateColumns: { default: 'minmax(0, 1fr) minmax(0, 300px)', [breakpoints.narrow]: 'minmax(0, 1fr)' }, gap: 10 },
  splitText: { gridTemplateColumns: { default: 'minmax(0, 4fr) minmax(0, 5fr)', [breakpoints.narrow]: 'minmax(0, 1fr)' } },
  pane: { minWidth: 0, minHeight: 0, overflow: 'auto', paddingBottom: 12 },
  engine: { marginLeft: 8, display: 'inline-flex', borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineFaint, borderRadius: 3, overflow: 'hidden' },
  engineBtn: { paddingBlock: 2, paddingInline: 7, borderWidth: 0, backgroundColor: 'transparent', color: colors.textFaint, fontFamily: 'inherit', fontSize: 10, cursor: 'pointer' },
  engineOn: { backgroundColor: colors.selected, color: colors.textStrong },
  none: { padding: 8 },
  hint: { margin: 0, color: colors.textDim, fontSize: 11, lineHeight: 1.5 },
  note: { margin: 0, color: colors.textMuted, fontSize: 10, lineHeight: 1.45 },
  problem: { margin: 0, padding: 7, borderRadius: 3, backgroundColor: colors.chip, color: colors.danger, fontSize: 10, lineHeight: 1.45 },

  kind: { color: colors.textFaint, fontSize: 9, textTransform: 'uppercase', letterSpacing: '0.07em', fontWeight: 600 },
  cardId: { fontFamily: fonts.mono, fontSize: 10, color: colors.textFaint, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis', minWidth: 0 },
  badges: { display: 'flex', flexWrap: 'wrap', gap: 4, marginTop: 2 },
  badge: { fontSize: 9, color: colors.textMuted, backgroundColor: colors.chip, borderRadius: 3, paddingInline: 5, paddingBlock: 1 },

  inspector: { display: 'flex', flexDirection: 'column', gap: 8, paddingInline: 2 },
  inspHead: { display: 'flex', alignItems: 'center', gap: 6, color: colors.textFaint },
  inspClose: { marginLeft: 'auto' },
  h3: { display: 'flex', alignItems: 'center', gap: 7, margin: 0, fontSize: 13, fontWeight: 600, color: colors.textStrong },
  fields: { display: 'flex', flexDirection: 'column', gap: 9 },
  field: { display: 'flex', flexDirection: 'column', gap: 3, minWidth: 0 },
  label: { fontSize: 10, color: colors.textMuted },
  req: { color: colors.brand },
  paramType: { color: colors.textGhost, fontFamily: fonts.mono, fontSize: 9 },
  input: { minWidth: 0, width: '100%', boxSizing: 'border-box', backgroundColor: colors.input, color: colors.text, borderWidth: 1, borderStyle: 'solid', borderColor: { default: colors.lineFaint, ':focus': colors.brandLine }, outline: 'none', borderRadius: 3, paddingBlock: { default: 5, [breakpoints.narrow]: 9 }, paddingInline: 7, fontSize: { default: 11, [breakpoints.narrow]: 14 }, fontFamily: 'inherit' },
  monoInput: { fontFamily: fonts.mono, fontSize: { default: 10, [breakpoints.narrow]: 13 } },
  area: { resize: 'vertical', lineHeight: 1.45 },
  help: { fontSize: 10, color: colors.textGhost, lineHeight: 1.4 },
  handed: { display: 'flex', flexWrap: 'wrap', gap: 4, alignItems: 'center' },
  delete: { alignSelf: 'flex-start', padding: 6, color: colors.danger, fontSize: 10 },

  textPane: { display: 'flex', flexDirection: 'column', gap: 6, overflow: 'hidden', paddingBottom: 0 },
  editor: { flexGrow: 1, minHeight: { default: 0, [breakpoints.narrow]: 320 }, width: '100%', boxSizing: 'border-box', resize: 'none', backgroundColor: colors.input, color: colors.text, borderWidth: 1, borderStyle: 'solid', borderColor: { default: colors.lineFaint, ':focus': colors.brandLine }, outline: 'none', borderRadius: 4, padding: 8, fontFamily: fonts.mono, fontSize: { default: 10, [breakpoints.narrow]: 12 }, lineHeight: '16px', tabSize: 2, whiteSpace: 'pre', overflow: 'auto' },
  problems: { listStyle: 'none', margin: 0, padding: 0, display: 'flex', flexDirection: 'column', gap: 3, maxHeight: 110, overflowY: 'auto', flexShrink: 0 },
  problemRow: { width: '100%', textAlign: 'left', borderWidth: 0, backgroundColor: colors.chip, color: colors.danger, borderRadius: 3, padding: 5, fontFamily: 'inherit', fontSize: 10, lineHeight: 1.4, cursor: 'pointer' },
  warnRow: { color: colors.textMuted },
  problemLine: { fontFamily: fonts.mono, color: colors.textFaint },
  okLine: { color: colors.textMuted, fontSize: 10, padding: 3 },

  runs: { flexGrow: 1, minHeight: 0, display: 'grid', gridTemplateColumns: { default: '178px minmax(0, 1fr)', [breakpoints.narrow]: 'minmax(0, 1fr)' }, gap: 12 },
  runList: { listStyle: 'none', margin: 0, padding: 0, display: 'flex', flexDirection: 'column', gap: 2, overflowY: 'auto', minHeight: 0 },
  runDetail: { minWidth: 0, minHeight: 0, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: 7, paddingBottom: 12 },
  backLink: { alignSelf: 'flex-start', padding: 6, fontSize: 11, color: colors.textMuted },
  runHead: { display: 'flex', flexDirection: 'column', gap: 3 },
  runTitle: { display: 'flex', alignItems: 'center', gap: 7, color: colors.textStrong, fontSize: 13 },
  runCause: { color: colors.text, fontSize: 11, lineHeight: 1.4 },
  why: { margin: 0, padding: 8, borderRadius: 4, backgroundColor: colors.chip, color: colors.danger, fontSize: 11, lineHeight: 1.45 },
  waitingAt: { margin: 0, color: colors.textStrong, fontSize: 11 },
  history: { listStyle: 'none', margin: 0, padding: 0, display: 'flex', flexDirection: 'column' },
  step: { display: 'flex', gap: 9, paddingBlock: 7, borderBottomWidth: 1, borderBottomStyle: 'solid', borderBottomColor: colors.lineFaint },
  stepRail: { paddingTop: 4 },
  stepBody: { display: 'flex', flexDirection: 'column', gap: 3, minWidth: 0, flexGrow: 1 },
  stepTop: { display: 'flex', alignItems: 'center', gap: 7, flexWrap: 'wrap' },
  stepName: { color: colors.textStrong, fontSize: 11, overflow: 'visible' },
  stepTime: { marginLeft: 'auto', fontSize: 10, color: colors.textGhost },
  stepNote: { color: colors.textSub, fontSize: 11, lineHeight: 1.45, overflowWrap: 'anywhere' },
});
