// Adding an event entry or an action to a workflow's text from the catalog: a
// skeleton with a fresh id and the required fields, as placeholders to change.
// The text stays the truth: this writes into it (comments are kept), and the
// canvas is drawn again from the result.
import { isMap, parseDocument } from 'yaml';
import { actionInfo, eventInfo, isCustom, verbObject, type Param, type TypeInfo } from './catalog.ts';

// What a required field holds until the owner changes it: a value the checker
// accepts for its type, or text that says what is missing.
const named: Record<string, unknown> = {
  'webhook.received.name': 'ci', 'agent.idle.idle_for': '10m', 'event.emit.name': 'custom.event_name',
  'agent.start.model': 'provider/model', 'model.switch.to': 'provider/model', 'model.switch.agents': { status: 'running' },
  'github.pull_request.head': 'fix/branch', 'github.pull_request.secret': 'github_token', 'github.pull_request.title': 'TODO: title',
  'agent.message.to': '${event.agent.id}', 'agent.terminate.agent': '${event.agent.id}', 'model.restore.moved': 'TODO: ${actions.<the switch>.moved}',
  'run_command.run': 'echo TODO',
};
export function placeholder(type: string, p: Param): unknown {
  const key = `${type}.${p.name}`;
  if (key in named) return named[key];
  switch (p.type) {
    case 'enum': return p.options?.[0] ?? '';
    case 'duration': return '10m';
    case 'model': return 'provider/model';
    case 'number': return 1;
    case 'boolean': return false;
    case 'object': case 'map': case 'json': return {};
    default: return `TODO: ${p.name}`;
  }
}

// The id a new part starts with: what an event says happened, or the action's verb and object.
export function suggestedId(info: TypeInfo): string {
  if (info.kind === 'action') return verbObject[info.type] ?? info.type.replace(/[^a-z0-9]+/g, '_');
  if (info.type === 'manual.run') return 'by_hand';
  if (isCustom(info.type) || info.type.startsWith('custom.')) return 'event_named';
  return info.type.replace(/[^a-z0-9]+/g, '_');
}

const fresh = (taken: Set<string>, base: string) => {
  let id = base;
  for (let n = 2; taken.has(id); n++) id = `${base}_${n}`;
  return id;
};

// insertPart: add `type` to the text, under events: or actions:, and say which id it got.
// null when the text cannot be read as YAML (fix that first).
export function insertPart(text: string, type: string): { text: string; id: string } | null {
  const info = eventInfo(type) ?? actionInfo(type);
  if (!info) return null;
  const doc = parseDocument(text, { version: '1.2' });
  if (doc.errors.length || !isMap(doc.contents)) return null;
  const section = info.kind === 'event' ? 'events' : 'actions';
  const taken = new Set<string>();
  const ids = (key: string) => { const m = doc.get(key, true); return isMap(m) ? m.items.map(i => String((i.key as { value?: unknown }).value)) : []; };
  for (const k of ['events', 'actions']) for (const id of ids(k)) taken.add(id);
  const id = fresh(taken, suggestedId(info));

  const entry: Record<string, unknown> = { type: isCustom(type) || type === 'custom.<name>' ? 'custom.event_name' : type };
  const own = info.params.filter(p => p.required);
  if (info.kind === 'event') for (const p of own) entry[p.name] = placeholder(info.type, p);
  else {
    // It must be reached: after the last action, or else the first event.
    const after = ids('actions').at(-1) ? `actions.${ids('actions').at(-1)}` : ids('events')[0] ? `events.${ids('events')[0]}` : '';
    if (after) entry.after = after;
    const w: Record<string, unknown> = Object.fromEntries(own.map(p => [p.name, placeholder(info.type, p)]));
    // A wait needs something to wait for: a time, until the owner changes it.
    if (info.type === 'wait') w.delay = '10m';
    // Moving agents back names the move it undoes, when the file has one.
    if (info.type === 'model.restore') {
      const acts = doc.get('actions', true);
      const sw = isMap(acts) ? acts.items.find(i => isMap(i.value) && i.value.get('type') === 'model.switch') : undefined;
      if (sw) w.moved = `\${actions.${String((sw.key as { value?: unknown }).value)}.moved}`;
    }
    if (Object.keys(w).length) entry.with = w;
  }

  if (!isMap(doc.get(section, true))) {
    // A missing section goes where the text expects it: events, then actions, then on_fail.
    const pair = doc.createPair(section, doc.createNode({}));
    const items = doc.contents.items as unknown as { key: unknown }[];
    const before = (section === 'events' ? ['actions', 'on_fail'] : ['on_fail']).map(k => items.findIndex(i => (i.key as { value?: unknown }).value === k)).filter(i => i >= 0);
    const had = items.findIndex(i => (i.key as { value?: unknown }).value === section);
    if (had >= 0) items.splice(had, 1, pair as unknown as { key: unknown });
    else items.splice(before.length ? Math.min(...before) : items.length, 0, pair as unknown as { key: unknown });
  }
  doc.setIn([section, id], doc.createNode(entry));
  return { text: doc.toString({ lineWidth: 0 }), id };
}
