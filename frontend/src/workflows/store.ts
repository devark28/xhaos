// What the Workflows tab remembers while it is open. PROTOTYPE: the texts
// start from the fixtures and live only in this page; nothing is saved.
// The list in the right panel and the page in the main panel read this one
// store, so a rename in the list shows in the page's heading at once.
import { create } from 'zustand';
import { fixtures } from './fixtures.ts';
import { parseWorkflow } from './model.ts';
import { setRoot } from './edit.ts';

export type Engine = 'flow' | 'own';
export type Tab = 'canvas' | 'card' | 'text' | 'runs';
interface Wf {
  order: string[]; // the workflows' ids, as listed
  saved: Record<string, string>;
  draft: Record<string, string>;
  engine: Engine; // which canvas draws the graph (only while the two are compared)
  setEngine(e: Engine): void;
  selected: string | null; // the open workflow; null: none
  card: string | null;
  tab: Tab;
  runId: string | null;
  open(id: string | null, tab?: Tab): void;
  pick(card: string | null, narrow?: boolean): void;
  setTab(tab: Tab): void;
  setDraft(id: string, text: string): void;
  save(id: string): void;
  revert(id: string): void;
  openRun(workflow: string, run: string | null): void;
  setEnabled(id: string, enabled: boolean): void;
  rename(id: string, name: string): void;
  duplicate(id: string): string;
  remove(id: string): void;
  create(): string;
}

const texts = Object.fromEntries(fixtures.map(f => [f.id, f.text]));
const nameOf = (text: string) => parseWorkflow(text).workflow?.name ?? '';
// Both copies change together: switching a workflow on or off is not an edit waiting to be saved.
const both = (s: Wf, id: string, change: (text: string) => string) => ({ saved: { ...s.saved, [id]: change(s.saved[id]) }, draft: { ...s.draft, [id]: change(s.draft[id]) } });

// A new workflow starts switched off, with one event, one trigger and one action to change.
const blank = (id: string) => `workflow: ${id}
name: New workflow
description: Tells you when an agent completes a turn. Change the cards, then switch it on.
enabled: false
events:
  done:
    type: agent.completed
triggers:
  start:
    event: done
actions:
  tell:
    type: notify
    after: start
    with:
      message: "\${trigger.agent.title} finished."
`;

export const useWorkflows = create<Wf>((set, get) => ({
  order: fixtures.map(f => f.id),
  saved: texts,
  draft: texts,
  engine: typeof location !== 'undefined' && new URLSearchParams(location.search).get('canvas') === 'own' ? 'own' : 'flow',
  setEngine: engine => set({ engine }),
  selected: null,
  card: null,
  tab: 'canvas',
  runId: null,
  open: (id, tab = 'canvas') => set({ selected: id, card: null, tab, runId: null }),
  pick: (card, narrow) => set({ card, ...(card && narrow ? { tab: 'card' as Tab } : {}) }),
  setTab: tab => set({ tab }),
  setDraft: (id, text) => set(s => ({ draft: { ...s.draft, [id]: text } })),
  save: id => set(s => ({ saved: { ...s.saved, [id]: s.draft[id] } })),
  revert: id => set(s => ({ draft: { ...s.draft, [id]: s.saved[id] }, card: null })),
  openRun: (workflow, run) => set({ selected: workflow, tab: 'runs', runId: run, card: null }),
  setEnabled: (id, enabled) => set(s => both(s, id, t => setRoot(t, 'enabled', enabled))),
  rename: (id, name) => set(s => both(s, id, t => setRoot(t, 'name', name.trim() || nameOf(t)))),
  // A copy starts switched off, so it cannot start runs before you have read it.
  duplicate: id => {
    const s = get();
    let copy = `${id}-copy`;
    for (let n = 2; s.order.includes(copy); n++) copy = `${id}-copy-${n}`;
    const change = (t: string) => setRoot(setRoot(setRoot(t, 'workflow', copy), 'name', `${nameOf(t)} (copy)`), 'enabled', false);
    const text = change(s.draft[id]);
    set({ order: [...s.order.slice(0, s.order.indexOf(id) + 1), copy, ...s.order.slice(s.order.indexOf(id) + 1)], saved: { ...s.saved, [copy]: text }, draft: { ...s.draft, [copy]: text }, selected: copy, card: null, tab: 'canvas', runId: null });
    return copy;
  },
  create: () => {
    const s = get();
    let id = 'new-workflow';
    for (let n = 2; s.order.includes(id); n++) id = `new-workflow-${n}`;
    set({ order: [...s.order, id], saved: { ...s.saved, [id]: blank(id) }, draft: { ...s.draft, [id]: blank(id) }, selected: id, card: null, tab: 'canvas', runId: null });
    return id;
  },
  remove: id => set(s => {
    const { [id]: _a, ...saved } = s.saved;
    const { [id]: _b, ...draft } = s.draft;
    const order = s.order.filter(x => x !== id);
    return { order, saved, draft, ...(s.selected === id ? { selected: order[0] ?? null, card: null, tab: 'canvas' as Tab, runId: null } : {}) };
  }),
}));
export const edited = (s: Pick<Wf, 'saved' | 'draft'>, id: string) => s.saved[id] !== s.draft[id];
