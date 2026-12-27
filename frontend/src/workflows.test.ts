import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { Ajv } from 'ajv';
import { parse } from 'yaml';
import { first, actionTypes } from './workflows/catalog.ts';
import { paramsOf } from './workflows/edit.ts';
import { casesText } from './workflows/cases.ts';
import { crossProject, fixtures, fixPipeline, limitFailover, reviewLoop } from './workflows/fixtures.ts';
import { badgesOf, eventSummary, parseWorkflow, summaryOf } from './workflows/model.ts';
import { buildSchema, schemaText } from './workflows/schema.ts';

const errorsOf = (text: string) => parseWorkflow(text).problems.filter(p => p.level === 'error').map(p => p.message);
const withText = (base: string, from: string, to: string) => { assert.ok(base.includes(from), `fixture lacks ${from}`); return base.replace(from, to); };

test('the committed JSON Schema is the one the catalog generates', () => {
  const committed = readFileSync(new URL('../../docs/workflows.schema.json', import.meta.url), 'utf8');
  assert.equal(committed, schemaText(), 'run: npm run workflows:schema');
});

test('the shared cases of the two checkers are the ones model.ts gives', () => {
  const committed = readFileSync(new URL('../../app/workflow/testdata/cases.json', import.meta.url), 'utf8');
  assert.equal(committed, casesText(), 'run: npm run workflows:cases');
});

test('every fixture workflow is valid for the checker and for the JSON Schema', () => {
  const ajv = new Ajv({ allErrors: true, strict: false });
  const validate = ajv.compile(buildSchema());
  for (const f of fixtures) {
    const parsed = parseWorkflow(f.text);
    assert.deepEqual(parsed.problems, [], f.id);
    assert.equal(parsed.workflow?.id, f.id);
    assert.ok(validate(parse(f.text)), `${f.id}: ${ajv.errorsText(validate.errors)}`);
  }
});

test('every run step names a part of its workflow, and a waiting run is at a waiting action', () => {
  for (const f of fixtures) {
    const ids = new Set(parseWorkflow(f.text).workflow!.parts.map(c => c.id));
    for (const run of f.runs) {
      for (const s of run.steps) assert.ok(ids.has(s.action), `${run.id}: ${s.action}`);
      if (run.where) assert.ok(ids.has(run.where), `${run.id} where ${run.where}`);
      if (run.status === 'waiting') assert.equal(run.steps.find(x => x.status === 'waiting')?.action, run.where, run.id);
      if (run.status === 'failed') assert.ok(run.why, run.id);
    }
  }
});

test('parts know the lines they sit on, so the canvas can write back', () => {
  const w = parseWorkflow(reviewLoop).workflow!;
  const lines = reviewLoop.split('\n');
  for (const c of w.parts) {
    assert.match(lines[c.line - 1], new RegExp(`^  ${c.id}:`), c.id);
    assert.ok(c.endLine >= c.line);
  }
  assert.deepEqual(w.parts.filter(c => c.kind === 'event').map(c => c.id), ['agent_finished']);
  assert.equal(w.onFail, 'notify_owner_stopped');
});

test('summaries and badges say what a part does', () => {
  const w = parseWorkflow(limitFailover).workflow!;
  const part = (id: string) => w.parts.find(c => c.id === id)!;
  assert.match(summaryOf(part('move_agents_to_fallback')), /→/);
  assert.deepEqual(badgesOf(part('wait_for_reset')), ['waits', '≤ 8d']);
  assert.deepEqual(badgesOf(part('limit_reached')), ['starts a run', 'one at a time']);
  assert.ok(badgesOf(parseWorkflow(fixPipeline).workflow!.parts.find(c => c.id === 'open_pr')!).includes('asks you'));
  assert.ok(badgesOf(parseWorkflow(reviewLoop).workflow!.parts.find(c => c.id === 'start_reviewer')!).includes('loop ×3'));
});

test('a summary is cut at a word, with …, and never inside ${…}', () => {
  assert.equal(first('Short one'), 'Short one');
  assert.equal(first('The reviewer found problems. Fix them, then finish again:'), 'The reviewer found problems. Fix them, then…');
  assert.equal(first('Review of #${event.agent.id} on ${event.git.branch} is done'.padEnd(80, 'x'), 20), 'Review of #…');
  assert.equal(first('${run.stopped_because} and then some more words here', 10), '${run.stopped_because}…');
  for (const s of ['Review of #${event.agent.id} stopped: ${run.stopped_because} now', '(#${event.data.number}) ${event.data.title}']) for (let n = 5; n < s.length; n++) {
    const out = first(s, n);
    assert.ok(!/\$\{[^}]*…$/.test(out) && !/\$\{[^}]*$/.test(out.replace('…', '')), `${n}: ${out}`);
  }
});

