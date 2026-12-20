import assert from 'node:assert/strict';
import { test } from 'node:test';
import { imagesOf, learnedNote, sendsImages, shortDate } from './image-setting.ts';

test('a model never seen is on auto with nothing learned', () => {
  const images = imagesOf({}, 'm');
  assert.deepEqual(images, { setting: 'auto', learned: undefined, learnedAt: undefined });
  assert.equal(learnedNote(images), '');
  assert.equal(sendsImages(images), true);
});

test('an unknown setting from the server reads as auto', () => {
  assert.equal(imagesOf({ images: { m: { setting: 'maybe' } } }, 'm').setting, 'auto');
});

test('what was learned is shown with its day and month', () => {
  const images = imagesOf({ images: { m: { setting: 'auto', learned: 'no', learnedAt: '2026-12-20T09:30:00Z' } } }, 'm');
  assert.equal(learnedNote(images), 'learned: no images, 20 Dec');
  assert.equal(sendsImages(images), false);
});

test('a learned note without a readable date still shows', () => {
  assert.equal(learnedNote({ setting: 'auto', learned: 'no', learnedAt: 'garbage' }), 'learned: no images');
  assert.equal(shortDate(undefined), '');
});

test('the owner setting wins both ways', () => {
  assert.equal(sendsImages({ setting: 'yes', learned: 'no' }), true);
  assert.equal(sendsImages({ setting: 'no' }), false);
  assert.equal(sendsImages({ setting: 'auto', learned: 'no' }), false);
});
