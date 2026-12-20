import test from 'node:test';
import assert from 'node:assert/strict';
import { viewFromSnapshot, applyEvent, fullOutput } from './backend-view.ts';

const tool = (seq: number, data: Record<string, unknown>) => ({ seq, agentId: 1, kind: 'agent.tool', data: { callId: 'a', name: 'bash', effect: 'exec', summary: 'ls', ...data } });

test('a call the server left the output out of is marked, and its whole event gives the output', () => {
  const view = viewFromSnapshot({
    seq: 9, workspace: { id: 'default', name: 'Default' }, agents: [{ id: 1, title: 'A', status: 'idle' }],
    transcript: [tool(3, { state: 'allowed' }), tool(4, { state: 'done', elided: true })],
  } as any);
  const [entry] = view.agents[0].activity!;
  assert.equal(entry.elided, true);
  assert.equal(entry.output, '');
  assert.equal(entry.seq, 4, 'the page asks for this event');
  assert.equal(fullOutput(tool(4, { state: 'done', output: 'all of it' }) as any), 'all of it');
  // A write shows its diff as the output.
  assert.equal(fullOutput(tool(5, { name: 'edit_file', effect: 'write', state: 'done', preview: '+new', output: 'ok' }) as any), '+new');
});

test('a live event brings the output whole, and the entry is no longer marked', () => {
  const view = viewFromSnapshot({
    seq: 9, workspace: { id: 'default', name: 'Default' }, agents: [{ id: 1, title: 'A', status: 'idle' }],
    transcript: [tool(4, { state: 'done', elided: true })],
  } as any);
  applyEvent(view, { workspaceId: 'default', ...tool(5, { state: 'done', output: 'x' }) } as any);
  const [entry] = view.agents[0].activity!;
  assert.equal(entry.elided, undefined);
  assert.equal(entry.output, 'x');
});

test('a short output and a waiting call are not marked', () => {
  const view = viewFromSnapshot({
    seq: 9, workspace: { id: 'default', name: 'Default' }, agents: [{ id: 1, title: 'A', status: 'idle' }],
    transcript: [tool(4, { callId: 'b', state: 'done', output: 'ok' }), tool(5, { callId: 'c', state: 'pending', preview: 'rm x' })],
  } as any);
  assert.deepEqual(view.agents[0].activity!.map(e => e.elided), [undefined, undefined]);
});
