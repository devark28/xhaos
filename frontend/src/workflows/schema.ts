// The JSON Schema of a workflow file, generated from the catalog so the two
// can not drift apart. The committed copy is docs/workflows.schema.json
// (`npm run workflows:schema` rewrites it; a test fails when it is stale).
// An editor, a supervisor or a model can load it to complete and check the text.
import { CUSTOM_NAME, CUSTOM_TYPE, actionCommon, actionTypes, eventTypes, limitDefaults, whenParams, type Param, type TypeInfo } from './catalog.ts';

type Json = Record<string, unknown>;
const TEMPLATE = '\\$\\{';

function schemaOf(p: Param): Json {
  const base: Json = { description: p.help };
  switch (p.type) {
    case 'number': return { ...base, type: 'number' };
    case 'boolean': return { ...base, type: 'boolean' };
    case 'enum': return { ...base, enum: p.options };
    case 'duration': return { ...base, type: 'string', pattern: `^(\\d+[smhd])+$|${TEMPLATE}` };
    case 'model': return { ...base, type: 'string', pattern: `^[\\w.-]+/[\\w.:-]+$|${TEMPLATE}` };
    case 'object': return { ...base, type: ['object', 'array', 'string'] };
    default: return { ...base, type: 'string' };
  }
}
const listOrOne = (description: string): Json => ({ description, oneOf: [{ type: 'string' }, { type: 'array', items: { type: 'string' }, minItems: 1 }] });
const idPattern = '^[a-z][a-z0-9_]*$';

function typeBranch(t: TypeInfo, nested: boolean): Json {
  const props = Object.fromEntries(t.params.map(p => [p.name, schemaOf(p)]));
  const required = t.params.filter(p => p.required).map(p => p.name);
  if (!nested) return { if: { properties: { type: { const: t.type } }, required: ['type'] }, then: { properties: { type: { const: t.type }, ...props }, required: ['type', ...required], additionalProperties: false } };
  const withSchema: Json = { type: 'object', properties: props, additionalProperties: false, ...(required.length ? { required } : {}) };
  return {
    if: { properties: { type: { const: t.type } }, required: ['type'] },
    then: { properties: { with: withSchema }, ...(required.length ? { required: ['with'] } : {}) },
  };
}

function whenSchema(): Json {
  const props: Json = {};
  for (const p of whenParams) props[p.name] = p.name === 'after' ? listOrOne(p.help) : schemaOf(p);
  props.until = { description: 'count: N waits for N matching events (a join).', type: 'object', properties: { count: { type: 'integer', minimum: 2 } }, required: ['count'], additionalProperties: false };
  props.concurrency = { description: 'key: one run per key; on_conflict: skip or queue.', type: 'object', properties: { key: { type: 'string' }, on_conflict: { enum: ['skip', 'queue'] } }, required: ['key'], additionalProperties: false };
  return {
    type: 'object', properties: props, required: ['event'], additionalProperties: false,
    // a wait must end
    if: { required: ['after'] }, then: { required: ['timeout'] },
  };
}

function actionSchema(): Json {
  const props: Json = { type: { enum: actionTypes.map(t => t.type) }, with: { type: 'object' } };
  for (const p of actionCommon) props[p.name] = p.name === 'after' ? listOrOne(p.help) : schemaOf(p);
  return {
    type: 'object', properties: props, required: ['type'], additionalProperties: false,
    allOf: actionTypes.map(t => typeBranch(t, true)),
  };
}

function eventSchema(): Json {
  return {
    // custom.<name> is any name that fits the pattern: one branch for all of them.
    type: 'object', properties: { type: { anyOf: [{ enum: eventTypes.map(t => t.type).filter(t => t !== CUSTOM_TYPE) }, { type: 'string', pattern: CUSTOM_NAME.source }] } }, required: ['type'],
    allOf: eventTypes.map(t => (t.type === CUSTOM_TYPE
      ? { if: { properties: { type: { type: 'string', pattern: CUSTOM_NAME.source } }, required: ['type'] }, then: { properties: { type: { type: 'string', pattern: CUSTOM_NAME.source }, ...Object.fromEntries(t.params.map(p => [p.name, schemaOf(p)])) }, required: ['type', ...t.params.filter(p => p.required).map(p => p.name)], additionalProperties: false } }
      : typeBranch(t, false))),
  };
}

export function buildSchema(): Json {
  const idMap = (value: Json): Json => ({ type: 'object', propertyNames: { pattern: idPattern }, additionalProperties: value });
  return {
    $schema: 'http://json-schema.org/draft-07/schema#',
    $id: 'https://xhaos.dev/schemas/workflow.schema.json',
    title: 'Xhaos workflow',
    description: 'One workflow: events (what happened), when cards (an event plus conditions) and actions (what to do). Generated from frontend/src/workflows/catalog.ts: do not edit by hand.',
    type: 'object',
    required: ['workflow', 'name', 'events', 'when', 'actions'],
    additionalProperties: false,
    properties: {
      workflow: { description: 'The id: lower-case words joined by “-”.', type: 'string', pattern: '^[a-z][a-z0-9-]*$' },
      name: { description: 'A short title.', type: 'string', minLength: 1 },
      description: { type: 'string' },
      enabled: { description: 'Default true. A workflow that was never approved stays off.', type: 'boolean' },
      vars: { description: 'Names for values used in several cards: ${vars.name}.', type: 'object', propertyNames: { pattern: idPattern } },
      limits: {
        description: 'What one run (or this workflow) may use at most. Defaults in brackets.',
        type: 'object', additionalProperties: false,
        properties: Object.fromEntries(Object.entries(limitDefaults).map(([k, v]) => [k, { description: `${v.help} (${v.value})`, ...(typeof v.value === 'number' ? { type: 'integer', minimum: 1 } : { type: 'string', pattern: '^(\\d+[smhd])+$' }) }])),
      },
      events: idMap(eventSchema()),
      when: idMap(whenSchema()),
      actions: idMap(actionSchema()),
      on_fail: { description: 'An action card that runs when a run fails or is stopped.', type: 'string', pattern: idPattern },
    },
  };
}

export const schemaText = () => `${JSON.stringify(buildSchema(), null, 2)}\n`;
