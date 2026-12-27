// The workflows service (Go package workflow) as the page reads it: the shapes
// it sends, and the small functions that turn a stored run into the shape the
// Runs tab draws. Pure, so they are tested without a server.
import type { Run, RunStatus, StepRecord, StepStatus } from './fixtures.ts';

export interface ServerProblem { level: 'error' | 'warning'; message: string; part?: string; line?: number }
export interface CommandText { action: string; run: string; scripts?: string[] }
export interface ServerItem {
  id: number; slug: string; name: string; text: string; hash: string; enabled: boolean;
  problems: ServerProblem[]; blocked?: string; needsApproval?: string[]; commands?: CommandText[];
}
export interface ServerRun {
  id: number; workflowId: number; slug: string; status: string; startedAt: string; endedAt?: string;
  info: { cause?: { kind: string; entry?: string; view?: { agent?: { id?: number; title?: string } } }; started_by?: string; stopped_because?: string; at_action?: string };
}
export interface ServerStep {
  action: string; visit: number; attempt: number; status: string; startedAt: string; endedAt?: string;
  data: { output?: unknown; note?: string; error?: string };
}

// A run id on the page is "r-" and the number, as in the prototype's fixtures.
export const runKey = (id: number) => `r-${id}`;
export const runNumber = (key: string) => Number(key.slice(2));

const zero = (t?: string) => !t || t.startsWith('0001-');
const STATUS: Record<string, RunStatus> = { queued: 'waiting', running: 'running', waiting: 'waiting', succeeded: 'succeeded', failed: 'failed', stopped: 'stopped', refused: 'stopped' };
export const runStatus = (s: string): RunStatus => STATUS[s] ?? 'failed';
const STEP: Record<string, StepStatus> = { running: 'running', done: 'done', skipped: 'skipped', failed: 'failed', waiting: 'waiting' };

// causeWords says what started a run: "agent.terminated: agent #12 “title”".
export function causeWords(r: ServerRun): string {
  const c = r.info.cause;
  if (!c) return '';
  const a = c.view?.agent;
  return a?.id ? `${c.kind}: agent #${a.id}${a.title ? ` “${a.title}”` : ''}` : c.kind;
}

export function toStep(s: ServerStep): StepRecord {
  const at = s.startedAt;
  const ms = zero(s.endedAt) ? undefined : Math.max(0, Date.parse(s.endedAt!) - Date.parse(at));
  const out = s.data.output && typeof s.data.output === 'object' ? s.data.output as Record<string, unknown> : undefined;
  return { action: s.action, visit: s.visit, status: STEP[s.status] ?? 'failed', at, ms, note: s.data.error || s.data.note || '', out };
}

export function toRun(r: ServerRun, steps: ServerStep[] = []): Run {
  const status = runStatus(r.status);
  const run: Run = {
    id: runKey(r.id), workflow: r.slug, status, startedAt: r.startedAt,
    cause: causeWords(r), agents: [], steps: steps.map(toStep),
  };
  if (!zero(r.endedAt)) run.endedAt = r.endedAt;
  if (r.info.stopped_because && status !== 'succeeded') run.why = r.info.stopped_because;
  if ((status === 'running' || status === 'waiting') && r.info.at_action) run.where = r.info.at_action;
  const agents = new Set<number>();
  for (const s of run.steps) { const a = s.out?.agent; if (typeof a === 'number') agents.add(a); }
  run.agents = [...agents];
  return run;
}

// approvalText is what the approval dialog shows: each command, as written.
export const approvalText = (item: ServerItem) =>
  (item.commands ?? []).filter(c => item.needsApproval?.includes(c.action)).map(c => `${c.action}:\n${c.run}`).join('\n\n');

// badJson: why the Fire box's text is not what an event can carry, or '' when it is (empty is {}).
export function badJson(raw: string): string {
  if (!raw.trim()) return '';
  try { JSON.parse(raw); } catch (e) { return `The box is not JSON: ${e instanceof Error ? e.message : e}`; }
  return '';
}

// Why Run cannot start anything now, or '' when it can.
export function whyNotRun(hasManual: boolean, on: boolean): string {
  if (!hasManual) return 'Add a manual.run entry under events: to run this workflow by hand.';
  if (!on) return 'Switch this workflow on to run it.';
  return '';
}
