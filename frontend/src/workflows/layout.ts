// Where each card goes on the canvas. The text says what follows what
// (`after`, a trigger's `event`); the canvas only derives rows from it, so
// there is no layout to store and nothing to drift from the text.
import { toList, type Card, type Workflow } from './model.ts';

export interface Cell { card: Card; event?: Card } // a trigger sits under its event
export interface Row { layer: number; cells: Cell[]; failure?: boolean }
export interface Edge { from: string; to: string; kind: 'after' | 'event'; back?: boolean } // back: a loop
export interface Layout { rows: Row[]; edges: Edge[] }

export function layoutOf(w: Workflow): Layout {
  const byId = new Map(w.cards.map(c => [c.id, c]));
  const flow = w.cards.filter(c => c.kind !== 'event');
  const onFail = w.onFail && byId.get(w.onFail)?.kind === 'action' && !toList(byId.get(w.onFail)!.data.after).length ? w.onFail : undefined;
  const preds = new Map(flow.map(c => [c.id, toList(c.data.after).filter(a => flow.some(f => f.id === a) && a !== c.id)]));
  const succ = new Map(flow.map(c => [c.id, [] as string[]]));
  for (const [id, list] of preds) for (const p of list) succ.get(p)!.push(id);

  // Edges that return to a card still being walked are loops: they do not count when placing rows.
  const back = new Set<string>();
  const state = new Map<string, 'on' | 'done'>();
  const walk = (id: string) => {
    state.set(id, 'on');
    for (const s of succ.get(id) ?? []) {
      if (state.get(s) === 'on') back.add(`${id}>${s}`);
      else if (!state.has(s)) walk(s);
    }
    state.set(id, 'done');
  };
  flow.filter(c => c.kind === 'trigger' && !toList(c.data.after).length).forEach(c => { if (!state.has(c.id)) walk(c.id); });
  flow.forEach(c => { if (!state.has(c.id) && c.id !== onFail) walk(c.id); });

  const layer = new Map<string, number>();
  const depth = (id: string, seen: string[] = []): number => {
    if (layer.has(id)) return layer.get(id)!;
    if (seen.includes(id)) return 0;
    const ps = (preds.get(id) ?? []).filter(p => !back.has(`${p}>${id}`));
    const d = ps.length ? Math.max(...ps.map(p => depth(p, [...seen, id]))) + 1 : 0;
    layer.set(id, d);
    return d;
  };
  flow.filter(c => c.id !== onFail).forEach(c => depth(c.id));

  const rows = new Map<number, Row>();
  for (const c of flow) {
    if (c.id === onFail) continue;
    const n = layer.get(c.id) ?? 0;
    if (!rows.has(n)) rows.set(n, { layer: n, cells: [] });
    const ev = c.kind === 'trigger' ? byId.get(String(c.data.event)) : undefined;
    rows.get(n)!.cells.push({ card: c, event: ev?.kind === 'event' ? ev : undefined });
  }
  const list = [...rows.values()].sort((a, b) => a.layer - b.layer);
  if (onFail) list.push({ layer: (list.at(-1)?.layer ?? -1) + 1, cells: [{ card: byId.get(onFail)! }], failure: true });

  const edges: Edge[] = [];
  for (const c of flow) {
    if (c.kind === 'trigger' && byId.get(String(c.data.event))?.kind === 'event') edges.push({ from: String(c.data.event), to: c.id, kind: 'event' });
    for (const p of preds.get(c.id) ?? []) edges.push({ from: p, to: c.id, kind: 'after', back: back.has(`${p}>${c.id}`) });
  }
  return { rows: list, edges };
}
