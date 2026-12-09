import test from 'node:test';
import assert from 'node:assert/strict';
import { modelGroups, showsModelMenu } from './agent-model.ts';
import { pickerChoices } from './backend-view.ts';
import type { Provider } from './types.ts';

const provider = (id: string, kind: string, models: string[], hasKey = true): Provider => ({ id, kind, name: id.toUpperCase(), models, hasKey });
const providers = [
  provider('claude', 'anthropic', ['claude-sonnet-5-5', 'claude-opus-5-5']),
  provider('or', 'openai', ['deepseek/deepseek-chat']),
  provider('nokey', 'anthropic', ['claude-haiku-5-5'], false),
];

test('every provider is a group with its models, not only the agent’s own', () => {
  const groups = modelGroups(pickerChoices(providers), providers, { provider: 'claude', model: 'claude-sonnet-5-5' });
  assert.deepEqual(groups.map(g => [g.provider, g.name, g.items.map(i => i.id)]), [
    ['claude', 'CLAUDE', ['claude/claude-sonnet-5-5', 'claude/claude-opus-5-5']],
    ['or', 'OR', ['or/deepseek/deepseek-chat']],
  ]); // the provider without a key cannot run an agent: left out
});

test('only the agent’s own model is ticked, so choosing another provider is a switch', () => {
  const groups = modelGroups(pickerChoices(providers), providers, { provider: 'claude', model: 'claude-sonnet-5-5' });
  assert.deepEqual(groups.flatMap(g => g.items).filter(i => i.current).map(i => i.id), ['claude/claude-sonnet-5-5']);
  const moved = modelGroups(pickerChoices(providers), providers, { provider: 'or', model: 'deepseek/deepseek-chat' });
  assert.deepEqual(moved.flatMap(g => g.items).filter(i => i.current).map(i => i.id), ['or/deepseek/deepseek-chat']);
});

test('a model name is not repeated with the provider: the group says it', () => {
  const groups = modelGroups(pickerChoices(providers), providers, {});
  assert.ok(groups.every(g => g.items.every(i => !i.label.includes('·'))));
});

test('an agent on a provider that is gone shows it, ticked and marked', () => {
  const groups = modelGroups(pickerChoices(providers), providers, { provider: 'old', model: 'm1' });
  const own = groups.find(g => g.provider === 'old');
  assert.ok(own?.missing);
  assert.deepEqual(own.items.map(i => [i.id, i.current]), [['old/m1', true]]);
  assert.equal(groups.length, 3);
});

test('an agent on a configured provider but an unlisted model keeps its group', () => {
  const groups = modelGroups(pickerChoices(providers), providers, { provider: 'or', model: 'other' });
  assert.equal(groups.filter(g => g.provider === 'or').length, 1);
  assert.equal(groups.find(g => g.provider === 'or')?.missing, undefined);
  assert.deepEqual(groups.find(g => g.provider === 'or')?.items.map(i => i.model), ['other', 'deepseek/deepseek-chat']);
});

test('an agent with no provider record gets the groups and no tick; no providers gives none', () => {
  const groups = modelGroups(pickerChoices(providers), providers, {});
  assert.equal(groups.flatMap(g => g.items).filter(i => i.current).length, 0);
  assert.deepEqual(modelGroups([], [], {}), []);
});

test('the prototype’s static choices group by provider too', async () => {
  const { modelChoices } = await import('./models.ts');
  const groups = modelGroups(modelChoices, [], { provider: 'anthropic', model: 'claude-opus-5-5' });
  assert.deepEqual(groups.map(g => g.provider), ['anthropic', 'openai', 'deepseek', 'local']);
  assert.equal(groups[0].items.filter(i => i.current).length, 1);
});

test('every agent has the Model section unless terminated', () => {
  for (const status of ['idle', 'running', 'waiting', 'paused', 'complete', 'error'] as const) assert.equal(showsModelMenu({ status }), true, status);
  assert.equal(showsModelMenu({ status: 'terminated' }), false);
  // sample agents, subagents and agents without a provider differ only in fields it does not read
  assert.equal(showsModelMenu({ status: 'idle', sample: true, parentId: 3 } as never), true);
});
