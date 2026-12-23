// What the Workflows tab remembers while it is open. PROTOTYPE: the texts
// start from the fixtures and live only in this page; nothing is saved.
import { create } from 'zustand';
import { fixtures } from './fixtures.ts';

export type Tab = 'canvas' | 'card' | 'text' | 'runs';
interface Wf {
  saved: Record<string, string>;
  draft: Record<string, string>;
  selected: string | null; // the open workflow; null shows the list (a phone)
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
}

const texts = Object.fromEntries(fixtures.map(f => [f.id, f.text]));
export const useWorkflows = create<Wf>((set, get) => ({
  saved: texts,
  draft: texts,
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
}));
export const edited = (s: Pick<Wf, 'saved' | 'draft'>, id: string) => s.saved[id] !== s.draft[id];
