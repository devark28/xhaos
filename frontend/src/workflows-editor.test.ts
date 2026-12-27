import test from 'node:test';
import assert from 'node:assert/strict';
import { parse } from 'yaml';
import { allTypes } from './workflows/catalog.ts';
import { insertPart } from './workflows/insert.ts';
import { parseWorkflow } from './workflows/model.ts';
import { suggest, type Suggestions } from './workflows/suggest.ts';

const errorsOf = (text: string) => parseWorkflow(text).problems.filter(p => p.level === 'error').map(p => p.message);

const base = `# a note that must survive
workflow: demo
name: Demo
events:
  done:
    type: agent.completed
    where: event.agent.origin != 'workflow'
actions:
  # the first step
  notify_owner:
    type: notify
    with:
      message: hi   # kept too
`;

// ---- the catalog panel: insert a skeleton -----------------------------------

test('insert: every type of the catalog gives text the checker takes (bar the TODOs it says)', () => {
  for (const t of allTypes) {
    const r = insertPart(base, t.type)!;
    assert.ok(r, t.type);
    const doc = parse(r.text);
    const where = t.kind === 'event' ? doc.events : doc.actions;
    assert.ok(where[r.id], `${t.type} lands under ${t.kind}s as ${r.id}`);
    assert.equal(where[r.id].type, t.type === 'custom.<name>' ? 'custom.event_name' : t.type);
    assert.deepEqual(errorsOf(r.text), [], t.type);
  }
});

test('insert: an action gets a verb_object id, its required fields as placeholders, and a way in', () => {
  const r = insertPart(base, 'agent.start')!;
  assert.equal(r.id, 'start_agent');
  const a = parse(r.text).actions.start_agent;
  assert.deepEqual(Object.keys(a.with).sort(), ['model', 'task']);
  assert.equal(a.after, 'actions.notify_owner');
});

