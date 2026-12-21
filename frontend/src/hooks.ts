// Hooks (package hook): the shapes the Hooks section of Settings reads, and
// the small pure helpers it uses (lists of cache folders as text, durations,
// byte counts), kept apart from the page so they can be tested.
import { parseDurationIn } from './duration.ts';

export interface HookKind { kind: string; label: string; delay?: boolean }
// One cache folder: relative to a worktree, or a folder in the project's cache
// ($XHAOS_PROJECT_CACHE/…). requires: only where that file sits beside it.
// whole: the size limit removes all of it at once, never the folders inside.
export interface HookCache { path: string; requires?: string; whole?: boolean }
export type HookAction = 'command' | 'clean_caches' | 'notify' | 'start_agent' | 'switch_model' | 'message_agent';
// Who a Switch model hook moves: the agent the event is about, every agent of
// the event's provider, or those a hook moved off it, back to where they were.
export type SwitchWho = 'event_agent' | 'provider_agents' | 'move_back';
// What the notify, start_agent and switch_model actions are set to (package hook, Options).
// Whom a Message an agent hook writes to: the event's agent, its parent, or one agent by number.
export type MessageTarget = 'event_agent' | 'parent' | 'agent';
export interface HookOptions {
  target?: MessageTarget; targetAgent?: number; message?: string; webhookUrl?: string; task?: string; projectId?: number; provider?: string; model?: string; who?: SwitchWho;
}
export interface Hook {
  id: number; workspaceId: string; projectId: number; name: string; event: string; afterSecs?: number;
  action: HookAction; command?: string; options?: HookOptions; enabled: boolean; approved: boolean; scripts?: string[]; changed?: string[]; createdAt: string;
}
export interface HookRun {
  id: number; hookId: number; hookName: string; event: string; agentId?: number; projectId?: number;
  action: string; status: 'ok' | 'failed' | 'skipped' | 'blocked'; message: string; bytesFreed: number; at: string; millis: number;
}
// A workspace's Build caches settings (Settings → Build caches): the cache
// folders a cleanup may remove, and the size limit of the ones in a project's cache.
export interface BuildCaches { caches: HookCache[]; buildCapGB: number }
export interface HookOverview { hooks: Hook[]; kinds: HookKind[]; settings: BuildCaches; defaultCaches: HookCache[] }
// Settings → Command environment (package cmdenv): the NAME=value lines every
// command gets, as typed: for every project, and for single projects.
export interface CommandEnvironment { every: string; projects: { projectId: number; lines: string }[] }
export const linesOf = (env: CommandEnvironment, projectId: number) =>
  projectId === 0 ? env.every : env.projects.find(p => p.projectId === projectId)?.lines ?? '';
// A page of the run log, newest first (see mergeTop for how a reload joins pages).
export interface HookRunLog {
  runs: HookRun[]; bytesFreed: number; total: number; matching: number; more: boolean;
  statuses: string[]; hooks: { id: number; name: string }[];
}
export const RUN_PAGE = 10, RUN_FILTER_FROM = 10;

// A tiny note from the server that a log changed (hook.Notice): never rows.
// A notify hook's note carries the line to show (and the agent it is about).
export interface HookNotice { workspaceId: string; kind: 'runs' | 'events' | 'notify'; id: number; text?: string; agentId?: number }

// mergeTop joins a reloaded first page to the rows the page already holds
// (newest first, by id): the new ones go on top and the older pages stay where
// they are. When the fresh page does not reach the rows held (more arrived
// than a page holds), the list starts over from the fresh page.
export function mergeTop<T extends { id: number }>(held: T[], fresh: T[]): { rows: T[]; reset: boolean } {
  if (fresh.length === 0) return { rows: held, reset: false };
  const oldest = fresh[fresh.length - 1]!.id;
  if (held.length === 0 || held[0]!.id < oldest) return { rows: fresh, reset: true };
  return { rows: [...fresh, ...held.filter(r => r.id < oldest)], reset: false };
}

// cachesText shows the cache list one folder per line; "path | file" means
// "only where file sits beside it" (target | Cargo.toml), "path | whole" "the
// size limit removes all of it at once".
const WHOLE = 'whole';
export const cachesText = (list: HookCache[]) => list.map(c => (c.requires ? `${c.path} | ${c.requires}` : c.whole ? `${c.path} | ${WHOLE}` : c.path)).join('\n');

export function parseCaches(text: string): HookCache[] {
  const out: HookCache[] = [];
  for (const line of text.split('\n')) {
    const [path, second] = line.split('|').map(p => p.trim());
    if (!path) continue;
    out.push(!second ? { path } : second === WHOLE ? { path, whole: true } : { path, requires: second });
  }
  return out;
}

