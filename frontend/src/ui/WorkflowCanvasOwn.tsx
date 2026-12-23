// The hand-built canvas, kept only for the comparison (docs/workflows-design.md
// §6.3): the same cards in rows (workflows/layout.ts), edges drawn as SVG from
// the cards' measured positions, and the pan and zoom a big workflow needs.
import { useLayoutEffect, useMemo, useRef, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors, breakpoints } from './theme/tokens.stylex.ts';
import { CardFace, type CardState } from './WorkflowCard.tsx';
import { layoutOf, type Edge } from '../workflows/layout.ts';
import type { Parsed } from '../workflows/model.ts';

interface Path { d: string; back: boolean; kind: Edge['kind']; key: string }
interface View { x: number; y: number; z: number }
const clamp = (v: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, v));

export function CanvasOwn({ id, parsed, states, selected, onPick, height }: { id?: string; parsed: Parsed; states?: Record<string, CardState>; selected: string | null; onPick(id: string | null): void; height?: number }) {
  const w = parsed.workflow;
  const layout = useMemo(() => (w ? layoutOf(w) : null), [w]);
  const pane = useRef<HTMLDivElement>(null);
  const box = useRef<HTMLDivElement>(null);
  const els = useRef(new Map<string, HTMLElement>());
  const view = useRef<View>({ x: 0, y: 8, z: 1 });
  const [paths, setPaths] = useState<Path[]>([]);
  const [size, setSize] = useState({ w: 0, h: 0 });
  const problems = useMemo(() => {
    const byCard = new Map<string, number>();
    for (const p of parsed.problems) if (p.card && p.level === 'error') byCard.set(p.card, (byCard.get(p.card) ?? 0) + 1);
    return byCard;
  }, [parsed]);

  // Edges: where each card is, in the box's own (unzoomed) coordinates.
  useLayoutEffect(() => {
    if (!layout || !box.current) return;
    const root = box.current;
    const at = (key: string) => {
      const el = els.current.get(key);
      if (!el) return null;
      let l = 0, t = 0, n: HTMLElement | null = el;
      while (n && n !== root) { l += n.offsetLeft; t += n.offsetTop; n = n.offsetParent as HTMLElement | null; }
      return { l, r: l + el.offsetWidth, t, b: t + el.offsetHeight };
    };
    let loop = 0;
    const next: Path[] = [];
    for (const e of layout.edges) {
      const from = at(e.kind === 'event' ? `${e.from}@${e.to}` : e.from), to = at(e.to);
      if (!from || !to) continue;
      const key = `${e.from}>${e.to}`;
      if (!e.back && to.t > from.b - 1) {
        const x1 = (from.l + from.r) / 2, y1 = from.b, x2 = (to.l + to.r) / 2, y2 = to.t, m = Math.max(10, (y2 - y1) / 2);
        next.push({ key, kind: e.kind, back: false, d: `M${x1} ${y1} C${x1} ${y1 + m} ${x2} ${y2 - m} ${x2} ${y2 - 1}` });
      } else {
        const ym1 = (from.t + from.b) / 2, ym2 = (to.t + to.b) / 2, xo = Math.max(from.r, to.r) + 14 + loop++ * 8;
        next.push({ key, kind: e.kind, back: true, d: `M${from.r} ${ym1} C${xo} ${ym1} ${xo} ${ym2} ${to.r + 1} ${ym2}` });
      }
    }
    setPaths(next);
    setSize({ w: root.scrollWidth, h: root.scrollHeight });
  }, [layout, states]);

  // Pan and zoom: the transform is written straight to the element, so a drag or a wheel turn re-renders nothing.
  const apply = () => { const v = view.current; if (box.current) box.current.style.transform = `translate(${v.x}px, ${v.y}px) scale(${v.z})`; };
  const fit = () => {
    const p = pane.current, b = box.current;
    if (!p || !b) return;
    const z = clamp(Math.min(1, p.clientWidth / (b.offsetWidth + 16)), 0.6, 1);
    view.current = { x: Math.max(8, (p.clientWidth - b.offsetWidth * z) / 2), y: 8, z };
    apply();
  };
  useLayoutEffect(() => { fit(); }, [layout?.rows.length]); // eslint-disable-line react-hooks/exhaustive-deps
  useLayoutEffect(() => {
    const p = pane.current;
    if (!p) return;
    const zoomAt = (cx: number, cy: number, z2: number) => {
      const v = view.current, z = clamp(z2, 0.3, 1.5), k = z / v.z;
      view.current = { x: cx - (cx - v.x) * k, y: cy - (cy - v.y) * k, z };
      apply();
    };
    const wheel = (e: WheelEvent) => {
      e.preventDefault();
      const r = p.getBoundingClientRect();
      if (e.ctrlKey || e.metaKey) zoomAt(e.clientX - r.left, e.clientY - r.top, view.current.z * Math.exp(-e.deltaY * 0.01));
      else { view.current = { ...view.current, x: view.current.x - e.deltaX, y: view.current.y - e.deltaY }; apply(); }
    };
    const pointers = new Map<number, { x: number; y: number }>();
    let moved = 0, pinch = 0;
    const down = (e: PointerEvent) => { pointers.set(e.pointerId, { x: e.clientX, y: e.clientY }); moved = 0; pinch = 0; };
    const move = (e: PointerEvent) => {
      const last = pointers.get(e.pointerId);
      if (!last) return;
      const now = { x: e.clientX, y: e.clientY };
      pointers.set(e.pointerId, now);
      moved += Math.abs(now.x - last.x) + Math.abs(now.y - last.y);
      if (moved > 4 && pointers.size === 1) { p.setPointerCapture(e.pointerId); view.current = { ...view.current, x: view.current.x + now.x - last.x, y: view.current.y + now.y - last.y }; apply(); }
      if (pointers.size === 2) {
        const [a, b] = [...pointers.values()], dist = Math.hypot(a.x - b.x, a.y - b.y), r = p.getBoundingClientRect();
        if (pinch) zoomAt((a.x + b.x) / 2 - r.left, (a.y + b.y) / 2 - r.top, view.current.z * dist / pinch);
        pinch = dist;
      }
    };
    const up = (e: PointerEvent) => { pointers.delete(e.pointerId); pinch = 0; };
    const click = (e: MouseEvent) => { if (moved > 4) { e.stopPropagation(); e.preventDefault(); } }; // the end of a drag is not a click on a card
    p.addEventListener('wheel', wheel, { passive: false });
    p.addEventListener('pointerdown', down); p.addEventListener('pointermove', move); p.addEventListener('pointerup', up); p.addEventListener('pointercancel', up);
    p.addEventListener('click', click, true);
    return () => {
      p.removeEventListener('wheel', wheel);
      p.removeEventListener('pointerdown', down); p.removeEventListener('pointermove', move); p.removeEventListener('pointerup', up); p.removeEventListener('pointercancel', up);
      p.removeEventListener('click', click, true);
    };
  }, [layout]);
  const zoomBy = (k: number) => { const p = pane.current!; const v = view.current, z = clamp(v.z * k, 0.3, 1.5), cx = p.clientWidth / 2, cy = p.clientHeight / 2; view.current = { x: cx - (cx - v.x) * z / v.z, y: cy - (cy - v.y) * z / v.z, z }; apply(); };

  if (!w || !layout) return <div style={{ padding: 8 }}><p data-canvas-empty {...stylex.props(s.empty)}>The text can not be read, so there is nothing to draw. The Text tab says where it breaks.</p></div>;
  const ref = (key: string) => (el: HTMLElement | null) => { if (el) els.current.set(key, el); else els.current.delete(key); };
  return (
    <div ref={pane} data-canvas={id} {...stylex.props(s.pane)} style={height ? { height, flexShrink: 0 } : undefined} onClick={e => { if (e.target === e.currentTarget) onPick(null); }}>
      <div ref={box} data-canvas-box {...stylex.props(s.box)}>
        <svg aria-hidden="true" width={size.w} height={size.h} {...stylex.props(s.edges)}>
          <defs><marker id="wf-arrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M1 1 9 5 1 9Z" fill="currentColor" /></marker></defs>
          {paths.map(p => <path key={p.key} d={p.d} fill="none" stroke="currentColor" strokeWidth={1.3} strokeDasharray={p.back ? '5 4' : p.kind === 'event' ? '2 3' : undefined} markerEnd="url(#wf-arrow)" data-edge={p.key} data-back={p.back || undefined} />)}
        </svg>
        {layout.rows.map(row => (
          <div key={row.layer} data-canvas-row={row.layer} {...stylex.props(s.row)}>
            {row.failure && <span {...stylex.props(s.rowLabel)}>If the run fails or is stopped</span>}
            {row.cells.map(cell => (
              <div key={cell.card.id} {...stylex.props(s.cell)}>
                {cell.event && <div ref={ref(`${cell.event.id}@${cell.card.id}`)}><CardFace card={cell.event} selected={selected === cell.event.id} problems={problems.get(cell.event.id) ?? 0} onPick={onPick} /></div>}
                <div ref={ref(cell.card.id)}><CardFace card={cell.card} selected={selected === cell.card.id} problems={problems.get(cell.card.id) ?? 0} state={states?.[cell.card.id]} onPick={onPick} /></div>
              </div>
            ))}
          </div>
        ))}
      </div>
      <div {...stylex.props(s.controls)}>
        <button type="button" aria-label="Zoom in" onClick={() => zoomBy(1.25)} {...stylex.props(s.ctl)}>+</button>
        <button type="button" aria-label="Zoom out" onClick={() => zoomBy(0.8)} {...stylex.props(s.ctl)}>−</button>
        <button type="button" aria-label="Fit" onClick={fit} {...stylex.props(s.ctl)}>⤢</button>
      </div>
    </div>
  );
}

