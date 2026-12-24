import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { Ajv } from 'ajv';
import { parse } from 'yaml';
import { casesText } from './workflows/cases.ts';
import { crossProject, fixtures, fixPipeline, limitFailover, reviewLoop } from './workflows/fixtures.ts';
import { badgesOf, parseWorkflow, summaryOf } from './workflows/model.ts';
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

test('every run step names a card of its workflow, and a waiting run is at a waiting card', () => {
  for (const f of fixtures) {
    const ids = new Set(parseWorkflow(f.text).workflow!.cards.map(c => c.id));
    for (const run of f.runs) {
      for (const s of run.steps) assert.ok(ids.has(s.card), `${run.id}: ${s.card}`);
      if (run.where) assert.ok(ids.has(run.where), `${run.id} where ${run.where}`);
      if (run.status === 'waiting') assert.equal(run.steps.find(x => x.status === 'waiting')?.card, run.where, run.id);
      if (run.status === 'failed') assert.ok(run.why, run.id);
    }
  }
});

test('cards know the lines they sit on, so the canvas can write back', () => {
  const w = parseWorkflow(reviewLoop).workflow!;
  const lines = reviewLoop.split('\n');
  for (const c of w.cards) {
    assert.match(lines[c.line - 1], new RegExp(`^  ${c.id}:`), c.id);
    assert.ok(c.endLine >= c.line);
  }
  assert.deepEqual(w.cards.filter(c => c.kind === 'when').map(c => c.id), ['finished', 'review_back', 'fixed']);
});

test('summaries and badges say what a card does', () => {
  const w = parseWorkflow(limitFailover).workflow!;
  const card = (id: string) => w.cards.find(c => c.id === id)!;
  assert.match(summaryOf(card('failover')), /openai\/gpt-6|→/);
  assert.deepEqual(badgesOf(card('reset')), ['waits', '≤ 8d']);
  assert.ok(badgesOf(parseWorkflow(fixPipeline).workflow!.cards.find(c => c.id === 'open_pr')!).includes('asks you'));
  assert.ok(badgesOf(parseWorkflow(reviewLoop).workflow!.cards.find(c => c.id === 'review')!).includes('loop ×3'));
});

test('a loop must be bounded', () => {
  const errors = errorsOf(withText(reviewLoop, '    max_visits: 3\n', ''));
  assert.ok(errors.some(e => /Loop .* has no `max_visits`/.test(e)), errors.join('\n'));
});

test('a wait must have a timeout', () => {
  const errors = errorsOf(withText(fixPipeline, '    timeout: 30m\n', ''));
  assert.ok(errors.some(e => /needs a `timeout`/.test(e)), errors.join('\n'));
});

test('a step may only read cards that come before it', () => {
  const errors = errorsOf(withText(limitFailover, 'moved: ${steps.failover.moved}', 'moved: ${steps.say_restored.count}'));
  assert.ok(errors.some(e => /may not have run/.test(e)), errors.join('\n'));
  assert.ok(errorsOf(withText(fixPipeline, 'steps.test.ok', 'steps.test.okay')).some(e => /has no “okay”/.test(e)));
  assert.ok(errorsOf(withText(fixPipeline, 'steps.test.ok', 'steps.nope.ok')).some(e => /not a when or action/.test(e)));
});

test('types, fields and values are checked, with a message that names the fix', () => {
  assert.ok(errorsOf(withText(fixPipeline, 'type: github.pull_request', 'type: deploy')).some(e => /unknown type “deploy”.*no install or deploy action/.test(e)));
  assert.ok(errorsOf(withText(fixPipeline, '      title: "Fix:', '      titel: "Fix:')).some(e => /no field “titel”/.test(e)));
  assert.ok(errorsOf(withText(fixPipeline, '    timeout: 25m', '    timeout: soon')).some(e => /duration/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'model: ${vars.reviewer_model}', 'model: gpt')).some(e => /provider\/model/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'event: worker_done\n    where', 'event: nothing\n    where')).some(e => /not an event card/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'event.agent.origin', 'event.colour')).some(e => /no “colour”/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'event.agent.origin', 'start.agent.origin')).some(e => /no `start.` yet/.test(e)));
});

test('anchors, unknown keys and syntax errors are refused', () => {
  assert.ok(errorsOf(`${reviewLoop}x: &a 1\ny: *a\n`).some(e => /Anchors/.test(e)));
  assert.ok(errorsOf(`${reviewLoop}extra: 1\n`).some(e => /Unknown top-level key “extra”/.test(e)));
  const bad = parseWorkflow('workflow: [');
  assert.equal(bad.ok, false);
  assert.ok(bad.problems[0].line);
});

test('an action nothing leads to is an error, an unneeded when filter is a warning', () => {
  assert.ok(errorsOf(withText(fixPipeline, '    after: test\n    if: steps.test.ok', '    if: steps.test.ok')).some(e => /nothing ever runs it/.test(e)));
  const noWhere = parseWorkflow(withText(fixPipeline, "    where: startsWith(event.git.branch, 'fix/')\n    concurrency: { key: \"${event.git.branch}\", on_conflict: skip }\n", ''));
  assert.ok(noWhere.problems.some(p => p.level === 'warning' && /every agent.completed/.test(p.message)));
});

