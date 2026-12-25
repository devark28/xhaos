// The JSON Schema of a workflow file, generated from the catalog so the two
// can not drift apart. The committed copy is docs/workflows.schema.json
// (`npm run workflows:schema` rewrites it; a test fails when it is stale).
// An editor, a supervisor or a model can load it to complete and check the text.
import { CUSTOM_NAME, CUSTOM_TYPE, actionCommon, actionTypes, eventCommon, eventTypes, limitDefaults, type Param, type TypeInfo } from './catalog.ts';

type Json = Record<string, unknown>;
const TEMPLATE = '\\$\\{';
const DURATION = `^(\\d+[smhd])+$|${TEMPLATE}`;

function schemaOf(p: Param): Json {
  const base: Json = { description: p.help };
  switch (p.type) {
    case 'number': return { ...base, type: 'number' };
    case 'boolean': return { ...base, type: 'boolean' };
    case 'enum': return { ...base, enum: p.options };
    case 'duration': return { ...base, type: 'string', pattern: DURATION };
    case 'model': return { ...base, type: 'string', pattern: `^[\\w.-]+/[\\w.:-]+$|${TEMPLATE}` };
    case 'object': return { ...base, type: ['object', 'array', 'string'] };
    case 'map': return { ...base, type: 'object' };
    case 'json': return { ...base, type: ['object', 'array', 'string', 'number', 'boolean'] };
    default: return { ...base, type: 'string' };
  }
}
const idPattern = '^[a-z][a-z0-9_]*$';
const refPattern = (kinds: string[]) => `^(${kinds.join('|')})\\.[a-z][a-z0-9_]*$`;
const refs = (description: string, kinds: string[]): Json => ({
  description,
  oneOf: [{ type: 'string', pattern: refPattern(kinds) }, { type: 'array', items: { type: 'string', pattern: refPattern(kinds) }, minItems: 1 }],
});
const customType: Json = { type: 'string', pattern: CUSTOM_NAME.source };
const eventKinds = (): Json => ({ anyOf: [{ enum: eventTypes.map(t => t.type).filter(t => t !== CUSTOM_TYPE) }, customType] });
const required = (t: TypeInfo) => t.params.filter(p => p.required).map(p => p.name);

// What an event entry holds besides its settings: type, where, concurrency.
function eventBranch(t: TypeInfo): Json {
  const custom = t.type === CUSTOM_TYPE;
  const props = Object.fromEntries(t.params.map(p => [p.name, schemaOf(p)]));
  const req = required(t);
  return {
    if: { properties: { type: custom ? customType : { const: t.type } }, required: ['type'] },
    then: { properties: { type: {}, where: {}, concurrency: {}, ...props }, additionalProperties: false, ...(req.length ? { required: req } : {}) },
  };
}

// A wait's `with:` is one of two shapes: an event with a timeout, or a delay.
// Beside its own fields it takes the settings of the event it waits for, and
// only those of that event.
function waitWith(t: TypeInfo): Json {
  const own = new Set(['event', 'delay', 'where', 'timeout', 'until', 'on_timeout']);
  const extras = t.params.filter(p => !own.has(p.name));
  const props: Json = {};
  for (const p of t.params) {
    if (p.name === 'event') props.event = { description: p.help, ...eventKinds() };
    else if (p.name === 'delay' || p.name === 'timeout') props[p.name] = { type: 'string', pattern: DURATION, description: p.help };
    else if (p.name === 'where') props.where = { type: 'string', description: p.help };
    else if (p.name === 'until') props.until = { description: p.help, type: 'object', properties: { count: { type: 'integer', minimum: 2 } }, required: ['count'], additionalProperties: false };
    else props[p.name] = schemaOf(p);
  }
  const ask = (names: string[]) => names.map(n => ({ required: [n] }));
  const timeBound = ['event', 'where', 'until', 'on_timeout', 'timeout', ...extras.map(p => p.name)];
  const perEvent = eventTypes.map(e => {
    const mine = new Set(e.params.map(p => p.name));
    const req = required(e);
    return {
      if: { properties: { event: e.type === CUSTOM_TYPE ? customType : { const: e.type } }, required: ['event'] },
      then: { ...(req.length ? { required: req } : {}), not: { anyOf: ask(extras.map(p => p.name).filter(n => !mine.has(n))) } },
    };
  });
  return {
    type: 'object', properties: props, additionalProperties: false,
    oneOf: [
      { required: ['event', 'timeout'], not: { required: ['delay'] } },
      { required: ['delay'], not: { anyOf: ask(timeBound) } },
    ],
    allOf: perEvent,
  };
}