test('a wait shows what the doc and schema give it: its own settings and its event kind’s', () => {
  const w = parseWorkflow(reviewLoop).workflow!;
  const names = (id: string, ws = w) => paramsOf(ws.parts.find(c => c.id === id)!).map(p => p.name);
  const review = names('wait_for_review');
  assert.deepEqual(review.slice(0, 5), ['event', 'where', 'timeout', 'until', 'on_timeout']);
  assert.ok(review.includes('project'), 'agent.completed has `project`');
  for (const n of ['outcome', 'provider', 'idle_for', 'delay']) assert.ok(!review.includes(n), n);
  const turn = parseWorkflow(withText(reviewLoop, 'event: agent.completed\n      where: incoming.agent.id == actions.start_reviewer.agent', 'event: agent.turn_ended\n      where: incoming.agent.id == actions.start_reviewer.agent')).workflow!;
  assert.ok(names('wait_for_review', turn).includes('outcome'));
  const delay = parseWorkflow(withText(reviewLoop, '      event: agent.completed\n      where: incoming.agent.id == event.agent.id\n      timeout: 24h\n', '      delay: 1h\n')).workflow!;
  assert.equal(names('wait_for_fix', delay)[0], 'delay');
  for (const n of ['event', 'where', 'timeout', 'until', 'on_timeout']) assert.ok(!names('wait_for_fix', delay).slice(0, 1).includes(n));
  assert.ok(actionTypes.length > 0);
});

test('a step’s event output is a summary, not [object Object]', () => {
  assert.equal(eventSummary({ agent: { id: 1, title: 'Hello' } }, 'agent.terminated'), 'agent.terminated · agent #1 · Hello');
  assert.equal(eventSummary({ type: 'agent.completed', agent: { id: 7 } }), 'agent.completed · agent #7');
  assert.equal(eventSummary(null), 'null');
  assert.ok(!eventSummary({ body: { a: 1 } }).includes('[object'));
});

test('a loop must be bounded', () => {
  const errors = errorsOf(withText(reviewLoop, '    max_visits: 3\n', ''));
  assert.ok(errors.some(e => /Loop .* has no `max_visits`/.test(e)), errors.join('\n'));
});

test('a wait must have a timeout', () => {
  const errors = errorsOf(withText(fixPipeline, '      timeout: 30m\n', ''));
  assert.ok(errors.some(e => /needs a `timeout`/.test(e)), errors.join('\n'));
});

test('an action may only read actions that come before it', () => {
  const errors = errorsOf(withText(limitFailover, 'moved: ${actions.move_agents_to_fallback.moved}', 'moved: ${actions.notify_owner_restored.count}'));
  assert.ok(errors.some(e => /may not have run/.test(e)), errors.join('\n'));
  assert.ok(errorsOf(withText(fixPipeline, 'actions.run_tests.ok', 'actions.run_tests.okay')).some(e => /has no “okay”/.test(e)));
  assert.ok(errorsOf(withText(fixPipeline, 'actions.run_tests.ok', 'actions.nope.ok')).some(e => /“actions.nope” is not an action/.test(e)));
});

test('types, fields and values are checked, with a message that names the fix', () => {
  assert.ok(errorsOf(withText(fixPipeline, 'type: github.pull_request', 'type: deploy')).some(e => /unknown type “deploy”.*no install or deploy action/.test(e)));
  assert.ok(errorsOf(withText(fixPipeline, '      title: "Fix:', '      titel: "Fix:')).some(e => /no field “titel”/.test(e)));
  assert.ok(errorsOf(withText(fixPipeline, '      timeout: 25m', '      timeout: soon')).some(e => /duration/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'model: ${vars.reviewer_model}', 'model: gpt')).some(e => /provider\/model/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'after: [events.agent_finished, actions.wait_for_fix]', 'after: [events.nothing, actions.wait_for_fix]')).some(e => /no event entry ‘nothing’/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'event.agent.origin', 'event.colour')).some(e => /no “colour”/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'event.agent.origin', 'start.agent.origin')).some(e => /`start.` is now `event.`/.test(e)));
});

test('anchors, unknown keys and syntax errors are refused', () => {
  assert.ok(errorsOf(`${reviewLoop}x: &a 1\ny: *a\n`).some(e => /Anchors/.test(e)));
  assert.ok(errorsOf(`${reviewLoop}extra: 1\n`).some(e => /Unknown top-level key “extra”/.test(e)));
  const bad = parseWorkflow('workflow: [');
  assert.equal(bad.ok, false);
  assert.ok(bad.problems[0].line);
});