test('insert: a taken id gets a number, and comments are kept', () => {
  const once = insertPart(base, 'notify')!;
  assert.equal(once.id, 'notify_owner_2');
  const twice = insertPart(once.text, 'notify')!;
  assert.equal(twice.id, 'notify_owner_3');
  assert.match(twice.text, /# a note that must survive/);
  assert.match(twice.text, /# the first step/);
  assert.match(twice.text, /# kept too/);
});

test('insert: a workflow with no events or actions gets the section, events before actions', () => {
  const bare = 'workflow: t\nname: T\n';
  const a = insertPart(bare, 'notify')!;
  const e = insertPart(a.text, 'manual.run')!;
  assert.deepEqual(Object.keys(parse(e.text)), ['workflow', 'name', 'events', 'actions']);
  assert.equal(e.id, 'by_hand');
  assert.deepEqual(errorsOf(e.text), []);
});

test('insert: a wait waits a time until changed, and a restore names the switch the file has', () => {
  assert.equal(parse(insertPart(base, 'wait')!.text).actions.wait_for_event.with.delay, '10m');
  const sw = insertPart(base, 'model.switch')!;
  const back = insertPart(sw.text, 'model.restore')!;
  assert.equal(parse(back.text).actions.restore_model.with.moved, '${actions.switch_model.moved}');
});

test('insert: text that is not YAML is left alone', () => {
  assert.equal(insertPart('events: [oops\n  x: y', 'notify'), null);
  assert.equal(insertPart(base, 'nonsense.type'), null);
});

// ---- suggestions while typing ------------------------------------------------

// `|` marks the cursor.
const at = (marked: string, explicit = false): { s: Suggestions | null; text: string; cursor: number } => {
  const cursor = marked.indexOf('|');
  const text = marked.replace('|', '');
  return { s: suggest(text, cursor, explicit), text, cursor };
};
const labels = (s: Suggestions | null) => (s ? s.items.map(i => i.label) : []);
const doc = (cursorLine: string) => base.replace('      message: hi   # kept too\n', cursorLine);

test('suggest: type under events lists the event kinds, with a description', () => {
  const { s, text } = at('workflow: t\nname: T\nevents:\n  go:\n    type: |\n');
  assert.ok(labels(s).includes('agent.completed') && labels(s).includes('manual.run') && labels(s).includes('webhook.received'));
  assert.ok(!labels(s).includes('notify'), 'no action types under events');
  assert.ok(s!.items.every(i => i.detail));
  assert.equal(s!.from, text.length - 1);
});

test('suggest: type under actions lists the action types, narrowed by what is typed', () => {
  const all = at('workflow: t\nname: T\nactions:\n  say:\n    type: |\n').s;
  assert.ok(labels(all).includes('notify') && labels(all).includes('wait') && !labels(all).includes('agent.completed'));
  const some = at('workflow: t\nname: T\nactions:\n  say:\n    type: agent.m|\n');
  assert.deepEqual(labels(some.s), ['agent.message']);
  assert.equal(some.text.slice(some.s!.from, some.s!.to), 'agent.m');
});

test('suggest: nothing when the value is already exactly right', () => {
  assert.equal(at('workflow: t\nactions:\n  say:\n    type: notify|\n').s, null);
});

test('suggest: then: actions. lists the ids in the file, with their type', () => {
  const t = `${base}  second:\n    type: wait\n    then: actions.|\n`;
  const { s, text } = at(t);
  assert.deepEqual(labels(s), ['actions.notify_owner', 'actions.second']);
  assert.equal(s!.items[0].detail, 'notify');
  assert.equal(text.slice(s!.from, s!.to), 'actions.');
});

test('suggest: after: offers events. too; then: does not; a list item works', () => {
  const t = `${base}  second:\n    type: wait\n    after: |\n`;
  assert.deepEqual(labels(at(t).s), ['actions.notify_owner', 'actions.second', 'events.done']);
  assert.ok(!labels(at(`${base}  second:\n    type: wait\n    then: |\n`).s).includes('events.done'));
  const list = at(`${base}  second:\n    type: wait\n    after:\n      - ev|\n`);
  assert.deepEqual(labels(list.s), ['events.done']);
});

test('suggest: on_fail at the root lists the actions', () => {
  assert.deepEqual(labels(at(`${base}on_fail: |\n`).s), ['actions.notify_owner']);
});

test('suggest: ${ roots, then event.<fields of the kinds this workflow starts on>', () => {
  const roots = at(doc('      message: ${|\n')).s;
  for (const r of ['event', 'actions', 'vars', 'run']) assert.ok(labels(roots).includes(r), r);
  const ev = at(doc('      message: ${event.|}\n')).s;
  assert.ok(labels(ev).includes('agent') && labels(ev).includes('git') && labels(ev).includes('result'));
  assert.ok(!labels(ev).includes('body'), 'a webhook field is not offered on an agent event');
  const manual = at(`workflow: t\nevents:\n  by_hand:\n    type: manual.run\nactions:\n  say:\n    type: notify\n    with:\n      message: \${event.|}\n`).s;
  assert.deepEqual(labels(manual).sort(), ['by', 'data', 'workflow']);
});

test('suggest: event.agent. gives the agent’s fields', () => {
  const s = at(doc('      message: ${event.agent.t|}\n')).s;
  assert.deepEqual(labels(s), ['title']);
  assert.deepEqual(labels(at(doc('      message: ${event.agent.|}\n')).s), ['id', 'title', 'parent', 'project', 'provider', 'model', 'origin', 'workflow']);
});

test('suggest: actions.<id>. gives that action’s outputs; vars. and run. give theirs', () => {
  const t = base.replace('actions:\n', 'vars:\n  limit: 3\n  who: me\nactions:\n  start:\n    type: agent.start\n    with:\n      task: x\n      model: a/b\n') + '  show:\n    type: notify\n    with:\n      message: ${actions.start.|}\n';
  const out = at(t).s;
  assert.ok(labels(out).includes('agent'), 'the outputs of agent.start');
  assert.ok(!labels(out).includes('message'), 'not the params');
  assert.deepEqual(labels(at(t.replace('${actions.start.|}', '${vars.|}')).s), ['limit', 'who']);
  assert.ok(labels(at(t.replace('${actions.start.|}', '${run.|}')).s).includes('started_by'));
  assert.deepEqual(labels(at(t.replace('${actions.start.|}', '${actions.|}')).s), ['start', 'notify_owner', 'show']);
});

test('suggest: where: is an expression without ${', () => {
  const t = at(base.replace("    where: event.agent.origin != 'workflow'", '    where: event.agent.or|'));
  assert.deepEqual(labels(t.s), ['origin']);
});

test('suggest: keys valid in an event entry, an action, and a with', () => {
  const event = at(base.replace('    where:', '    |\n    where:'), true).s;
  assert.ok(labels(event).includes('concurrency') && labels(event).includes('project') && !labels(event).includes('type') && !labels(event).includes('where'));
  const action = at(base.replace('    with:', '    th|\n    with:')).s;
  assert.deepEqual(labels(action), ['then']);
  const withKeys = at(doc('      |\n'), true).s;
  assert.deepEqual(labels(withKeys), ['message', 'link', 'webhook']);
  const more = at(base.replace('      message: hi   # kept too\n', '      message: hi\n      |\n'), true).s;
  assert.deepEqual(labels(more), ['link', 'webhook'], 'message is already there');
});

test('suggest: the root keys not yet present', () => {
  const s = at('workflow: t\nname: T\nev|\n').s;
  assert.deepEqual(labels(s), ['events']);
  assert.ok(!labels(at('workflow: t\nname: T\n|\n', true).s).includes('name'));
});

test('suggest: a fixed value offers the allowed ones; unknown places offer nothing', () => {
  const s = at(`${base}    on_error: |\n`.replace('    on_error', '    on_error')).s;
  assert.deepEqual(labels(s), ['fail', 'continue', 'retry']);
  assert.equal(at('workflow: t\nname: Some na|\n').s, null);
  assert.equal(at('workflow: t\nname: T\n|\n').s, null, 'an empty line says nothing unless asked');
});

test('suggest: a wait’s with: event lists event kinds, and incoming. gives that kind’s fields', () => {
  const w = `workflow: t\nname: T\nactions:\n  hold:\n    type: wait\n    with:\n      event: |\n`;
  assert.ok(labels(at(w).s).includes('agent.completed'));
  const inc = at(`workflow: t\nname: T\nactions:\n  hold:\n    type: wait\n    with:\n      event: webhook.received\n      timeout: 1h\n      where: incoming.|\n`).s;
  assert.deepEqual(labels(inc).sort(), ['body', 'workflow']);
});
