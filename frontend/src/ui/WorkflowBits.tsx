// Small pieces the Workflows list (right panel) and page (main panel) share.
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { iconFor } from '../workflows/icons.ts';
import type { PartKind } from '../workflows/catalog.ts';
import { fixtures, type Run, type RunStatus, type StepStatus } from '../workflows/fixtures.ts';
import { useWorkflows } from '../workflows/store.ts';

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
// Fixed (UTC) so the fixtures read the same everywhere; the real page would use the appearance setting.
export function when(iso: string) { const d = new Date(iso); return `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]} ${String(d.getUTCHours()).padStart(2, '0')}:${String(d.getUTCMinutes()).padStart(2, '0')}`; }
export function took(ms: number) {
  const s = Math.round(ms / 1000);
  if (s < 1) return `${ms} ms`;
  if (s < 90) return `${s} s`;
  const m = Math.round(s / 60);
  if (m < 90) return `${m} min`;
  const h = Math.floor(m / 60);
  return `${h} h ${m % 60} min`;
}
export const runLength = (r: Run) => (r.endedAt ? took(Date.parse(r.endedAt) - Date.parse(r.startedAt)) : '');
const fixtureRuns = fixtures.flatMap(f => f.runs.map(r => ({ run: r, workflow: f.id }))).sort((a, b) => b.run.startedAt.localeCompare(a.run.startedAt));
// Where the page runs on a server, the runs are its own; otherwise the prototype's fixtures.
export const allRuns = () => {
  const s = useWorkflows.getState();
  return s.live ? Object.entries(s.runs).flatMap(([workflow, runs]) => runs.map(run => ({ run, workflow }))).sort((a, b) => b.run.startedAt.localeCompare(a.run.startedAt)) : fixtureRuns;
};
export const runsOf = (id: string) => {
  const s = useWorkflows.getState();
  return s.live ? s.runs[id] ?? [] : fixtures.find(f => f.id === id)?.runs ?? [];
};
export const statusWord: Record<RunStatus | StepStatus, string> = { running: 'running', waiting: 'waiting', succeeded: 'succeeded', failed: 'failed', stopped: 'stopped', done: 'done', skipped: 'skipped', pending: 'not yet' };

// A status is a shape first: filled, a ring, a dash. Only a failure and what is live take a colour.
export function Dot({ status }: { status: RunStatus | StepStatus }) {
  return <span role="img" aria-label={statusWord[status]} title={statusWord[status]} data-run-status={status} {...stylex.props(d.dot, d[status])} />;
}
const d = stylex.create({
  dot: { display: 'inline-block', width: 8, height: 8, borderRadius: 1, flexShrink: 0, boxSizing: 'border-box', borderWidth: 1.5, borderStyle: 'solid' },
  running: { backgroundColor: colors.brand, borderColor: colors.brand },
  waiting: { backgroundColor: 'transparent', borderColor: colors.brand },
  succeeded: { backgroundColor: colors.textMuted, borderColor: colors.textMuted },
  done: { backgroundColor: colors.textMuted, borderColor: colors.textMuted },
  failed: { backgroundColor: colors.danger, borderColor: colors.danger },
  stopped: { backgroundColor: 'transparent', borderColor: colors.textMuted, borderStyle: 'dashed' },
  skipped: { backgroundColor: 'transparent', borderColor: colors.textGhost },
  pending: { backgroundColor: 'transparent', borderColor: colors.lineStrong },
});

// The kind's icon, or (with a type) that type's. Placeholders for now: workflows/icons.ts.
export function WfIcon({ kind, type, size = 14 }: { kind: PartKind; type?: string; size?: number }) {
  return <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="butt" strokeLinejoin="miter" aria-hidden="true" data-wf-icon={type ?? kind} style={{ flexShrink: 0 }}><path d={iconFor(kind, type)} /></svg>;
}