test('an action nothing leads to is an error, an unneeded where filter is a warning', () => {
  // An action nothing points at is an entry action: it runs for every event entry, so it may read only the event.
  assert.ok(errorsOf(withText(limitFailover, '    then: [actions.notify_owner_moved, actions.wait_for_reset]\n', '    then: actions.wait_for_reset\n')).some(e => /may not have run/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'after: [events.agent_finished, actions.wait_for_fix]', 'after: actions.wait_for_fix')).some(e => /can never run/.test(e)));
  const noWhere = parseWorkflow(withText(fixPipeline, "    where: startsWith(event.git.branch, 'fix/')\n    concurrency: { key: \"${event.git.branch}\", on_conflict: skip }\n", ''));
  assert.ok(noWhere.problems.some(p => p.level === 'warning' && /every agent.completed/.test(p.message)));
});

test('the graph puts an action below what it waits for, branches side by side, and a loop is a back edge', async () => {
  const { graphOf, NODE_W } = await import('./workflows/graph.ts');
  const g = graphOf(parseWorkflow(reviewLoop).workflow!);
  const at = (id: string) => g.nodes.find(n => n.id === `actions.${id}` || n.id === `events.${id}`)!;
  assert.ok(at('start_reviewer').y > at('agent_finished').y && at('wait_for_review').y > at('start_reviewer').y && at('send_back_to_author').y > at('wait_for_review').y);
  assert.equal(at('send_back_to_author').y, at('notify_owner_passed').y + 0, 'a branch is a second node on the same level, not a longer column');
  assert.ok(Math.abs(at('send_back_to_author').x - at('notify_owner_passed').x) >= NODE_W);
  assert.deepEqual(g.edges.filter(e => e.back).map(e => `${e.from}>${e.to}`), ['actions.wait_for_fix>actions.start_reviewer']);
  assert.equal(at('notify_owner_stopped').failure, true);
  assert.ok(at('notify_owner_stopped').y > Math.max(...g.nodes.filter(n => !n.failure).map(n => n.y)));
  assert.ok(g.edges.some(e => e.kind === 'event' && e.from === 'events.agent_finished' && e.to === 'actions.start_reviewer'));
  for (const n of g.nodes) assert.ok(n.x >= 0 && n.y >= 0 && n.x + NODE_W <= g.width, n.id);
  const pipeline = graphOf(parseWorkflow(fixPipeline).workflow!);
  const y = (id: string) => pipeline.nodes.find(n => n.id.endsWith('.' + id))!.y;
  assert.ok(y('fix_agent_finished') < y('run_tests') && y('run_tests') < y('open_pr') && y('open_pr') < y('wait_for_ci') && y('wait_for_ci') < y('notify_owner_pr'));
  assert.equal(y('open_pr'), y('notify_owner_failed'));
  // An action nothing points at starts for every event entry.
  const two = graphOf(parseWorkflow(crossProject).workflow!);
  assert.deepEqual(two.edges.map(e => `${e.kind}:${e.from}>${e.to}`), ['start:events.app_a_agent_finished>actions.start_reviewer_in_app_b']);
});

test('the graph is the same for the same text: nothing is stored on the canvas', async () => {
  const { graphOf } = await import('./workflows/graph.ts');
  const a = graphOf(parseWorkflow(reviewLoop).workflow!), b = graphOf(parseWorkflow(reviewLoop + '\n# a comment\n').workflow!);
  assert.deepEqual(a, b);
});

test('every event and action type has a placeholder icon, and the kinds do', async () => {
  const { typeIcons, kindIcons, iconFor } = await import('./workflows/icons.ts');
  const { allTypes } = await import('./workflows/catalog.ts');
  for (const t of allTypes) assert.ok(typeIcons[t.type], `no icon for ${t.type}`);
  assert.deepEqual(Object.keys(kindIcons).sort(), ['action', 'event']);
  assert.notEqual(iconFor('event'), iconFor('action'));
});

