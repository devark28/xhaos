// What the Workflows tab remembers while it is open. On a server (connect) the
// texts and runs are the server's; without one it is the prototype: the texts
// start from the fixtures and live only in this page; nothing is saved.
// The list in the right panel and the page in the main panel read this one
// store, so a rename in the list shows in the page's heading at once.
import { create } from 'zustand';
import { fixtures } from './fixtures.ts';
import { parseWorkflow } from './model.ts';
import { setRoot } from './edit.ts';
import { approvalText, badJson, runKey, runNumber, toRun, type ServerItem, type ServerRun, type ServerStep } from './live.ts';
import type { Run } from './fixtures.ts';

// The page's link to the server (set when it runs on one): the RPC, the
// workspace, and how to tell the owner something went wrong. Without it the
// store is the prototype: texts start from the fixtures and nothing is saved.
export interface Link { call<T = any>(service: 'workflow', method: string, ...args: unknown[]): Promise<T>; ws: string; say(text: string): void }

export type Tab = 'canvas' | 'card' | 'text' | 'runs';
interface Wf {
  order: string[]; // the workflows' ids, as listed
  saved: Record<string, string>;
  draft: Record<string, string>;
  selected: string | null; // the open workflow; null: none
  part: string | null; // the picked event entry or action (its id)
  tab: Tab;
  runId: string | null;
  open(id: string | null, tab?: Tab): void;
  pick(part: string | null, narrow?: boolean): void;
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
  // Live: the server's workflows and runs.
  live: boolean;
  ids: Record<string, number>; // slug → the server's number
  on: Record<string, boolean>; // slug → switched on (the server's switch, not the text's `enabled:`)
  runs: Record<string, Run[]>;
  approving: { id: string; text: string } | null;
  connect(link: Link): Promise<void>;
  refresh(): Promise<void>;
  approve(yes: boolean): Promise<void>;
  stopRun(workflow: string, run: string): Promise<void>;
  // The Fire button: emit custom.<name> as the owner. It says what happened, in a sentence.
  fire(type: string, data: string): Promise<{ ok: boolean; message: string }>;
  // The Run button: start this workflow by hand (its manual.run entry), with the JSON in the box as event.data.
  run(id: string, data: string): Promise<{ ok: boolean; message: string }>;
}
let link: Link | null = null;

const texts = Object.fromEntries(fixtures.map(f => [f.id, f.text]));
const nameOf = (text: string) => parseWorkflow(text).workflow?.name ?? '';
// Both copies change together: switching a workflow on or off is not an edit waiting to be saved.
const both = (s: Wf, id: string, change: (text: string) => string) => ({ saved: { ...s.saved, [id]: change(s.saved[id]) }, draft: { ...s.draft, [id]: change(s.draft[id]) } });

// A new workflow starts switched off, with one event entry and one action to change.
const blank = (id: string) => `workflow: ${id}
name: New workflow
description: Tells you when an agent completes a turn. Change the event or the action, then switch it on.
enabled: false
events:
  agent_finished:
    type: agent.completed
    concurrency: { key: "\${event.agent.id}", on_conflict: skip }
actions:
  notify_owner:
    type: notify
    with:
      message: "\${event.agent.title} finished."
      link: \${event.agent.id}
`;

const say = (e: unknown) => link?.say(e instanceof Error ? e.message : typeof e === 'string' ? e : String(e));
const unsaved = (s: Pick<Wf, 'saved'>, id: string) => s.saved[id] === '';

// adopt puts the server's workflows in the store. What the owner is editing stays; so do
// the new ones that were never saved (their saved text is empty).
function adopt(s: Wf, items: ServerItem[]) {
  const saved: Record<string, string> = {}, draft: Record<string, string> = {}, ids: Record<string, number> = {}, on: Record<string, boolean> = {};
  const order: string[] = [];
  for (const it of items) {
    const clean = s.saved[it.slug] === undefined || s.saved[it.slug] === s.draft[it.slug];
    saved[it.slug] = it.text; draft[it.slug] = clean ? it.text : s.draft[it.slug];
    ids[it.slug] = it.id; on[it.slug] = it.enabled; order.push(it.slug);
  }
  for (const id of s.order) if (!order.includes(id) && unsaved(s, id)) { order.push(id); saved[id] = ''; draft[id] = s.draft[id]; }
  return { order, saved, draft, ids, on };
}