test('the graph puts a card below the cards it waits for, branches side by side, and a loop is a back edge', async () => {
  const { graphOf, NODE_W } = await import('./workflows/graph.ts');
  const g = graphOf(parseWorkflow(reviewLoop).workflow!);
  const at = (id: string) => g.nodes.find(n => n.id === id)!;
  assert.ok(at('review').y > at('finished').y && at('review_back').y > at('review').y && at('send_back').y > at('review_back').y);
  assert.equal(at('send_back').y, at('tell_owner').y, 'a branch is a second node on the same level, not a longer column');
  assert.ok(Math.abs(at('send_back').x - at('tell_owner').x) >= NODE_W);
  assert.deepEqual(g.edges.filter(e => e.back).map(e => `${e.from}>${e.to}`), ['fixed>review']);
  assert.equal(at('tell_stuck').failure, true);
  assert.ok(at('tell_stuck').y > Math.max(...g.nodes.filter(n => !n.failure).map(n => n.y)));
  // An event is drawn once for each when card that listens to it, so no edge has to cross the page.
  assert.deepEqual(g.nodes.filter(n => n.card.id === 'worker_done').map(n => n.id).sort(), ['worker_done@finished', 'worker_done@fixed']);
  assert.ok(g.edges.some(e => e.kind === 'event' && e.from === 'reviewer_done@review_back' && e.to === 'review_back'));
  for (const n of g.nodes) assert.ok(n.x >= 0 && n.y >= 0 && n.x + NODE_W <= g.width, n.id);
  const pipeline = graphOf(parseWorkflow(fixPipeline).workflow!);
  const y = (id: string) => pipeline.nodes.find(n => n.id === id)!.y;
  assert.ok(y('finished') < y('test') && y('test') < y('open_pr') && y('open_pr') < y('ci') && y('ci') < y('tell_pr'));
  assert.equal(y('open_pr'), y('tell_failed'));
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
  assert.deepEqual(Object.keys(kindIcons).sort(), ['action', 'event', 'when']);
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
  const { setField, setRoot, removeCard } = await import('./workflows/edit.ts');
  const w = parseWorkflow(fixPipeline).workflow!;
  const card = (id: string) => w.cards.find(c => c.id === id)!;
  const timeout = setField(fixPipeline, card('ci'), 'timeout', '45m');
  assert.equal(timeout, fixPipeline.replace('timeout: 30m', 'timeout: 45m'));
  assert.ok(setField(fixPipeline, card('open_pr'), 'base', 'develop').includes('      base: develop\n'));
  assert.ok(!setField(fixPipeline, card('ci'), 'on_timeout', '').includes('on_timeout'));
  assert.ok(parseWorkflow(setField(fixPipeline, card('test'), 'run', 'make test')).ok);
  assert.ok(setRoot(fixPipeline, 'enabled', false).includes('enabled: false'));
  const without = parseWorkflow(removeCard(fixPipeline, card('tell_failed')));
  assert.equal(without.ok, true); // nothing read it
  assert.ok(parseWorkflow(removeCard(fixPipeline, card('test'))).problems.some(p => /not a when or action|nothing ever runs it/.test(p.message)));
});

test('custom events: custom.<name> is an event type with a free payload, and a bad name says what is allowed', () => {
  const text = `workflow: deploys
name: After a deploy
events:
  deployed:
    type: custom.deploy_done
    project: web
when:
  go:
    event: deployed
    where: event.data.env == 'prod'
    concurrency: { key: "\${event.data.env}", on_conflict: skip }
actions:
  tell:
    type: notify
    after: go
    with:
      message: "Deployed \${start.data.version} to \${start.data.env}."
`;
  const ok = parseWorkflow(text);
  assert.deepEqual(ok.problems.filter(p => p.level === 'error').map(p => p.message), []);
  assert.ok(new Ajv({ allErrors: true, strict: false }).compile(buildSchema())(parse(text)), 'valid for the JSON Schema');
  const bad = parseWorkflow(text.replace('custom.deploy_done', 'custom.Deploy-Done'));
  assert.ok(bad.problems.some(p => /unknown type “custom.Deploy-Done”.*custom\.<name>: lowercase/.test(p.message)));
  assert.equal(new Ajv({ allErrors: true, strict: false }).compile(buildSchema())(parse(text.replace('custom.deploy_done', 'custom.Deploy-Done'))), false);
  assert.deepEqual(errorsOf(withText(text, 'event.data.env ==', 'event.data.a.b.c ==')), [], 'the payload is free: any event.data.… path');
  assert.deepEqual(errorsOf(withText(text, 'event.data.env ==', 'event.emitted_by ==')), [], 'and the fields of the event card');
  assert.ok(errorsOf(withText(text, 'event.data.env ==', 'event.nope ==')).some(m => /no “nope”/.test(m)), 'but not a field it does not have');
});

test('several projects: an event card filters by project, and agent.start takes any project', () => {
  const text = `workflow: cross
name: React in A, review in B
events:
  done:
    type: agent.completed
    project: app-a
when:
  go:
    event: done
    where: event.agent.origin != 'workflow'
    concurrency: { key: "\${event.agent.id}", on_conflict: skip }
actions:
  review:
    type: agent.start
    after: go
    with:
      model: openai/gpt-6
      project: app-b
      task: "Review app-a’s change #\${start.agent.id}."
`;
  assert.deepEqual(parseWorkflow(text).problems.filter(p => p.level === 'error'), []);
  assert.ok(new Ajv({ allErrors: true, strict: false }).compile(buildSchema())(parse(text)));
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
