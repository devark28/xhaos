// The canvas: the workflow's text drawn as a graph with React Flow (nodes,
// edges, pan and zoom) and dagre (where the nodes go). It holds no facts of
// its own: nodes and edges are rebuilt from the text on every change, nothing
// can be dragged, and the only thing it remembers is the viewport (pan and
// zoom), which is not part of the workflow. Editing happens in the card's
// parameters and the text; both write the text.
import { memo, useEffect, useMemo, useRef } from 'react';
import { Controls, Handle, MarkerType, Position, ReactFlow, ReactFlowProvider, useReactFlow, type Edge, type Node, type NodeProps } from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import * as stylex from '@stylexjs/stylex';
import { colors, breakpoints } from './theme/tokens.stylex.ts';
import { useNarrow } from './narrow.ts';
import { CardFace, type CardState } from './WorkflowCard.tsx';
import { graphOf, NODE_H, NODE_W } from '../workflows/graph.ts';
import type { Card, Parsed } from '../workflows/model.ts';

interface Data extends Record<string, unknown> { card: Card; selected: boolean; problems: number; state?: CardState; failure?: boolean; onPick(id: string): void }
type CardNodeType = Node<Data, 'card'>;

const CardNode = memo(function CardNode({ data }: NodeProps<CardNodeType>) {
  const { card, selected, problems, state, failure, onPick } = data;
  return (
    <div {...stylex.props(c.wrap)}>
      {failure && <span {...stylex.props(c.label)}>If the run fails or is stopped</span>}
      <Handle type="target" position={Position.Top} id="in" isConnectable={false} style={hidden} />
      <Handle type="source" position={Position.Bottom} id="out" isConnectable={false} style={hidden} />
      <Handle type="target" position={Position.Right} id="loop-in" isConnectable={false} style={hidden} />
      <Handle type="source" position={Position.Right} id="loop-out" isConnectable={false} style={hidden} />
      <CardFace card={card} selected={selected} problems={problems} state={state} onPick={onPick} />
    </div>
  );
});
const hidden = { opacity: 0, pointerEvents: 'none' as const };
const nodeTypes = { card: CardNode };

function Inner({ parsed, states, selected, problems, onPick }: { parsed: Parsed; states?: Record<string, CardState>; selected: string | null; problems: Map<string, number>; onPick(id: string | null): void }) {
  const narrow = useNarrow();
  const flow = useReactFlow();
  const box = useRef<HTMLDivElement>(null);
  const graph = useMemo(() => (parsed.workflow ? graphOf(parsed.workflow) : null), [parsed.workflow]);
  const nodes = useMemo<CardNodeType[]>(() => (graph?.nodes ?? []).map(n => ({
    id: n.id, type: 'card', position: { x: n.x, y: n.y }, width: NODE_W, height: NODE_H[n.card.kind], draggable: false, selectable: false, focusable: false, style: { pointerEvents: 'all' as const }, // nodes are not interactive for React Flow, so it would let clicks through to the pane: the card's own buttons need them
    data: { card: n.card, selected: selected === n.card.id, problems: problems.get(n.card.id) ?? 0, state: states?.[n.card.id], failure: n.failure, onPick },
  })), [graph, selected, problems, states, onPick]);
  const edges = useMemo<Edge[]>(() => (graph?.edges ?? []).map(e => ({
    id: e.id, source: e.from, target: e.to,
    sourceHandle: e.back ? 'loop-out' : 'out', targetHandle: e.back ? 'loop-in' : 'in',
    type: e.back ? 'default' : 'smoothstep', pathOptions: e.back ? undefined : { borderRadius: 3 },
    markerEnd: { type: MarkerType.ArrowClosed, width: 12, height: 12 }, focusable: false, selectable: false,
    style: { strokeDasharray: e.back ? '5 4' : e.kind === 'event' ? '2 3' : undefined },
    data: { back: e.back, kind: e.kind },
  })), [graph]);

  // Fit when another workflow (or another set of cards) shows, not on every edit: the owner's pan and zoom stay.
  const shape = graph ? graph.nodes.map(n => n.id).join(',') : '';
  useEffect(() => {
    const el = box.current;
    if (!el || !graph) return;
    const fit = () => {
      const { width } = el.getBoundingClientRect();
      if (!width) return;
      // Fit the width (a tall workflow scrolls by panning); never smaller than 0.45 (0.5 on a phone), where text stops being readable.
      const zoom = Math.min(1, Math.max(narrow ? 0.5 : 0.45, (width - 16) / graph.width));
      const x = Math.max(8, (width - graph.width * zoom) / 2);
      void flow.setViewport({ x, y: 8, zoom });
    };
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    // The first size is known; after that a resize (a phone turning) refits only until you move the canvas yourself.
    const stop = () => ro.disconnect();
    el.addEventListener('wheel', stop, { once: true }); el.addEventListener('pointerdown', stop, { once: true });
    return () => { ro.disconnect(); el.removeEventListener('wheel', stop); el.removeEventListener('pointerdown', stop); };
  }, [shape, narrow]); // eslint-disable-line react-hooks/exhaustive-deps

  return (
    <div ref={box} data-canvas-box {...stylex.props(c.fill)}>
      <ReactFlow nodes={nodes} edges={edges} nodeTypes={nodeTypes} minZoom={0.3} maxZoom={1.5}
        nodesDraggable={false} nodesConnectable={false} elementsSelectable={false} nodesFocusable={false} edgesFocusable={false}
        panOnScroll zoomOnScroll={false} zoomOnDoubleClick={false} onPaneClick={() => onPick(null)}>
        <Controls showInteractive={false} position="bottom-left" fitViewOptions={{ padding: 0.08, maxZoom: 1 }} />
      </ReactFlow>
    </div>
  );
}

