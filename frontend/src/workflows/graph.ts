// Where each part goes on the canvas. The text says what follows what (`then`
// and `after`); this derives the graph from it and lets dagre place the
// nodes. There is no layout to store and nothing to drift from the text: edit
// the text and the same call draws the new graph.
import dagre from '@dagrejs/dagre';
import { partRef, refList, type Part, type Workflow } from './model.ts';

export const NODE_W = 236;
export const NODE_H = { event: 66, action: 100 } as const;

export interface GNode {
  id: string; // the part's reference: events.<id> or actions.<id>
  part: Part;
  x: number; // top-left corner
  y: number;
  failure?: boolean; // the workflow's `on_fail` action, set apart below the rest
}
// 'event': an action that names an event entry in `after`; 'start': an action nothing points at, run for every event entry; 'after': one action follows another.
export interface GEdge { id: string; from: string; to: string; kind: 'after' | 'event' | 'start'; back: boolean } // back: a loop returns to an action above
export interface Graph { nodes: GNode[]; edges: GEdge[]; width: number; height: number }

export function graphOf(w: Workflow): Graph {
  const byRef = new Map(w.parts.map(p => [partRef(p), p]));
  const events = w.parts.filter(p => p.kind === 'event');
  const actions = w.parts.filter(p => p.kind === 'action');
  const onFail = w.onFail && byRef.has(`actions.${w.onFail}`) ? `actions.${w.onFail}` : undefined;
  const isAction = (ref: string) => ref.startsWith('actions.') && byRef.has(ref);

  // The edges are the union of every `after` and every `then`, duplicates merged.
  const before = new Map<string, string[]>(actions.map(a => [partRef(a), []]));
  const add = (from: string, to: string) => {
    const list = before.get(to);
    if (list && from !== to && byRef.has(from) && !list.includes(from)) list.push(from);
  };
  for (const a of actions) for (const r of refList(a.data.after)) add(`${r.kind}s.${r.id}`, partRef(a));
  for (const a of actions) for (const r of refList(a.data.then)) if (r.kind === 'action') add(partRef(a), `actions.${r.id}`);
  const hasIn = new Set<string>();
  for (const list of before.values()) for (const f of list) hasIn.add(f);
  const entries = actions.map(partRef).filter(r => !(before.get(r) ?? []).length && r !== onFail);
  const eventRefs = events.map(partRef);

  const succ = new Map<string, string[]>([...byRef.keys()].map(k => [k, []]));
  for (const [to, list] of before) for (const f of list) succ.get(f)?.push(to);

  // Edges that return to an action still being walked are loops: layout ignores them and the canvas draws them beside the cards.
  const back = new Set<string>();
  const state = new Map<string, 'on' | 'done'>();
  const walk = (ref: string) => {
    state.set(ref, 'on');
    for (const next of succ.get(ref) ?? []) {
      if (state.get(next) === 'on') back.add(`${ref}>${next}`);
      else if (!state.has(next)) walk(next);
    }
    state.set(ref, 'done');
  };
  [...eventRefs, ...entries].forEach(r => { if (!state.has(r)) walk(r); });
  actions.map(partRef).forEach(r => { if (!state.has(r) && r !== onFail) walk(r); });

  const nodes: { id: string; part: Part }[] = [];
  const edges: GEdge[] = [];
  for (const e of events) nodes.push({ id: partRef(e), part: e });
  for (const a of actions) {
    const ref = partRef(a);
    if (ref === onFail) continue;
    nodes.push({ id: ref, part: a });
    for (const f of before.get(ref) ?? []) {
      if (f === onFail) continue;
      edges.push({ id: `${f}>${ref}`, from: f, to: ref, kind: f.startsWith('events.') ? 'event' : 'after', back: back.has(`${f}>${ref}`) });
    }
    if (entries.includes(ref)) for (const ev of eventRefs) edges.push({ id: `${ev}>${ref}`, from: ev, to: ref, kind: 'start', back: false });
  }

  const g = new dagre.graphlib.Graph();
  g.setGraph({ rankdir: 'TB', nodesep: 34, ranksep: 46, marginx: 8, marginy: 8, ranker: 'network-simplex' });
  g.setDefaultEdgeLabel(() => ({}));
  for (const n of nodes) g.setNode(n.id, { width: NODE_W, height: NODE_H[n.part.kind] });
  for (const e of edges) if (!e.back) g.setEdge(e.from, e.to);
  dagre.layout(g);

  const placed: GNode[] = nodes.map(n => {
    const p = g.node(n.id);
    return { ...n, x: Math.round(p.x - NODE_W / 2), y: Math.round(p.y - NODE_H[n.part.kind] / 2) };
  });
  const width = Math.max(0, ...placed.map(n => n.x + NODE_W));
  let bottom = Math.max(0, ...placed.map(n => n.y + NODE_H[n.part.kind]));
  if (onFail && isAction(onFail)) {
    const part = byRef.get(onFail)!;
    const left = Math.min(...placed.map(n => n.x));
    placed.push({ id: onFail, part, x: Math.round(left + (width - left - NODE_W) / 2), y: bottom + 64, failure: true });
    bottom += 64 + NODE_H.action;
  }
  return { nodes: placed, edges, width: width + 8, height: bottom + 8 };
}
