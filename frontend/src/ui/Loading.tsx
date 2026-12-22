// The startup screen, until the workspace's snapshot arrives: the logo's
// blocks crumble and are hauled back (loading-mark.ts), above the status line.
import { useEffect, useRef } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors, fonts } from './theme/tokens.stylex.ts';
import { BLOCKS, BOX, SIDE, FLOOR_WIDTH, floorTransform, restTransform, markPlan, stillMark } from './loading-mark.ts';

export function Loading({ name }: { name: string }) {
  const mark = useRef<HTMLDivElement>(null);
  // After the first paint: the still logo shows at once (every cycle starts
  // on it), and building the keyframes (~20 ms, once) never delays the page.
  useEffect(() => {
    const root = mark.current;
    if (!root?.animate) return; // no Web Animations: the logo stays still
    const still = stillMark(matchMedia('(prefers-reduced-motion: reduce)').matches, document.documentElement.dataset.motion);
    const blocks = root.querySelectorAll<HTMLElement>('[data-block]');
    const floor = root.querySelector<HTMLElement>('[data-floor]');
    const running = markPlan(still).map(p => (p.target === 'mark' ? root : p.target === 'floor' ? floor : blocks[p.target])?.animate(p.keyframes, p.options));
    return () => running.forEach(a => a?.cancel());
  }, []);
  return (
    <div {...stylex.props(s.page)}>
      <div ref={mark} id="loading-mark" aria-hidden="true" {...stylex.props(s.mark)} style={{ width: BOX.width, height: BOX.height }}>
        <i data-floor {...stylex.props(s.floor)} style={{ width: FLOOR_WIDTH, transform: floorTransform }} />
        {BLOCKS.map((b, i) => <i key={i} data-block {...stylex.props(s.block, b[3] ? s.h : s.x)} style={{ width: SIDE, height: SIDE, transform: restTransform(i) }} />)}
      </div>
      <p id="loading" role="status" {...stylex.props(s.status)}>Loading {name}…</p>
    </div>
  );
}

const s = stylex.create({
  page: {
    height: 'calc(100dvh / var(--x-zoom, 1))', // the app is zoomed by the text size setting
    display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', gap: 18,
    backgroundColor: colors.bg,
  },
  mark: { position: 'relative', flexShrink: 0 },
  block: { position: 'absolute', left: 0, top: 0, borderRadius: 0.72, willChange: 'transform' },
  x: { backgroundColor: colors.textStrong }, // the two tones of the header's "xh"
  h: { backgroundColor: colors.textMuted },
  floor: { position: 'absolute', left: 0, top: 0, height: 1, opacity: 0, backgroundColor: colors.textMuted, willChange: 'opacity' },
  status: { margin: 0, fontFamily: fonts.mono, fontSize: 12, color: colors.textFaint },
});
