// Hooks (package hook): the shapes the Hooks section of Settings reads, and
// the small pure helpers it uses (lists of cache folders as text, durations,
// byte counts), kept apart from the page so they can be tested.
import { parseDurationIn } from './duration.ts';

export interface HookKind { kind: string; label: string; delay?: boolean }
export interface HookCache { path: string; requires?: string }
export interface Hook {
  id: number; workspaceId: string; projectId: number; name: string; event: string; afterSecs?: number;
  action: 'command' | 'clean_caches'; command?: string; enabled: boolean; approved: boolean; scripts?: string[]; changed?: string[]; createdAt: string;
}
export interface HookRun {
  id: number; hookId: number; hookName: string; event: string; agentId?: number; projectId?: number;
  action: string; status: 'ok' | 'failed' | 'skipped' | 'blocked'; message: string; bytesFreed: number; at: string; millis: number;
}
export interface HookOverview { hooks: Hook[]; kinds: HookKind[]; settings: { caches: HookCache[] }; defaultCaches: HookCache[] }
export interface HookRunLog { runs: HookRun[]; bytesFreed: number }

// cachesText shows the cache list one folder per line; "path | file" means
// "only where file sits beside it" (target | Cargo.toml).
export const cachesText = (list: HookCache[]) => list.map(c => (c.requires ? `${c.path} | ${c.requires}` : c.path)).join('\n');

export function parseCaches(text: string): HookCache[] {
  const out: HookCache[] = [];
  for (const line of text.split('\n')) {
    const [path, requires] = line.split('|').map(p => p.trim());
    if (path) out.push(requires ? { path, requires } : { path });
  }
  return out;
}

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

export const ACTION_LABEL: Record<Hook['action'], string> = { command: 'Run a command', clean_caches: 'Clean build caches' };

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