test('the list: duplicate, rename, disable and delete change the texts, and a copy starts off', async () => {
  const { useWorkflows } = await import('./workflows/store.ts');
  const st = () => useWorkflows.getState();
  const copy = st().duplicate('fix-pipeline');
  assert.equal(copy, 'fix-pipeline-copy');
  const parsed = parseWorkflow(st().draft[copy]);
  assert.equal(parsed.ok, true);
  assert.equal(parsed.workflow!.id, copy);
  assert.equal(parsed.workflow!.name, 'Fix pipeline (copy)');
  assert.equal(parsed.workflow!.enabled, false);
  assert.equal(st().duplicate('fix-pipeline'), 'fix-pipeline-copy-2');
  st().rename(copy, 'Mine');
  assert.equal(parseWorkflow(st().saved[copy]).workflow!.name, 'Mine');
  st().setEnabled(copy, true);
  assert.equal(parseWorkflow(st().saved[copy]).workflow!.enabled, true);
  const made = st().create();
  assert.equal(parseWorkflow(st().draft[made]).ok, true, parseWorkflow(st().draft[made]).problems.map(p => p.message).join('; '));
  for (const id of [copy, 'fix-pipeline-copy-2', made]) st().remove(id);
  assert.deepEqual(st().order, fixtures.map(f => f.id));
});

test('an edit on the canvas changes one value in the text and keeps the rest', async () => {
  const { setField, setRoot, removePart } = await import('./workflows/edit.ts');
  const w = parseWorkflow(fixPipeline).workflow!;
  const part = (id: string) => w.parts.find(c => c.id === id)!;
  const timeout = setField(fixPipeline, part('wait_for_ci'), 'timeout', '45m');
  assert.equal(timeout, fixPipeline.replace('timeout: 30m', 'timeout: 45m'));
  assert.ok(setField(fixPipeline, part('open_pr'), 'base', 'develop').includes('      base: develop\n'));
  assert.ok(!setField(fixPipeline, part('wait_for_ci'), 'on_timeout', '').includes('on_timeout'));
  assert.ok(setField(fixPipeline, part('fix_agent_finished'), 'where', "event.agent.origin == 'owner'").includes("    where: event.agent.origin == 'owner'\n"));
  assert.ok(parseWorkflow(setField(fixPipeline, part('run_tests'), 'run', 'make test')).ok);
  assert.ok(setRoot(fixPipeline, 'enabled', false).includes('enabled: false'));
  const without = removePart(fixPipeline, part('notify_owner_pr'));
  assert.equal(parseWorkflow(without).ok, true); // nothing reads it, and nothing points at it any more
  assert.ok(!without.includes('notify_owner_pr') && !without.includes('then: actions.notify_owner_pr'));
  assert.match(removePart(fixPipeline, part('notify_owner_failed')), /then: \[ ?actions.open_pr ?\]/);
  assert.ok(parseWorkflow(removePart(fixPipeline, part('run_tests'))).problems.some(p => /is not an action|can never run|no such action/.test(p.message)));
});

test('custom events: custom.<name> is an event type with a free payload, and a bad name says what is allowed', () => {
  const text = `workflow: deploys
name: After a deploy
events:
  deployed:
    type: custom.deploy_done
    project: web
    where: event.data.env == 'prod'
    concurrency: { key: "\${event.data.env}", on_conflict: skip }
actions:
  tell:
    type: notify
    with:
      message: "Deployed \${event.data.version} to \${event.data.env}."
`;
  const ok = parseWorkflow(text);
  assert.deepEqual(ok.problems.filter(p => p.level === 'error').map(p => p.message), []);
  assert.ok(new Ajv({ allErrors: true, strict: false }).compile(buildSchema())(parse(text)), 'valid for the JSON Schema');
  const bad = parseWorkflow(text.replace('custom.deploy_done', 'custom.Deploy-Done'));
  assert.ok(bad.problems.some(p => /unknown type “custom.Deploy-Done”.*custom\.<name>: lowercase/.test(p.message)), bad.problems.map(p => p.message).join('\n'));
  assert.equal(new Ajv({ allErrors: true, strict: false }).compile(buildSchema())(parse(text.replace('custom.deploy_done', 'custom.Deploy-Done'))), false);
  assert.deepEqual(errorsOf(withText(text, 'event.data.env ==', 'event.data.a.b.c ==')), [], 'the payload is free: any event.data.… path');
  assert.deepEqual(errorsOf(withText(text, 'event.data.env ==', 'event.emitted_by ==')), [], 'and the fields of the event');
  assert.ok(errorsOf(withText(text, 'event.data.env ==', 'event.nope ==')).some(m => /no “nope”/.test(m)), 'but not a field it does not have');
});

test('several projects: an event entry filters by project, and agent.start takes any project', () => {
  assert.deepEqual(parseWorkflow(crossProject).problems.filter(p => p.level === 'error'), []);
  assert.ok(new Ajv({ allErrors: true, strict: false }).compile(buildSchema())(parse(crossProject)));
});

test('the cross-project fixture (two events, two projects, one custom) is valid', () => {
  const r = parseWorkflow(crossProject);
  assert.deepEqual(r.problems.filter(p => p.level === 'error').map(p => p.message), []);
});