export const useWorkflows = create<Wf>((set, get) => {
  // keep: after a save the text may name another workflow (its `workflow:` line is its id).
  const keep = (id: string, it: ServerItem) => set(s => {
    const swap = <T,>(m: Record<string, T>) => { const { [id]: v, ...rest } = m; return id === it.slug ? m : v === undefined ? rest : { ...rest, [it.slug]: v }; };
    const order = s.order.map(x => (x === id ? it.slug : x));
    return {
      order, saved: { ...swap(s.saved), [it.slug]: it.text }, draft: { ...swap(s.draft), [it.slug]: it.text },
      ids: { ...swap(s.ids), [it.slug]: it.id }, on: { ...swap(s.on), [it.slug]: it.enabled }, runs: swap(s.runs),
      selected: s.selected === id ? it.slug : s.selected,
    };
  });
  const persist = async (id: string, text: string) => {
    if (!link) return null;
    try {
      const it = await link.call<ServerItem>('workflow', 'Save', { workspaceId: link.ws, id: get().ids[id] ?? 0, text });
      keep(id, it);
      return it;
    } catch (e) { say(e); return null; }
  };
  const serverItem = async (id: string) => {
    const list = await link!.call<ServerItem[]>('workflow', 'Workflows', link!.ws);
    return list.find(x => x.slug === id);
  };
  const adoptItem = (it: ServerItem) => set(s => ({ on: { ...s.on, [it.slug]: it.enabled }, saved: s.saved[it.slug] === s.draft[it.slug] ? { ...s.saved, [it.slug]: it.text } : s.saved, draft: s.saved[it.slug] === s.draft[it.slug] ? { ...s.draft, [it.slug]: it.text } : s.draft }));
  const turn = async (id: string, enabled: boolean, approve: boolean) => {
    try { adoptItem(await link!.call<ServerItem>('workflow', 'SetEnabled', { workspaceId: link!.ws, id: get().ids[id], enabled, approve })); } catch (e) { say(e); }
  };
  return {
    order: fixtures.map(f => f.id),
    saved: texts,
    draft: texts,
    selected: null,
    part: null,
    tab: 'canvas',
    runId: null,
    live: false, ids: {}, on: {}, runs: {}, approving: null,
    open: (id, tab = 'canvas') => set({ selected: id, part: null, tab, runId: null }),
    pick: (part, narrow) => set({ part, ...(part && narrow ? { tab: 'card' as Tab } : {}) }),
    setTab: tab => set({ tab }),
    setDraft: (id, text) => set(s => ({ draft: { ...s.draft, [id]: text } })),
    save: id => { if (link) void persist(id, get().draft[id]); else set(s => ({ saved: { ...s.saved, [id]: s.draft[id] } })); },
    revert: id => set(s => ({ draft: { ...s.draft, [id]: s.saved[id] }, part: null })),
    openRun: (workflow, run) => { set({ selected: workflow, tab: 'runs', runId: run, part: null }); if (link) void get().refresh(); },
    setEnabled: (id, enabled) => {
      if (!link) { set(s => both(s, id, t => setRoot(t, 'enabled', enabled))); return; }
      void (async () => {
        const s = get();
        if (!enabled) { await turn(id, false, false); return; }
        if (s.saved[id] !== s.draft[id] || unsaved(s, id)) { say('Save your changes first, then switch it on.'); return; }
        // `enabled: false` in the text is a switch too: switching on clears it.
        if (parseWorkflow(s.saved[id]).workflow?.enabled === false && !await persist(id, setRoot(s.saved[id], 'enabled', true))) return;
        const it = await serverItem(id);
        if (!it) { say('That workflow is not on the server.'); return; }
        if (it.needsApproval?.length) { set({ approving: { id, text: approvalText(it) } }); return; }
        await turn(id, true, false);
      })();
    },
    approve: async yes => {
      const a = get().approving;
      set({ approving: null });
      if (a && yes) await turn(a.id, true, true);
    },
    rename: (id, name) => {
      if (!link) { set(s => both(s, id, t => setRoot(t, 'name', name.trim() || nameOf(t)))); return; }
      const text = setRoot(get().saved[id], 'name', name.trim() || nameOf(get().saved[id]));
      if (unsaved(get(), id)) set(s => both(s, id, () => text)); else void persist(id, text);
    },
    // A copy starts switched off, so it cannot start runs before you have read it.
    duplicate: id => {
      const s = get();
      let copy = `${id}-copy`;
      for (let n = 2; s.order.includes(copy); n++) copy = `${id}-copy-${n}`;
      const change = (t: string) => setRoot(setRoot(setRoot(t, 'workflow', copy), 'name', `${nameOf(t)} (copy)`), 'enabled', false);
      const text = change(s.draft[id]);
      // Live, the copy is not on the server until Save: its saved text is empty.
      set({ order: [...s.order.slice(0, s.order.indexOf(id) + 1), copy, ...s.order.slice(s.order.indexOf(id) + 1)], saved: { ...s.saved, [copy]: link ? '' : text }, draft: { ...s.draft, [copy]: text }, selected: copy, part: null, tab: 'canvas', runId: null });
      return copy;
    },
    create: () => {
      const s = get();
      let id = 'new-workflow';
      for (let n = 2; s.order.includes(id); n++) id = `new-workflow-${n}`;
      set({ order: [...s.order, id], saved: { ...s.saved, [id]: link ? '' : blank(id) }, draft: { ...s.draft, [id]: blank(id) }, selected: id, part: null, tab: 'canvas', runId: null });
      return id;
    },
    remove: id => {
      const drop = () => set(s => {
        const { [id]: _a, ...saved } = s.saved;
        const { [id]: _b, ...draft } = s.draft;
        const order = s.order.filter(x => x !== id);
        return { order, saved, draft, ...(s.selected === id ? { selected: order[0] ?? null, part: null, tab: 'canvas' as Tab, runId: null } : {}) };
      });
      const n = get().ids[id];
      if (!link || !n) { drop(); return; }
      void link.call('workflow', 'Delete', link.ws, n).then(drop, say);
    },
    connect: async l => {
      const same = link?.ws === l.ws && get().live;
      link = l;
      if (same) { await get().refresh(); return; }
      set({ live: true, order: [], saved: {}, draft: {}, ids: {}, on: {}, runs: {}, selected: null, part: null, runId: null });
      await get().refresh();
    },
    refresh: async () => {
      if (!link) return;
      const l = link;
      try {
        const [items, runs] = await Promise.all([
          l.call<ServerItem[]>('workflow', 'Workflows', l.ws),
          l.call<ServerRun[]>('workflow', 'Runs', { workspaceId: l.ws, limit: 200 }),
        ]);
        const byWorkflow: Record<string, Run[]> = {};
        const held = get().runs;
        for (const r of runs) {
          const had = Object.values(held).flat().find(x => x.id === runKey(r.id));
          (byWorkflow[r.slug] ??= []).push({ ...toRun(r), steps: had?.steps ?? [] });
        }
        set(s => ({ ...adopt(s, items), runs: byWorkflow }));
        // The open run's steps (a list of runs carries none).
        const open = get().runId;
        if (open) {
          const d = await l.call<{ run: ServerRun; steps: ServerStep[] }>('workflow', 'RunDetail', l.ws, runNumber(open));
          const full = toRun(d.run, d.steps);
          set(s => ({ runs: { ...s.runs, [full.workflow]: (s.runs[full.workflow] ?? []).map(r => (r.id === full.id ? full : r)) } }));
        }
      } catch (e) { say(e); }
    },
    stopRun: async (_workflow, run) => {
      if (!link) return;
      try { await link.call('workflow', 'Stop', link.ws, runNumber(run)); } catch (e) { say(e); }
      await get().refresh();
    },
    run: async (id, data) => {
      if (!link) return { ok: false, message: 'Running a workflow needs the Xhaos server; this page is only the prototype.' };
      const bad = badJson(data);
      if (bad) return { ok: false, message: bad };
      const s = get();
      if (s.ids[id] == null) return { ok: false, message: 'That workflow is not on the server.' };
      // The server runs what is saved; running a draft would run something else.
      if (s.saved[id] !== s.draft[id]) return { ok: false, message: 'Save your changes first: Run starts the saved workflow.' };
      try {
        const r = await link.call<{ message: string }>('workflow', 'Run', { workspaceId: link.ws, id: s.ids[id], data: data.trim() });
        void get().refresh();
        return { ok: true, message: r.message };
      } catch (e) { return { ok: false, message: e instanceof Error ? e.message : String(e) }; }
    },
    fire: async (type, data) => {
      if (!link) return { ok: false, message: 'Firing an event needs the Xhaos server; this page is only the prototype.' };
      const bad = badJson(data);
      if (bad) return { ok: false, message: bad };
      try {
        const r = await link.call<{ message: string }>('workflow', 'Fire', { workspaceId: link.ws, name: type, data: data.trim() });
        void get().refresh();
        return { ok: true, message: r.message };
      } catch (e) { return { ok: false, message: e instanceof Error ? e.message : String(e) }; }
    },
  };
});
export const edited = (s: Pick<Wf, 'saved' | 'draft'>, id: string) => s.saved[id] !== s.draft[id];
// isOn: whether a workflow is switched on. Live, that is the server's switch; in the prototype, the text's `enabled`.
export const isOn = (s: Pick<Wf, 'live' | 'on'>, id: string, textEnabled: boolean) => (s.live ? s.on[id] === true : textEnabled);
