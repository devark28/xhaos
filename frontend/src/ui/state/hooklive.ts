// The page's one hook-log listener (see ../../hook-live.ts).
import { useEffect, useRef } from 'react';
import { createHookLive } from '../../hook-live.ts';
import { get } from './store.ts';
import type { HookNotice } from '../../hooks.ts';

export const hookLive = createHookLive();

// useHookLive reloads while the calling component is mounted (and enabled):
// its section is open. Closed sections hear nothing.
export function useHookLive(kind: HookNotice['kind'], reload: () => void, enabled = true) {
  const latest = useRef(reload);
  latest.current = reload;
  useEffect(() => {
    if (!enabled) return;
    return hookLive.subscribe(kind, () => get().active, () => latest.current());
  }, [kind, enabled]);
}
