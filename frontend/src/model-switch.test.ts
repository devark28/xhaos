import test from 'node:test';
import assert from 'node:assert/strict';
import { viewFromSnapshot, applyEvent } from './backend-view.ts';

const snapshot = {
  seq: 5, workspace: { id: 'default', name: 'Default' },
  agents: [{ id: 1, title: 'Worker', status: 'running', provider: 'a', model: 'm1' }],
  transcript: [],
};
const model = (data: any, seq: number) => ({ workspaceId: 'default', seq, agentId: 1, kind: 'agent.model', data });

test('a switch made during a turn keeps the running turn\'s model on show until the turn ends', () => {
  const view = viewFromSnapshot(snapshot as any);
  applyEvent(view, model({ provider: 'b', model: 'm2', fromProvider: 'a', fromModel: 'm1', running: true }, 6));
  const agent = view.agents[0];
  assert.equal(agent.model, 'm2');
  assert.equal(agent.turnModelLabel, 'm1');
  // a second switch in the same turn still names the model the turn started on
  applyEvent(view, model({ provider: 'c', model: 'm3', fromProvider: 'b', fromModel: 'm2', running: true }, 7));
  assert.equal(agent.turnModelLabel, 'm1');
  applyEvent(view, { workspaceId: 'default', seq: 8, agentId: 1, kind: 'agent.status', data: { status: 'complete' } });
  assert.equal(agent.turnModelLabel, undefined);
  assert.equal(agent.model, 'm3');
});

test('a switch on an agent with no turn running leaves nothing waiting', () => {
  const view = viewFromSnapshot({ ...snapshot, agents: [{ id: 1, title: 'Worker', status: 'complete', provider: 'a', model: 'm1' }] } as any);
  applyEvent(view, model({ provider: 'b', model: 'm2', fromProvider: 'a', fromModel: 'm1' }, 6));
  assert.equal(view.agents[0].turnModelLabel, undefined);
});

test('the note of a switch keeps its time, so the page can say when', () => {
  const view = viewFromSnapshot(snapshot as any);
  applyEvent(view, { workspaceId: 'default', seq: 6, at: '2026-12-20T10:15:00Z', agentId: 1, kind: 'agent.message', data: { from: 'system', body: 'Model changed from a m1 to b m2 by you.' } });
  const note = view.agents[0].activity!.at(-1)!;
  assert.equal(note.kind, 'system');
  assert.equal(note.at, '2026-12-20T10:15:00Z');
});
