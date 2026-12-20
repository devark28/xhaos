import test from 'node:test';
import assert from 'node:assert/strict';
import { artifactCounts, artifactRows, artifactUrl, deleteArtifactText, downloadName, isMarkdown, previewNote, withArtifact, withoutArtifact } from './artifacts.ts';
import type { Artifact } from './types.ts';

const make = (id: number, agentId: number, name = `f${id}.txt`, version = 1): Artifact =>
  ({ id, workspaceId: 'default', agentId, name, version, type: 'text/plain', size: 10, sha256: '', text: true, createdAt: '2026-12-20T10:00:00Z' });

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
