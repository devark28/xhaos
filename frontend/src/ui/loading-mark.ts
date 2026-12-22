// The startup screen's mark: the "xh" logo's blocks crumble onto a floor, lie
// in a heap a moment, then are hauled back one by one into the hand-edited
// "xh" (design: concept "B, crumble, heavy lift"). Pure (no DOM), so it is
// tested; Loading.tsx plays it with the Web Animations API, animating only
// transform and opacity, so the browser runs it off the main thread.

// Every block of the logo at rest: [x, y, degrees, 1 for the h's colour],
// in block units (top-left corner, y down), from the logo's design data.
export const BLOCKS: readonly (readonly [number, number, number, number])[] = [
  [-0.36, 3, -5, 0], [1, 3, 0, 0], [1, 4, 0, 0], [2, 4, 0, 0], [2, 5, 0, 0], [3, 5, 0, 0],
  [3, 6, 0, 0], [4, 6, 0, 0], [4, 7, 0, 0], [5.349, 6.93, -5, 0], [5, 8, 0, 0], [6.05, 7.963, 10, 0],
  [5, 3, 0, 0], [6, 3, 0, 0], [4, 4, 0, 0], [5, 4, 0, 0], [4, 5, 0, 0], [2, 6, 0, 0],
  [1, 7, 0, 0], [2, 7, 0, 0], [0, 8, 0, 0], [1, 8, 0, 0], [7.662, -0.07, -15, 1], [8, 1, 0, 1],
  [8, 2, 0, 1], [8, 3, 0, 1], [8, 4, 0, 1], [8, 5, 0, 1], [8, 6, 0, 1], [8, 7, 0, 1],
  [8, 8, 0, 1], [8.731, 0, 0, 1], [9, 1, 0, 1], [9, 2, 0, 1], [9, 3, 0, 1], [9, 4, 0, 1],
  [9, 5, 0, 1], [9.349, 6, -10, 1], [9, 7, -5, 1], [9, 8, 0, 1], [10, 3, 0, 1], [10, 4, 0, 1],
  [11, 3, 0, 1], [11, 4, 0, 1], [12, 3, 0, 1], [12, 4, 0, 1], [12, 5, 0, 1], [12, 6, 0, 1],
  [12, 7, 5, 1], [12, 8, 0, 1], [13, 5, 0, 1], [13, 6.069, 5, 1], [13.07, 7.139, 15, 1], [13.1, 9.7, 0, 1],
];

export const UNIT = 9;                     // px per block: the mark is 133 px wide
export const SIDE = 0.9 * UNIT;            // a block, less the grout
export const BOX = { width: 15.4 * UNIT, height: 11.6 * UNIT };
const CX = 6.87, CY = 5.315;               // the centre of the logo's bounds
const X0 = CX - 7.7, Y0 = CY - 5.8, PAD = 0.05 * UNIT;
const FLOOR_Y = 11;                        // where the heap lies

type Pose = { x: number; y: number; deg: number };
const rest = (i: number): Pose => ({ x: BLOCKS[i][0], y: BLOCKS[i][1], deg: BLOCKS[i][2] });
export const transform = (p: Pose) =>
  `translate(${((p.x - X0) * UNIT + PAD).toFixed(2)}px, ${((p.y - Y0) * UNIT + PAD).toFixed(2)}px) rotate(${p.deg.toFixed(2)}deg)`;
export const restTransform = (i: number) => transform(rest(i));
export const floorTransform = `translate(${((CX - 9 - X0) * UNIT).toFixed(2)}px, ${((FLOOR_Y - Y0) * UNIT + PAD).toFixed(2)}px)`;
export const FLOOR_WIDTH = 18 * UNIT;

const clamp = (v: number) => Math.min(1, Math.max(0, v));
const lerp = (a: number, b: number, p: number) => a + (b - a) * p;
const sine = (p: number) => 0.5 - 0.5 * Math.cos(Math.PI * p);
const out3 = (p: number) => 1 - (1 - p) ** 3;
const rnd = (i: number, k: number) => { const v = Math.sin(i * 127.1 + k * 311.7) * 43758.5453; return v - Math.floor(v); };
// a drop of height h under gravity g, landing with two small bounces
function drop(t: number, h: number, g: number) {
  if (t <= 0) return 0;
  const t1 = Math.sqrt(2 * h / g);
  if (t < t1) return 0.5 * g * t * t;
  let v = g * t1, tt = t - t1;
  for (let k = 0; k < 2; k++) {
    v *= 0.3;
    const d = 2 * v / g;
    if (tt < d) return h - (v * tt - 0.5 * g * tt * tt);
    tt -= d;
  }
  return h;
}
const dropTime = (h: number, g: number) => { let t = Math.sqrt(2 * h / g), v = g * t; for (let k = 0; k < 2; k++) { v *= 0.3; t += 2 * v / g; } return t; };