function actionBranch(t: TypeInfo): Json {
  const head = { properties: { type: { const: t.type } }, required: ['type'] };
  const req = required(t);
  let withSchema: Json;
  if (t.type === 'wait') withSchema = waitWith(t);
  else if (t.type === 'event.emit') {
    // its settings are written out: name is a custom event name.
    const [name, data, project] = t.params;
    withSchema = {
      type: 'object',
      properties: {
        name: { type: 'string', pattern: `${CUSTOM_NAME.source}|${TEMPLATE}`, description: name.help },
        data: schemaOf(data),
        project: { type: 'string', description: project.help },
      },
      required: req, additionalProperties: false,
    };
  } else withSchema = { type: 'object', properties: Object.fromEntries(t.params.map(p => [p.name, schemaOf(p)])), additionalProperties: false, ...(req.length ? { required: req } : {}) };
  if (t.type === 'run_command') (withSchema.properties as Json).run = { ...schemaOf(t.params[0]), not: { pattern: TEMPLATE } };
  const needsWith = t.type === 'wait' || req.length > 0;
  return {
    if: head,
    then: { properties: { with: withSchema }, ...(needsWith ? { required: ['with'] } : {}), ...(t.type === 'wait' ? { not: { required: ['timeout'] } } : {}) },
  };
}

function actionSchema(): Json {
  const props: Json = { type: { description: 'A built-in action.', enum: actionTypes.map(t => t.type) }, with: { type: 'object' } };
  for (const p of actionCommon) props[p.name] = p.name === 'after' ? refs(p.help, ['actions', 'events']) : p.name === 'then' ? refs(p.help, ['actions']) : schemaOf(p);
  return { type: 'object', properties: props, required: ['type'], additionalProperties: false, allOf: actionTypes.map(actionBranch) };
}

function eventSchema(): Json {
  const props: Json = { type: { description: 'The event kind, dispatched by a trigger built into Xhaos.', ...eventKinds() } };
  for (const p of eventCommon) {
    if (p.name === 'concurrency') props.concurrency = { description: p.help, type: 'object', properties: { key: { type: 'string' }, on_conflict: { enum: ['skip', 'queue'] } }, required: ['key'], additionalProperties: false };
    else props[p.name] = { type: 'string', description: p.help };
  }
  return { type: 'object', properties: props, required: ['type'], allOf: eventTypes.map(eventBranch) };
}

export function buildSchema(): Json {
  const idMap = (description: string, value: Json): Json => ({ description, type: 'object', minProperties: 1, propertyNames: { pattern: idPattern }, additionalProperties: value });
  return {
    $schema: 'http://json-schema.org/draft-07/schema#',
    $id: 'https://xhaos.dev/schemas/workflow.schema.json',
    title: 'Xhaos workflow',
    description: 'One workflow: trigger (built into Xhaos) → event (events: which dispatched events start it) → effector (actions: built-in actions, chained with then/after). References carry their kind (actions.<id>, events.<id>). Generated from the catalog: do not edit by hand.',
    type: 'object',
    required: ['workflow', 'name', 'events', 'actions'],
    additionalProperties: false,
    properties: {
      workflow: { description: 'The id: lower-case words joined by “-”.', type: 'string', pattern: '^[a-z][a-z0-9-]*$' },
      name: { description: 'A short title.', type: 'string', minLength: 1 },
      description: { type: 'string' },
      enabled: { description: 'Default true. A workflow that was never approved stays off.', type: 'boolean' },
      vars: { description: 'Names for values used in several places: ${vars.name}.', type: 'object', propertyNames: { pattern: idPattern } },
      limits: {
        description: 'What one run (or this workflow) may use at most. Defaults in brackets.',
        type: 'object', additionalProperties: false,
        properties: Object.fromEntries(Object.entries(limitDefaults).map(([k, v]) => [k, { description: `${v.help} (${v.value})`, ...(typeof v.value === 'number' ? { type: 'integer', minimum: 1 } : { type: 'string', pattern: '^(\\d+[smhd])+$' }) }])),
      },
      events: idMap('The dispatched events that start this workflow. Ids say what happened (agent_finished).', eventSchema()),
      actions: idMap('The effectors: built-in actions. Ids are verb + object (notify_owner).', actionSchema()),
      on_fail: { description: 'actions.<id>: runs when the run fails or is stopped.', type: 'string', pattern: '^actions\\.[a-z][a-z0-9_]*$' },
    },
  };
}

export const schemaText = () => `${JSON.stringify(buildSchema(), null, 2)}\n`;
