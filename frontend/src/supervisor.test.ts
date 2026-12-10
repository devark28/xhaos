import test from 'node:test';
import assert from 'node:assert/strict';
import { isSupervisor, workers, chats, currentChat, statusCounts, resolveChatSubmit, chatPlaceholder, lastWords, startedBy } from './supervisor.ts';
import { viewFromSnapshot, applyEvent, viaNote } from './backend-view.ts';

const snapshot = {
  seq: 9, workspace: { id: 'default', name: 'Default' },
  agents: [
    { id: 1, title: 'Fix login', status: 'running' },
    { id: 2, parentId: 1, title: 'Tests', status: 'attention' },
    { id: 3, title: 'Chat', role: 'Supervisor', status: 'idle', provider: 'sim', model: 'scripted-fast' },
    { id: 4, title: 'Older chat', role: 'Supervisor', status: 'idle' },
    { id: 5, title: 'Gone chat', role: 'Supervisor', status: 'terminated' },
    { id: 6, title: 'Docs', status: 'complete' },
  ],
  transcript: [
    { seq: 1, agentId: 3, kind: 'agent.message', data: { from: 'owner', body: 'start an agent' } },
    { seq: 2, agentId: 3, kind: 'agent.tool', data: { callId: 'c1', name: 'create_agent', effect: 'write', summary: 'new agent: Fix login', state: 'done', output: '{}' } },
    { seq: 3, agentId: 3, kind: 'agent.message', data: { from: 'agent', body: '**Started** #1 — it is running.' } },
  ],
};
const agents = () => viewFromSnapshot(snapshot as any).agents;

test('chats are agents with the Supervisor role, kept apart from the agents under supervision', () => {
  const all = agents();
  assert.deepEqual(chats(all).map(c => c.id), [5, 4, 3]);
  assert.deepEqual(workers(all).map(a => a.id).sort(), [1, 6]); // #2 is #1's subagent
  assert.ok(isSupervisor(all.find(a => a.id === 3)!));
});

test('the current chat: the chosen one, else the newest that is not terminated, else none', () => {
  const all = agents();
  assert.equal(currentChat(all, null)!.id, 4);
  assert.equal(currentChat(all, 3)!.id, 3);
  assert.equal(currentChat(all, 5)!.id, 4, 'a terminated chat is not brought back by its id');
  assert.equal(currentChat(all, 99)!.id, 4, 'a chosen chat that is gone: the newest one');
  assert.equal(currentChat(all, 3, true), null, 'New chat shows a blank one');
  assert.equal(currentChat(workers(all), null), null);
});

test('the status strip counts agents and subagents, never the chats', () => {
  const [waiting, running, idle] = statusCounts(agents());
  assert.deepEqual(waiting.ids, [2]);
  assert.deepEqual(running.ids, [1]);
  assert.deepEqual(idle.ids, [6]);
});

test('plain words go to the supervisor; /new, #N and tell keep their meaning', () => {
  assert.deepEqual(resolveChatSubmit('  what is #12 doing?  '), { kind: 'chat', body: 'what is #12 doing?' });
  assert.deepEqual(resolveChatSubmit('start a new agent: fix the login'), { kind: 'chat', body: 'start a new agent: fix the login' });
  assert.deepEqual(resolveChatSubmit('/new Write docs'), { kind: 'create', prompt: 'Write docs', parentId: 0 });
  assert.deepEqual(resolveChatSubmit('status?', [3, 7]), { kind: 'message', agentIds: [3, 7], body: 'status?' });
  assert.deepEqual(resolveChatSubmit('tell 11: hi'), { kind: 'message', agentIds: [11], body: 'hi' });
  assert.equal(resolveChatSubmit('/layout 2').kind, 'command');
  assert.equal(resolveChatSubmit('   ').kind, 'none');
  assert.match(chatPlaceholder([]), /^Ask the supervisor/);
  assert.match(chatPlaceholder([4]), /^Message #4 directly/);
});

test('a chat keeps its tool calls as rows and its replies as text', () => {
  const chat = agents().find(a => a.id === 3)!;
  assert.deepEqual(chat.activity!.map(e => e.kind), ['user', 'tool', 'assistant']);
  assert.equal(chat.modelLabel, 'scripted-fast');
  assert.equal(lastWords(chat), 'Started #1 — it is running.');
});

test('a model switch updates the agent without a reload', () => {
  const view = viewFromSnapshot(snapshot as any);
  const change = applyEvent(view, { workspaceId: 'default', seq: 10, agentId: 3, kind: 'agent.model', data: { provider: 'anthropic', model: 'claude-haiku-5-5' } });
  assert.deepEqual(change, { tree: true, agentId: 3 });
  const chat = view.agents.find(a => a.id === 3)!;
  assert.equal(chat.provider, 'anthropic');
  assert.equal(chat.model, 'claude-haiku-5-5');
  assert.notEqual(chat.modelLabel, 'scripted-fast');
});

test('an agent the supervisor started says so; the owner\'s own agents do not', () => {
  assert.equal(startedBy({ activity: [{ kind: 'user', text: 'do it', via: 'supervisor' }, { kind: 'user', text: 'later', via: 'Claude Code' }] }), 'supervisor');
  assert.equal(startedBy({ activity: [{ kind: 'assistant', text: 'hi' }, { kind: 'user', text: 'do it', via: 'Claude Code' }] }), 'Claude Code');
  assert.equal(startedBy({ activity: [{ kind: 'user', text: 'do it' }] }), undefined);
  assert.equal(startedBy({}), undefined);
});

test('what the supervisor did says so, apart from MCP clients', () => {
  assert.equal(viaNote('supervisor'), ' via supervisor');
  assert.equal(viaNote('Claude Code'), ' via MCP (Claude Code)');
  assert.equal(viaNote(), '');
});

test('scheduled prompts are shown as system messages, distinct from the owner and supervisor replies', () => {
  const view = viewFromSnapshot({ ...snapshot, transcript: [
    { seq: 1, agentId: 3, kind: 'agent.message', data: { from: 'schedule', body: '[Schedule #1] check #160' } },
  ] } as any);
  const entry = view.agents.find(a => a.id === 3)!.activity![0];
  assert.equal(entry.kind, 'system');
  assert.equal(entry.text, '[Schedule #1] check #160');
});
