// What the page does when the server says a hook log changed (hook.Notice on
// the shared stream): the section that shows that log reloads its first page,
// after a short quiet moment so a burst of runs is one reload. A log nobody is
// looking at (its section is closed, so nothing is subscribed) costs nothing:
// the note is dropped, and opening the section loads fresh.
import type { HookNotice } from './hooks.ts';

export interface LiveTimers { set(fn: () => void, ms: number): unknown; clear(handle: unknown): void }
const real: LiveTimers = { set: (fn, ms) => setTimeout(fn, ms), clear: h => clearTimeout(h as ReturnType<typeof setTimeout>) };

interface Sub { kind: HookNotice['kind']; workspace(): string; reload(): void; timer: unknown }

export function createHookLive(delay = 1000, timers: LiveTimers = real) {
  const subs = new Set<Sub>();
  return {
    // subscribe: reload() runs once, delay after the last note of this kind for this workspace.
    subscribe(kind: HookNotice['kind'], workspace: () => string, reload: () => void): () => void {
      const sub: Sub = { kind, workspace, reload, timer: null };
      subs.add(sub);
      return () => { subs.delete(sub); if (sub.timer !== null) timers.clear(sub.timer); };
    },
    notice(n: HookNotice) {
      for (const sub of subs) {
        if (sub.kind !== n.kind || sub.workspace() !== n.workspaceId) continue;
        if (sub.timer !== null) timers.clear(sub.timer);
        sub.timer = timers.set(() => { sub.timer = null; sub.reload(); }, delay);
      }
    },
    subscribers: () => subs.size,
  };
}
