// Where the page runs on the Xhaos server, the Workflows tab and its panel read
// the server's workflows and runs (workflows/store.ts); without a server they
// stay the prototype on its fixtures. Both mount this; the second is a no-op.
import { useEffect } from 'react';
import { call, connected } from './state/backend.ts';
import { toast, useApp } from './state/store.ts';
import { useWorkflows } from '../workflows/store.ts';

const REFRESH_MS = 3000;

export function useWorkflowsLive() {
  const ws = useApp(s => s.active);
  useEffect(() => {
    if (!connected()) return;
    const store = useWorkflows.getState();
    void store.connect({ call, ws, say: text => toast(text) });
    // Runs start from events nobody tells the page about: look again now and then.
    const timer = setInterval(() => { if (!document.hidden) void useWorkflows.getState().refresh(); }, REFRESH_MS);
    return () => clearInterval(timer);
  }, [ws]);
}
