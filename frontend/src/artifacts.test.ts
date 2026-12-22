import test from 'node:test';
import assert from 'node:assert/strict';
import { artifactCounts, imagesOfAgent, imageTooLarge, isImage, neighbour, positionText, swipeStep, toggled, viewerStep, artifactRows, artifactUrl, deleteArtifactText, downloadName, isMarkdown, previewNote, withArtifact, withoutArtifact } from './artifacts.ts';
import type { Artifact } from './types.ts';

const make = (id: number, agentId: number, name = `f${id}.txt`, version = 1): Artifact =>
  ({ id, workspaceId: 'default', agentId, name, version, type: 'text/plain', size: 10, sha256: '', text: true, image: '', tooLarge: false, createdAt: '2026-12-20T10:00:00Z' });

test('rows are newest first and can be one agent\'s', () => {
  const list = [make(1, 5), make(3, 6), make(2, 5)];
  assert.deepEqual(artifactRows(list).map(a => a.id), [3, 2, 1]);
  assert.deepEqual(artifactRows(list, 5).map(a => a.id), [2, 1]);
  assert.deepEqual(artifactRows(list, 9), []);
});

test('counts per agent', () => {
  const counts = artifactCounts([make(1, 5), make(2, 5), make(3, 6)]);
  assert.equal(counts.get(5), 2);
  assert.equal(counts.get(6), 1);
  assert.equal(counts.get(7), undefined);
});

test('events add once and remove', () => {
  let list = withArtifact([], make(1, 5));
  list = withArtifact(list, make(2, 5));
  list = withArtifact(list, make(1, 5)); // the same event twice
  assert.deepEqual(list.map(a => a.id), [2, 1]);
  assert.deepEqual(withoutArtifact(list, 2).map(a => a.id), [1]);
  assert.deepEqual(withoutArtifact(list, 9).map(a => a.id), [2, 1]);
});

test('download names match the server\'s', () => {
  assert.equal(downloadName({ name: 'report.md', version: 1 }), 'report.md');
  assert.equal(downloadName({ name: 'report.md', version: 3 }), 'report-v3.md');
  assert.equal(downloadName({ name: 'archive.tar.gz', version: 2 }), 'archive.tar-v2.gz');
  assert.equal(downloadName({ name: 'Makefile', version: 2 }), 'Makefile-v2');
  assert.equal(downloadName({ name: '.env', version: 2 }), '-v2.env');
});

test('urls, markdown and texts', () => {
  assert.equal(artifactUrl(12), '/xhaos/artifact/12');
  assert.equal(artifactUrl(12, true), '/xhaos/artifact/12?preview=1');
  assert.ok(isMarkdown({ name: 'a.MD', type: 'text/plain' }));
  assert.ok(isMarkdown({ name: 'a', type: 'text/markdown' }));
  assert.ok(!isMarkdown({ name: 'a.txt', type: 'text/plain' }));
  assert.match(deleteArtifactText({ name: 'r.md', version: 2 }), /'r\.md' \(version 2\)/);
  assert.equal(previewNote(false), '');
  assert.match(previewNote(true), /Download/);
});

const shot = (id: number, agentId: number, extra: Partial<Artifact> = {}): Artifact =>
  ({ ...make(id, agentId, `s${id}.png`), type: 'image/png', text: false, image: 'image/png', ...extra });

test('a picture is told by the server\'s image type, not the name', () => {
  assert.equal(isImage(shot(1, 5)), true);
  assert.equal(isImage({ ...make(2, 5, 'x.png') }), false); // named like a picture, bytes of text
  assert.equal(isImage({ ...make(3, 5, 'logo.svg'), type: 'image/svg+xml' }), false); // SVG is text
  assert.equal(imageTooLarge(shot(4, 5, { tooLarge: true })), true);
  assert.equal(imageTooLarge(make(5, 5)), false);
});

test('the large view steps through one agent\'s pictures, newest first', () => {
  const list = [shot(1, 5), make(2, 5), shot(3, 5), shot(4, 6), shot(5, 5, { tooLarge: true })];
  const images = imagesOfAgent(list, 5);
  assert.deepEqual(images.map(a => a.id), [5, 3, 1]); // the text file and the other agent's picture are not in it
  assert.equal(neighbour(images, 5, 1)?.id, 3);
  assert.equal(neighbour(images, 3, -1)?.id, 5);
  assert.equal(neighbour(images, 1, 1), null); // the end
  assert.equal(neighbour(images, 5, -1), null);
  assert.equal(neighbour(images, 99, 1), null);
  assert.equal(positionText(images, 3), '2 of 3');
  assert.equal(positionText(images, 99), '');
});

test('arrow keys and swipes step; a scroll or a zoomed pan does not', () => {
  assert.equal(viewerStep('ArrowRight'), 1);
  assert.equal(viewerStep('ArrowLeft'), -1);
  assert.equal(viewerStep('a'), 0);
  assert.equal(swipeStep(-120, 10, false), 1); // finger moves left: next
  assert.equal(swipeStep(120, -10, false), -1);
  assert.equal(swipeStep(-20, 0, false), 0); // too short
  assert.equal(swipeStep(-80, 120, false), 0); // mostly vertical
  assert.equal(swipeStep(-200, 0, true), 0); // zoomed: it pans
});

test('a picture is shown only once its Preview is pressed, and Hide takes it away', () => {
  const none = new Set<number>();
  const one = toggled(none, 7);
  assert.deepEqual([...one], [7]);
  assert.deepEqual([...toggled(one, 7)], []);
  assert.deepEqual([...toggled(one, 8)].sort(), [7, 8]);
  assert.equal(none.size, 0); // the old set is not changed
});
