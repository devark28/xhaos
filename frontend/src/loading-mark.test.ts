import test from 'node:test';
import assert from 'node:assert/strict';
import { BLOCKS, markPlan, markTiming, restTransform, stillMark } from './ui/loading-mark.ts';

test('reduced motion: the still logo with an opacity pulse, nothing moves', () => {
  assert.equal(stillMark(true, 'full'), true);       // the system asks for it
  assert.equal(stillMark(false, 'reduce'), true);    // Appearance > Motion: reduce
  assert.equal(stillMark(false, 'full'), false);
  const plan = markPlan(true);
  assert.equal(plan.length, 1);
  assert.equal(plan[0].target, 'mark');
  for (const frame of plan[0].keyframes) assert.deepEqual(Object.keys(frame), ['opacity']);
});

test('the full motion animates only transform and opacity, and every loop starts and ends on the logo', () => {
  const plan = markPlan(false);
  assert.equal(plan.length, BLOCKS.length + 1); // every block, and the floor
  for (const p of plan) {
    for (const frame of p.keyframes) for (const key of Object.keys(frame)) assert.ok(['offset', 'transform', 'opacity'].includes(key), key);
    assert.equal(p.options.iterations, Infinity);
    if (typeof p.target !== 'number') continue;
    const frames = p.keyframes;
    assert.equal(frames[0].transform, restTransform(p.target));
    assert.equal(frames[frames.length - 1].transform, restTransform(p.target));
  }
  const floor = plan.find(p => p.target === 'floor')!.keyframes;
  assert.equal(floor[0].opacity, 0);
  assert.equal(floor[floor.length - 1].opacity, 0);
});

test('the heap rests before the climb, and the logo rests for at least 0.8 s a cycle', () => {
  const { T, fallEnd, RISE, riseEnd } = markTiming();
  assert.ok(RISE - fallEnd >= 0.5);
  assert.ok(T >= 4 && T <= 5.5, String(T));
  assert.ok(0.9 + (T - riseEnd) >= 0.8); // 0.9 s at the start of the cycle, plus the settle at its end
});