const s = stylex.create({
  pane: { position: 'relative', minWidth: 0, minHeight: { default: 260, [breakpoints.narrow]: 380 }, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineFaint, borderRadius: 4, overflow: 'hidden', backgroundColor: colors.sunken, touchAction: 'none', cursor: 'grab' },
  box: { position: 'absolute', left: 0, top: 0, transformOrigin: '0 0', display: 'flex', flexDirection: 'column', gap: 46, paddingBlock: 6, paddingInline: 8, color: colors.lineBright },
  edges: { position: 'absolute', left: 0, top: 0, pointerEvents: 'none', overflow: 'visible' },
  row: { position: 'relative', display: 'flex', justifyContent: 'center', alignItems: 'flex-start', gap: 34, zIndex: 1 },
  rowLabel: { position: 'absolute', left: 0, right: 0, top: -17, textAlign: 'center', fontSize: 9, color: colors.textFaint, textTransform: 'uppercase', letterSpacing: '0.06em' },
  cell: { display: 'flex', flexDirection: 'column', gap: 24, width: 236, flexShrink: 0 },
  empty: { margin: 0, color: colors.textDim, fontSize: 11, lineHeight: 1.5 },
  controls: { position: 'absolute', left: 8, bottom: 8, display: 'flex', flexDirection: 'column', gap: 1, zIndex: 2 },
  ctl: { width: 26, height: 26, borderWidth: 1, borderStyle: 'solid', borderColor: colors.line, backgroundColor: { default: colors.raised, ':hover': colors.hover }, color: colors.textMuted, cursor: 'pointer', fontSize: 14, lineHeight: 1, padding: 0, fontFamily: 'inherit' },
});
