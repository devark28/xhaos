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
// One build cache: an environment variable pointing at a folder in the
// project's shared cache. partial: when the size limit is hit, the folders
// inside it may be removed one at a time (otherwise it goes whole).
export interface BuildCache { name: string; dir: string; partial?: boolean }
// A workspace's Build caches settings (Settings → Build caches).
export interface BuildCaches { caches: HookCache[]; shareBuildCaches: boolean; buildCaches: BuildCache[]; buildCapGB: number }
export interface HookOverview { hooks: Hook[]; kinds: HookKind[]; settings: BuildCaches; defaultCaches: HookCache[]; defaultBuildCaches: BuildCache[] }
// A page of the run log, newest first (see mergeTop for how a reload joins pages).
export interface HookRunLog {
  runs: HookRun[]; bytesFreed: number; total: number; matching: number; more: boolean;
  statuses: string[]; hooks: { id: number; name: string }[];
}
export const RUN_PAGE = 10, RUN_FILTER_FROM = 10;

// A tiny note from the server that a log changed (hook.Notice): never rows.
export interface HookNotice { workspaceId: string; kind: 'runs' | 'events'; id: number }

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

// The build cache list as text, one per line: "NAME = folder", then
// "| by part" when the folders inside may be removed one at a time.
const BY_PART = 'by part';
export const buildCachesText = (list: BuildCache[]) => list.map(c => `${c.name} = ${c.dir}${c.partial ? ` | ${BY_PART}` : ''}`).join('\n');

// parseBuildCaches reads that text. A line without "NAME = folder" is an
// error to show, never dropped silently; the server checks the rest.
export function parseBuildCaches(text: string): { list: BuildCache[] } | { error: string } {
  const list: BuildCache[] = [];
  for (const raw of text.split('\n')) {
    const line = raw.trim();
    if (!line) continue;
    const [pair, flag, ...extra] = line.split('|').map(p => p.trim());
    const eq = pair!.indexOf('=');
    const name = eq < 0 ? '' : pair!.slice(0, eq).trim(), dir = eq < 0 ? '' : pair!.slice(eq + 1).trim();
    if (!name || !dir) return { error: `“${line}” should read NAME = folder, like UV_CACHE_DIR = uv.` };
    if (extra.length || (flag && flag !== BY_PART)) return { error: `“${line}”: after the folder, only “| ${BY_PART}” is understood.` };
    list.push(flag ? { name, dir, partial: true } : { name, dir });
  }
  return { list };
}

export const sameBuildCaches = (a: BuildCache[], b: BuildCache[]) =>
  a.length === b.length && a.every((c, i) => c.name === b[i]!.name && c.dir === b[i]!.dir && !!c.partial === !!b[i]!.partial);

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
