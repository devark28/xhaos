import test from 'node:test';
import assert from 'node:assert/strict';
import { viewFromSnapshot, applyEvent, pendingCalls } from './backend-view.ts';
import { switchSummary } from './self-switch.ts';

const snapshot = {
  seq: 5, workspace: { id: 'default', name: 'Default' },
  agents: [{ id: 1, title: 'Worker', status: 'running', provider: 'a', model: 'm1' }],
  transcript: [],
};
const tool = (data: any, seq: number) => ({ workspaceId: 'default', seq, agentId: 1, kind: 'agent.tool', data });
const preview = 'From: a · m1\nTo: b · m2\nWhy: out of credit\nCost: about 2× the cost per token\nLimits: nothing known about b\'s limits';

test('an agent asking to switch itself shows as an approval with from, to, why, cost and limits', () => {
  const view = viewFromSnapshot(snapshot as any);
  applyEvent(view, tool({ callId: 'c', name: 'set_model', effect: 'model', state: 'pending', summary: 'b · m2 (now a · m1)', preview, reason: 'switching its own model needs your approval' }, 6));
  const item = view.agents[0].activity!.at(-1)!;
  assert.equal(item.kind, 'approval');
  assert.equal(item.text, 'Switch this agent’s model?');
  assert.equal(item.command, preview);
  assert.match(item.output!, /needs your approval/);
  assert.deepEqual(pendingCalls(view.agents[0]), ['c']);
});

test('the supervisor chat\'s own set_model keeps its wording', () => {
  const view = viewFromSnapshot(snapshot as any);
  applyEvent(view, tool({ callId: 'c', name: 'set_model', effect: 'write', state: 'pending', summary: '#4 to b m2' }, 6));
  assert.match(view.agents[0].activity!.at(-1)!.text, /^Switch model of/);
});

test('after the owner decides, the entry says which way, and a refusal shows what the agent was told', () => {
  const view = viewFromSnapshot(snapshot as any);
  applyEvent(view, tool({ callId: 'c', name: 'set_model', effect: 'model', state: 'denied', summary: 'b · m2', reason: 'the user denied it' }, 6));
  assert.equal(view.agents[0].activity!.at(-1)!.text, 'Switch own model · denied');
  applyEvent(view, tool({ callId: 'd', name: 'set_model', effect: 'model', state: 'failed', output: 'b is known to be out of quota' }, 7));
  const item = view.agents[0].activity!.at(-1)!;
  assert.equal(item.text, 'Switch own model · failed');
  assert.equal(item.output, 'b is known to be out of quota');
});

test('a project says what agents may switch to', () => {
  assert.equal(switchSummary(null, 5), 'every configured model');
  assert.equal(switchSummary(undefined, 5), 'every configured model');
  assert.equal(switchSummary([], 5), 'none');
  assert.equal(switchSummary([{ provider: 'a', model: 'm' }], 5), '1 of 5');
});