// The motion: T seconds, starting and ending on the logo at rest.
function motion() {
  const R = 0.9, G = 80, FALL_SPREAD = 0.45, HESITATE = 0.5, R_SPREAD = 1.35;
  const N = BLOCKS.length, layers = [16, 15, 13, 10];
  const slots: { k: number; x: number; y: number; used: boolean }[] = [];
  layers.forEach((n, k) => { for (let s = 0; s < n; s++) slots.push({ k, x: CX - 0.5 - (n - 1) / 2 + s + (rnd(k * 31 + s, 5) - 0.5) * 0.12, y: FLOOR_Y - 1 - k, used: false }); });
  // the bottom blocks let go first, so the heap fills from the floor up
  const order = BLOCKS.map((_, i) => i).sort((i, j) => (BLOCKS[j][1] + rnd(j, 1) * 0.8) - (BLOCKS[i][1] + rnd(i, 1) * 0.8));
  const q: { sx: number; sy: number; h: number; delay: number; tl: number; turn: number; dr: number; dur: number }[] = [];
  order.forEach((i, rank) => {
    const [x, y, deg] = BLOCKS[i];
    let best: (typeof slots)[number] | null = null;
    for (let k = 0; k < layers.length && !best; k++) {
      for (const s of slots) if (s.k === k && !s.used && (!best || Math.abs(s.x - x) < Math.abs(best.x - x))) best = s;
    }
    best!.used = true;
    const h = Math.max(0.2, best!.y - y);
    q[i] = { sx: best!.x, sy: y + h, h, delay: rank / N * FALL_SPREAD, tl: Math.sqrt(2 * h / G),
             turn: 90 * Math.round((deg + (rnd(i, 3) - 0.5) * 220) / 90),   // lands flat
             dr: (N - 1 - rank) / (N - 1) * R_SPREAD,                        // the last to land leaves first
             dur: 0.85 + 0.03 * h };                                         // a longer haul takes a little longer
  });
  const fallEnd = Math.max(...q.map(p => R + p.delay + dropTime(p.h, G)));
  const RISE = fallEnd + HESITATE;
  const riseEnd = Math.max(...q.map(p => RISE + p.dr + p.dur));
  const T = Math.ceil((riseEnd + 0.12) * 50) / 50;
  const fOut = RISE + R_SPREAD + 0.1, fGone = Math.min(RISE + R_SPREAD + 0.6, T - 0.1);
  const floor = (t: number) => (t < R ? 0 : t < R + 0.4 ? (t - R) / 0.4 : t < fOut ? 1 : t < fGone ? 1 - (t - fOut) / (fGone - fOut) : 0) * 0.35;
  const pose = (i: number, t: number): Pose => {
    const p = q[i], b = rest(i);
    if (t < R) return b;
    const tr = t - RISE - p.dr;
    if (tr <= 0) {                                   // falling, or lying in the heap
      const tf = t - R - p.delay;
      if (tf <= 0) return b;
      const pf = clamp(tf / p.tl);
      return { x: lerp(b.x, p.sx, out3(pf)), y: b.y + drop(tf, p.h, G), deg: lerp(b.deg, p.turn, pf) };
    }
    if (tr >= p.dur) return b;
    // hauled up slowly: up first, then across; slow to start, slow to stop
    const pr = tr / p.dur, ev = sine(clamp(pr / 0.85)), eh = sine(clamp((pr - 0.25) / 0.75));
    return { x: lerp(p.sx, b.x, eh), y: lerp(p.sy, b.y, ev), deg: lerp(p.turn, b.deg, eh) };
  };
  // when each block moves: falling, then climbing (it lies still between)
  const moves = q.map(p => ({ fall: [R + p.delay, R + p.delay + dropTime(p.h, G)], rise: [RISE + p.dr, RISE + p.dr + p.dur] }));
  const floorAt = [0, R, R + 0.4, fOut, fGone, T];
  return { T, pose, floor, floorAt, moves, fallEnd, RISE, riseEnd };
}

export type Plan = { target: 'mark' | 'floor' | number; keyframes: Keyframe[]; options: KeyframeAnimationOptions };

// stillMark: the logo stays still (with a gentle opacity pulse) when the
// system asks for reduced motion or Appearance > Motion is "reduce".
export const stillMark = (systemReduce: boolean, appMotion: string | undefined) => systemReduce || appMotion === 'reduce';

let cached: Plan[] | null = null;
// markPlan: the animations to start, sampled at 60 Hz (plus both sides of each
// phase cut) into keyframes of transform and opacity only.
export function markPlan(still: boolean): Plan[] {
  if (still) return [{ target: 'mark', keyframes: [{ opacity: 1 }, { opacity: 0.55 }, { opacity: 1 }], options: { duration: 2400, iterations: Infinity, easing: 'ease-in-out' } }];
  if (cached) return cached;
  const m = motion();
  const options = { duration: m.T * 1000, iterations: Infinity };
  const frame = (i: number, t: number): Keyframe => ({ offset: t / m.T, transform: transform(m.pose(i, t)) });
  // Keyframes only while a block moves: at rest, and lying in the heap, the
  // frames either side hold it. A fall is fast (sampled at 60 Hz, so the
  // bounces stay sharp); a climb is slow and smooth (30 Hz is plenty, as the
  // browser interpolates between frames).
  const span = (i: number, [a, b]: number[], hz: number) => {
    const out = [frame(i, a)];
    for (let t = Math.ceil(a * hz) / hz; t < b; t += 1 / hz) if (t > a) out.push(frame(i, t));
    out.push(frame(i, b));
    return out;
  };
  cached = BLOCKS.map((_, i): Plan => ({ target: i, options, keyframes: [
    { offset: 0, transform: restTransform(i) }, ...span(i, m.moves[i].fall, 60), ...span(i, m.moves[i].rise, 30), { offset: 1, transform: restTransform(i) }] }));
  cached.push({ target: 'floor', options, keyframes: m.floorAt.map(t => ({ offset: t / m.T, opacity: +m.floor(t).toFixed(3) })) });
  return cached;
}

// For tests and the design notes: the cycle's timing, in seconds.
export const markTiming = () => { const { T, fallEnd, RISE, riseEnd } = motion(); return { T, fallEnd, RISE, riseEnd }; };