export type { CardState };
export function Canvas({ id, parsed, states, selected, onPick, height }: { id?: string; parsed: Parsed; states?: Record<string, CardState>; selected: string | null; onPick(id: string | null): void; height?: number }) {
  const problems = useMemo(() => {
    const byCard = new Map<string, number>();
    for (const p of parsed.problems) if (p.card && p.level === 'error') byCard.set(p.card, (byCard.get(p.card) ?? 0) + 1);
    return byCard;
  }, [parsed]);
  if (!parsed.workflow) return <div style={{ padding: 8 }}><p data-canvas-empty {...stylex.props(c.empty)}>The text can not be read, so there is nothing to draw. The Text tab says where it breaks.</p></div>;
  return (
    <div data-canvas={id} {...stylex.props(c.pane)} style={height ? { height, flexShrink: 0 } : undefined}>
      <ReactFlowProvider><Inner parsed={parsed} states={states} selected={selected} problems={problems} onPick={onPick} /></ReactFlowProvider>
    </div>
  );
}

const c = stylex.create({
  pane: { position: 'relative', minWidth: 0, minHeight: { default: 260, [breakpoints.narrow]: 380 }, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineFaint, borderRadius: 4, overflow: 'hidden', backgroundColor: colors.sunken },
  // React Flow's own colours come from these variables: ours, so it follows the theme and the accent.
  fill: {
    position: 'absolute', inset: 0,
    '--xy-edge-stroke': colors.lineBright,
    '--xy-edge-stroke-width': '1.3',
    '--xy-background-color': 'transparent',
    '--xy-controls-button-background-color': colors.raised,
    '--xy-controls-button-background-color-hover': colors.hover,
    '--xy-controls-button-color': colors.textMuted,
    '--xy-controls-button-color-hover': colors.textStrong,
    '--xy-controls-button-border-color': colors.line,
    '--xy-controls-box-shadow': 'none',
    '--xy-attribution-background-color': 'transparent',
  },
  empty: { margin: 0, color: colors.textDim, fontSize: 11, lineHeight: 1.5 },
  wrap: { position: 'relative', width: 236 }, // = NODE_W (graph.ts): StyleX needs a literal here,
  label: { position: 'absolute', left: 0, right: 0, top: -17, textAlign: 'center', fontSize: 9, color: colors.textFaint, textTransform: 'uppercase', letterSpacing: '0.06em' },
});
