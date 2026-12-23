import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { Ajv } from 'ajv';
import { parse } from 'yaml';
import { fixtures, fixPipeline, limitFailover, reviewLoop } from './workflows/fixtures.ts';
import { badgesOf, parseWorkflow, summaryOf } from './workflows/model.ts';
import { buildSchema, schemaText } from './workflows/schema.ts';

const errorsOf = (text: string) => parseWorkflow(text).problems.filter(p => p.level === 'error').map(p => p.message);
const withText = (base: string, from: string, to: string) => { assert.ok(base.includes(from), `fixture lacks ${from}`); return base.replace(from, to); };

test('the committed JSON Schema is the one the catalog generates', () => {
  const committed = readFileSync(new URL('../../docs/workflows.schema.json', import.meta.url), 'utf8');
  assert.equal(committed, schemaText(), 'run: npm run workflows:schema');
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
  assert.deepEqual(w.cards.filter(c => c.kind === 'trigger').map(c => c.id), ['finished', 'review_back', 'fixed']);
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
  assert.ok(errorsOf(withText(fixPipeline, 'steps.test.ok', 'steps.nope.ok')).some(e => /not a trigger or action/.test(e)));
});

test('types, fields and values are checked, with a message that names the fix', () => {
  assert.ok(errorsOf(withText(fixPipeline, 'type: github.pull_request', 'type: deploy')).some(e => /unknown type “deploy”.*no install or deploy action/.test(e)));
  assert.ok(errorsOf(withText(fixPipeline, '      title: "Fix:', '      titel: "Fix:')).some(e => /no field “titel”/.test(e)));
  assert.ok(errorsOf(withText(fixPipeline, '    timeout: 25m', '    timeout: soon')).some(e => /duration/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'model: ${vars.reviewer_model}', 'model: gpt')).some(e => /provider\/model/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'event: worker_done\n    where', 'event: nothing\n    where')).some(e => /not an event card/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'event.agent.origin', 'event.colour')).some(e => /no “colour”/.test(e)));
  assert.ok(errorsOf(withText(reviewLoop, 'event.agent.origin', 'trigger.agent.origin')).some(e => /no `trigger.` yet/.test(e)));
});

test('anchors, unknown keys and syntax errors are refused', () => {
  assert.ok(errorsOf(`${reviewLoop}x: &a 1\ny: *a\n`).some(e => /Anchors/.test(e)));
  assert.ok(errorsOf(`${reviewLoop}extra: 1\n`).some(e => /Unknown top-level key “extra”/.test(e)));
  const bad = parseWorkflow('workflow: [');
  assert.equal(bad.ok, false);
  assert.ok(bad.problems[0].line);
});

test('an action nothing leads to is an error, an unneeded trigger filter is a warning', () => {
  assert.ok(errorsOf(withText(fixPipeline, '    after: test\n    if: steps.test.ok', '    if: steps.test.ok')).some(e => /nothing ever runs it/.test(e)));
  const noWhere = parseWorkflow(withText(fixPipeline, "    where: startsWith(event.git.branch, 'fix/')\n    concurrency: { key: \"${event.git.branch}\", on_conflict: skip }\n", ''));
  assert.ok(noWhere.problems.some(p => p.level === 'warning' && /every agent.completed/.test(p.message)));
});

test('the canvas puts a card in the row after the cards it waits for, and a loop is a back edge', async () => {
  const { layoutOf } = await import('./workflows/layout.ts');
  const layout = layoutOf(parseWorkflow(reviewLoop).workflow!);
  const rows = layout.rows.map(r => r.cells.map(c => c.card.id));
  assert.deepEqual(rows, [['finished'], ['review'], ['review_back'], ['send_back', 'tell_owner'], ['fixed'], ['tell_stuck']]);
  assert.equal(layout.rows.at(-1)!.failure, true);
  assert.equal(layout.rows[2].cells[0].event?.id, 'reviewer_done');
  assert.deepEqual(layout.edges.filter(e => e.back).map(e => `${e.from}>${e.to}`), ['fixed>review']);
  const pipeline = layoutOf(parseWorkflow(fixPipeline).workflow!).rows.map(r => r.cells.map(c => c.card.id));
  assert.deepEqual(pipeline, [['finished'], ['test'], ['open_pr', 'tell_failed'], ['ci'], ['tell_pr']]);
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
  assert.ok(parseWorkflow(removeCard(fixPipeline, card('test'))).problems.some(p => /not a trigger or action|nothing ever runs it/.test(p.message)));
});
