import test from 'node:test';
import assert from 'node:assert/strict';
import { approvalText, runKey, runNumber, toRun, toStep, type ServerItem, type ServerRun } from './workflows/live.ts';

const run = (over: Partial<ServerRun> = {}): ServerRun => ({
  id: 7, workflowId: 1, slug: 'tell-me', status: 'succeeded', startedAt: '2026-12-24T10:00:00Z', endedAt: '2026-12-24T10:00:02Z',
  info: { cause: { kind: 'agent.terminated', entry: 'on_end', view: { agent: { id: 12, title: 'Fix it' } } } }, ...over,
});

test('a stored run becomes the run the Runs tab draws', () => {
  const r = toRun(run(), [
    { action: 'on_end', visit: 1, attempt: 1, status: 'done', startedAt: '2026-12-24T10:00:00Z', endedAt: '2026-12-24T10:00:00Z', data: { note: 'started by agent.terminated' } },
    { action: 'ask', visit: 1, attempt: 1, status: 'done', startedAt: '2026-12-24T10:00:00Z', endedAt: '2026-12-24T10:00:01.500Z', data: { output: { agent: 31 } } },
    { action: 'cmd', visit: 1, attempt: 1, status: 'failed', startedAt: '2026-12-24T10:00:01Z', endedAt: '0001-01-01T00:00:00Z', data: { error: 'exit 3' } },
  ]);
  assert.equal(r.id, 'r-7');
  assert.equal(runNumber(r.id), 7);
  assert.equal(runKey(7), r.id);
  assert.equal(r.cause, 'agent.terminated: agent #12 “Fix it”');
  assert.equal(r.status, 'succeeded');
  assert.equal(r.endedAt, '2026-12-24T10:00:02Z');
  assert.deepEqual(r.agents, [31]);
  assert.equal(r.steps[1]!.ms, 1500);
  assert.equal(r.steps[2]!.ms, undefined);
  assert.equal(r.steps[2]!.note, 'exit 3');
  assert.equal(r.why, undefined);
});

test('refused, queued and unfinished runs say why and where', () => {
  const refused = toRun(run({ status: 'refused', endedAt: '0001-01-01T00:00:00Z', info: { stopped_because: 'limit runs_per_hour (1) reached' } }));
  assert.equal(refused.status, 'stopped');
  assert.equal(refused.why, 'limit runs_per_hour (1) reached');
  assert.equal(refused.endedAt, undefined);
  assert.equal(toRun(run({ status: 'queued' })).status, 'waiting');
  const going = toRun(run({ status: 'running', endedAt: undefined, info: { at_action: 'cmd' } }));
  assert.equal(going.where, 'cmd');
  assert.equal(going.cause, '');
  assert.equal(toStep({ action: 'x', visit: 1, attempt: 1, status: 'weird', startedAt: 't', data: {} }).status, 'failed');
});

test('the approval dialog lists only the commands that still need approval', () => {
  const item = { needsApproval: ['b'], commands: [{ action: 'a', run: 'true' }, { action: 'b', run: 'make test' }] } as ServerItem;
  assert.equal(approvalText(item), 'b:\nmake test');
});

// A server in a few lines: the store's live mode reads it and writes to it.
test('on a server, the store lists its workflows, saves, and asks before approving a command', async () => {
  const { useWorkflows } = await import('./workflows/store.ts');
  const text = 'workflow: wf\nname: One\nevents:\n  e:\n    type: agent.terminated\nactions:\n  c:\n    type: run_command\n    after: events.e\n    with:\n      run: make\n';
  const item: ServerItem = { id: 4, slug: 'wf', name: 'One', text, hash: 'h', enabled: false, problems: [], needsApproval: ['c'], commands: [{ action: 'c', run: 'make' }] };
  const calls: string[] = [];
  const mine = run({ slug: 'wf' });
  const said: string[] = [];
  const link = {
    ws: 'default', say: (t: string) => said.push(t),
    call: async (_s: 'workflow', method: string, ...args: unknown[]) => {
      calls.push(method + ' ' + JSON.stringify(args));
      if (method === 'Workflows') return [item];
      if (method === 'Runs') return [mine];
      if (method === 'Save') { const req = args[0] as { text: string }; item.text = req.text; return item; }
      if (method === 'SetEnabled') {
        const req = args[0] as { enabled: boolean; approve: boolean };
        if (req.enabled && !req.approve) throw new Error('approve the command text of c to switch this on');
        item.enabled = req.enabled; item.needsApproval = [];
        return item;
      }
      throw new Error('unexpected ' + method);
    },
  };
  const st = () => useWorkflows.getState();
  await st().connect(link);
  assert.deepEqual(st().order, ['wf']);
  assert.equal(st().on.wf, false);
  assert.equal(st().runs.wf?.length, 1);
  // The fixtures are gone: only the server's workflow is listed.
  st().setDraft('wf', text.replace('name: One', 'name: Two'));
  st().setEnabled('wf', true);
  await new Promise(r => setTimeout(r, 20));
  assert.deepEqual(said, ['Save your changes first, then switch it on.']);
  st().save('wf');
  await new Promise(r => setTimeout(r, 20));
  assert.equal(st().saved.wf, st().draft.wf);
  // Switching on asks for approval first; the SetEnabled with approve comes after the owner says yes.
  st().setEnabled('wf', true);
  await new Promise(r => setTimeout(r, 20));
  assert.equal(st().approving?.text, 'c:\nmake');
  assert.ok(!calls.some(c => c.startsWith('SetEnabled')));
  await st().approve(true);
  assert.equal(st().on.wf, true);
  assert.ok(calls.some(c => c.startsWith('SetEnabled') && c.includes('"approve":true')));
  // A new workflow is not on the server until it is saved: it shows as edited.
  const made = st().create();
  assert.equal(st().saved[made], '');
  assert.notEqual(st().draft[made], '');
  await st().refresh();
  assert.ok(st().order.includes(made), 'a refresh dropped a workflow that was never saved');
});