// capText says a size limit in gigabytes ("20 GB", or "no limit").
export const capText = (gb: number) => (gb > 0 ? `${gb} GB` : 'no limit');

const MINUTE = 60, YEAR = 365 * 24 * 3600;
// parseAfter reads "24h", "90m", "2d" as seconds (a minute to a year, as the server checks).
export const parseAfter = (text: string) => parseDurationIn(text, MINUTE, YEAR, '1 minute and 1 year');

export function afterText(secs: number): string {
  if (secs % 86400 === 0) { const d = secs / 86400; return `${d} day${d === 1 ? '' : 's'}`; }
  if (secs % 3600 === 0) { const h = secs / 3600; return `${h} hour${h === 1 ? '' : 's'}`; }
  const m = Math.round(secs / 60);
  return `${m} minute${m === 1 ? '' : 's'}`;
}

export function bytesText(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let v = n / 1024, i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return `${v >= 100 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
}

export const ACTION_LABEL: Record<HookAction, string> = {
  command: 'Run a command', clean_caches: 'Clean build caches', notify: 'Notify me', start_agent: 'Start an agent', switch_model: 'Switch model', message_agent: 'Message an agent',
};
export const TARGET_LABEL: Record<MessageTarget, string> = { event_agent: 'The agent the event is about', parent: 'Its parent', agent: 'An agent by number' };
export const ACTIONS = Object.keys(ACTION_LABEL) as HookAction[];

export const WHO_LABEL: Record<SwitchWho, string> = {
  event_agent: 'The agent the event is about',
  provider_agents: 'Every agent on the event’s provider',
  move_back: 'Agents a hook moved off the event’s provider, back where they were',
};

// modelKey is "provider|model", the value of the model menu; '' is none.
export const modelKey = (provider?: string, model?: string) => (provider && model ? `${provider}|${model}` : '');
export function splitModelKey(key: string): { provider: string; model: string } {
  const at = key.indexOf('|');
  return at < 0 ? { provider: '', model: '' } : { provider: key.slice(0, at), model: key.slice(at + 1) };
}

// webhookHost is where a webhook goes, without the path that may hold a secret.
export function webhookHost(url: string): string {
  try { return new URL(url).host; } catch { return ''; }
}

// when says what makes a hook run: its event, and for an idle hook, how long.
export function when(h: Pick<Hook, 'event' | 'afterSecs'>, kinds: HookKind[]): string {
  const label = kinds.find(k => k.kind === h.event)?.label ?? h.event;
  return h.afterSecs ? `${label} (${afterText(h.afterSecs)})` : label;
}

// The developer event log (Settings → Developer → Keep event log).
export interface LoggedEvent {
  id: number; eventId: string; kind: string; at: string; agentId?: number; projectId?: number;
  data?: Record<string, unknown>; paths?: { worktrees?: string[]; touched?: string[] };
}
export interface EventList {
  keeping: boolean; cap: number; total: number; matching: number; more: boolean;
  events: LoggedEvent[]; kinds: string[]; agents: number[];
}
export const EVENT_PAGE = 20, EVENT_FILTER_FROM = 10;

// showMore is the label of the button that loads the next page: "Show 20 more", or fewer when fewer are left.
export const showMore = (left: number, page = EVENT_PAGE) => `Show ${Math.min(left, page)} more`;

// eventLines is a logged event in full, one line per field and path, for the expanded row.
export function eventLines(ev: Pick<LoggedEvent, 'data' | 'paths'>): string[] {
  const out = Object.entries(ev.data ?? {}).map(([k, v]) => `${k}=${typeof v === 'string' ? v : JSON.stringify(v)}`);
  for (const w of ev.paths?.worktrees ?? []) out.push(`worktree ${w}`);
  for (const t of ev.paths?.touched ?? []) out.push(`touched ${t}`);
  return out;
}

// eventDetail is the data and paths of a logged event on one line: key=value
// pairs, strings quoted only when they hold a space, long values cut short.
export function eventDetail(ev: Pick<LoggedEvent, 'data' | 'paths'>, max = 60): string {
  const part = (v: unknown) => {
    const t = typeof v === 'string' ? v : JSON.stringify(v);
    const cut = t.length > max ? `${t.slice(0, max - 1)}…` : t;
    return typeof v === 'string' && /\s/.test(cut) ? JSON.stringify(cut) : cut;
  };
  const out = Object.entries(ev.data ?? {}).map(([k, v]) => `${k}=${part(v)}`);
  const wt = ev.paths?.worktrees?.length ?? 0, touched = ev.paths?.touched?.length ?? 0;
  if (wt) out.push(`worktrees=${wt}`);
  if (touched) out.push(`touched=${touched}`);
  return out.join(' ');
}