test('every whole workflow written in the design doc passes the checker and the JSON Schema', () => {
  const doc = readFileSync(new URL('../../docs/workflows-design.md', import.meta.url), 'utf8');
  const blocks = [...doc.matchAll(/```yaml\n([\s\S]*?)```/g)].map(m => m[1]).filter(b => b.startsWith('workflow:') && !b.includes('<id>')); // the skeleton in 4.2 has placeholders
  assert.ok(blocks.length >= 4, `found ${blocks.length} whole workflows`);
  const validate = new Ajv({ allErrors: true, strict: false }).compile(buildSchema());
  for (const b of blocks) {
    assert.deepEqual(errorsOf(b), [], b.split('\n')[0]);
    assert.ok(validate(parse(b)), b.split('\n')[0]);
  }
});

test('Fire: without a server it says so, a box that is not JSON never goes out, and a server answers in a sentence', async () => {
  const { useWorkflows } = await import('./workflows/store.ts');
  const { badJson } = await import('./workflows/live.ts');
  assert.equal(badJson(''), '');
  assert.equal(badJson('  '), '');
  assert.equal(badJson('{"branch":"main"}'), '');
  assert.match(badJson('{branch: main}'), /not JSON/);
  const st = () => useWorkflows.getState();
  assert.deepEqual(await st().fire('custom.fix_ready', ''), { ok: false, message: 'Firing an event needs the Xhaos server; this page is only the prototype.' });
  assert.deepEqual(await st().run('by-hand', ''), { ok: false, message: 'Running a workflow needs the Xhaos server; this page is only the prototype.' });
  const calls: unknown[][] = [];
  await st().connect({
    ws: 'w1', say: () => {},
    call: (async (_service: string, method: string, ...args: unknown[]) => {
      calls.push([method, ...args]);
      if (method === 'Fire') return { message: 'logged, 0 runs started' };
      return [];
    }) as never,
  });
  const bad = await st().fire('custom.fix_ready', '{nope');
  assert.equal(bad.ok, false);
  assert.equal(calls.some(c => c[0] === 'Fire'), false, 'a box that is not JSON must not reach the server');
  assert.deepEqual(await st().fire('custom.fix_ready', ' {"env":"dev"} '), { ok: true, message: 'logged, 0 runs started' });
  assert.deepEqual(calls.find(c => c[0] === 'Fire'), ['Fire', { workspaceId: 'w1', name: 'custom.fix_ready', data: '{"env":"dev"}' }]);
});

test('Run: needs a manual.run entry and the workflow on, never sends a box that is not JSON or an unsaved draft, and says what the server said', async () => {
  const { useWorkflows } = await import('./workflows/store.ts');
  const { whyNotRun } = await import('./workflows/live.ts');
  assert.match(whyNotRun(false, true), /manual\.run/);
  assert.match(whyNotRun(true, false), /switch/i);
  assert.equal(whyNotRun(true, true), '');
  const st = () => useWorkflows.getState();
  const text = 'workflow: by-hand\nname: By hand\nenabled: true\nevents:\n  go:\n    type: manual.run\nactions:\n  say:\n    type: notify\n    with:\n      message: hi\n';
  const calls: unknown[][] = [];
  await st().connect({
    ws: 'w1', say: () => {},
    call: (async (_service: string, method: string, ...args: unknown[]) => {
      calls.push([method, ...args]);
      if (method === 'Run') return { message: 'logged, 1 run started' };
      if (method === 'Workflows') return [{ id: 7, slug: 'by-hand', name: 'By hand', text, enabled: true }];
      return [];
    }) as never,
  });
  await st().refresh();
  const bad = await st().run('by-hand', '{nope');
  assert.equal(bad.ok, false);
  assert.match(bad.message, /not JSON/);
  assert.equal(calls.some(c => c[0] === 'Run'), false, 'a box that is not JSON must not reach the server');
  assert.equal((await st().run('nobody', '')).ok, false);
  st().setDraft('by-hand', text + '# edited\n');
  assert.match((await st().run('by-hand', '')).message, /Save your changes/);
  assert.equal(calls.some(c => c[0] === 'Run'), false, 'a draft is never run');
  st().revert('by-hand');
  assert.deepEqual(await st().run('by-hand', ' {"env":"dev"} '), { ok: true, message: 'logged, 1 run started' });
  assert.deepEqual(calls.find(c => c[0] === 'Run'), ['Run', { workspaceId: 'w1', id: 7, data: '{"env":"dev"}' }]);
});
