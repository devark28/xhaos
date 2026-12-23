// Where each card goes on the canvas. The text says what follows what
// (`after`, a trigger's `event`); this derives the graph from it and lets
// dagre place the nodes. There is no layout to store and nothing to drift
// from the text: edit the text and the same call draws the new graph.
import dagre from '@dagrejs/dagre';
import { toList, type Card, type Workflow } from './model.ts';

export const NODE_W = 236;
export const NODE_H = { event: 66, trigger: 100, action: 100 } as const;

export interface GNode {
  id: string; // a card's id; an event drawn again for another trigger is `event@trigger`
  card: Card;
  x: number; // top-left corner
  y: number;
  failure?: boolean; // the workflow's `on_fail` card, set apart below the rest
}
export interface GEdge { id: string; from: string; to: string; kind: 'after' | 'event'; back: boolean } // back: a loop returns to a card above
export interface Graph { nodes: GNode[]; edges: GEdge[]; width: number; height: number }

export function graphOf(w: Workflow): Graph {
  const byId = new Map(w.cards.map(c => [c.id, c]));
  const flow = w.cards.filter(c => c.kind !== 'event');
  const onFail = w.onFail && byId.get(w.onFail)?.kind === 'action' && !toList(byId.get(w.onFail)!.data.after).length ? w.onFail : undefined;
  const preds = new Map(flow.map(c => [c.id, toList(c.data.after).filter(a => flow.some(f => f.id === a) && a !== c.id)]));
  const succ = new Map(flow.map(c => [c.id, [] as string[]]));
  for (const [id, list] of preds) for (const p of list) succ.get(p)!.push(id);

  // Edges that return to a card still being walked are loops: layout ignores them and the canvas draws them beside the cards.
  const back = new Set<string>();
  const state = new Map<string, 'on' | 'done'>();
  const walk = (id: string) => {
    state.set(id, 'on');
    for (const next of succ.get(id) ?? []) {
      if (state.get(next) === 'on') back.add(`${id}>${next}`);
      else if (!state.has(next)) walk(next);
    }
    state.set(id, 'done');
  };
  flow.filter(c => c.kind === 'trigger' && !toList(c.data.after).length).forEach(c => { if (!state.has(c.id)) walk(c.id); });
  flow.forEach(c => { if (!state.has(c.id) && c.id !== onFail) walk(c.id); });

  // An event is drawn once for each trigger that listens to it, so no edge has to cross the page.
  const nodes: { id: string; card: Card }[] = [];
  const edges: GEdge[] = [];
  const seenEvents = new Set<string>();
  for (const c of flow) {
    if (c.id === onFail) continue;
    if (c.kind === 'trigger') {
      const ev = byId.get(String(c.data.event));
      if (ev?.kind === 'event') {
        const id = `${ev.id}@${c.id}`;
        seenEvents.add(ev.id);
        nodes.push({ id, card: ev });
        edges.push({ id: `${id}>${c.id}`, from: id, to: c.id, kind: 'event', back: false });
      }
    }
    nodes.push({ id: c.id, card: c });
    for (const p of preds.get(c.id) ?? []) edges.push({ id: `${p}>${c.id}`, from: p, to: c.id, kind: 'after', back: back.has(`${p}>${c.id}`) });
  }
  for (const c of w.cards) if (c.kind === 'event' && !seenEvents.has(c.id)) nodes.push({ id: c.id, card: c }); // an event no trigger uses yet

  const g = new dagre.graphlib.Graph();
  g.setGraph({ rankdir: 'TB', nodesep: 34, ranksep: 46, marginx: 8, marginy: 8, ranker: 'network-simplex' });
  g.setDefaultEdgeLabel(() => ({}));
  for (const n of nodes) g.setNode(n.id, { width: NODE_W, height: NODE_H[n.card.kind] });
  for (const e of edges) if (!e.back) g.setEdge(e.from, e.to);
  dagre.layout(g);

  const placed: GNode[] = nodes.map(n => {
    const p = g.node(n.id);
    return { ...n, x: Math.round(p.x - NODE_W / 2), y: Math.round(p.y - NODE_H[n.card.kind] / 2) };
  });
  let width = Math.max(0, ...placed.map(n => n.x + NODE_W)), bottom = Math.max(0, ...placed.map(n => n.y + NODE_H[n.card.kind]));
  if (onFail) {
    const card = byId.get(onFail)!;
    const left = Math.min(...placed.map(n => n.x));
    placed.push({ id: onFail, card, x: Math.round(left + (width - left - NODE_W) / 2), y: bottom + 64, failure: true });
    bottom += 64 + NODE_H.action;
  }
  return { nodes: placed, edges, width: width + 8, height: bottom + 8 };
}
