// The Workflows language: parse the text (YAML, or JSON, which is YAML), check
// it, and give the canvas what it needs (cards, the line each one sits on).
// The text is the source of truth; nothing here keeps state of its own.
//
// PROTOTYPE: this is the checker the real engine would run before saving a
// workflow. Its messages are written for a model to read and fix the text.
import { LineCounter, isMap, parseDocument, visit } from 'yaml';
import { actionCommon, actionInfo, actionTypes, eventInfo, eventTypes, expressionRoots, functions, limitDefaults, runFields, triggerFields, triggerParams, type CardKind, type Param, type TypeInfo } from './catalog.ts';

export interface Card {
  id: string;
  kind: CardKind;
  type: string; // events and actions: their type; triggers: 'trigger'
  data: Record<string, any>;
  line: number; // 1-based, where the card starts and ends in the text
  endLine: number;
}
export interface Problem { level: 'error' | 'warning'; message: string; card?: string; line?: number }
export interface Workflow {
  id: string;
  name: string;
  description: string;
  enabled: boolean;
  migratedFrom?: string;
  vars: Record<string, unknown>;
  limits: Record<string, unknown>;
  onFail?: string;
  cards: Card[];
}
export interface Parsed { workflow: Workflow | null; problems: Problem[]; ok: boolean }

export const ID = /^[a-z][a-z0-9_]*$/;
const SLUG = /^[a-z][a-z0-9-]*$/;
const DURATION = /^(\d+[smhd])+$/;
const MODEL = /^[\w.-]+\/[\w.:-]+$/;
const ROOT_KEYS = ['workflow', 'name', 'description', 'enabled', 'migrated_from', 'vars', 'limits', 'events', 'triggers', 'actions', 'on_fail'];
const SECTIONS: [string, CardKind][] = [['events', 'event'], ['triggers', 'trigger'], ['actions', 'action']];

export const toList = (v: unknown): string[] => (v == null || v === '' ? [] : Array.isArray(v) ? v.map(String) : [String(v)]);
const isTemplate = (v: unknown) => typeof v === 'string' && v.includes('${');
const plain = (v: unknown): v is Record<string, any> => typeof v === 'object' && v !== null && !Array.isArray(v);

export function parseWorkflow(text: string): Parsed {
  const problems: Problem[] = [];
  const lines = new LineCounter();
  const doc = parseDocument(text, { lineCounter: lines, version: '1.2', uniqueKeys: true, merge: false });
  const lineAt = (offset: number) => lines.linePos(offset).line;
  for (const e of doc.errors) problems.push({ level: 'error', message: e.message.split('\n')[0], line: e.linePos?.[0].line });
  if (doc.errors.length) return { workflow: null, problems, ok: false };
  let alias = 0;
  visit(doc, { Alias(_key, node) { if (!alias) alias = node.range ? lineAt(node.range[0]) : 1; } });
  if (alias) problems.push({ level: 'error', message: 'Anchors and aliases (&x, *x) are not allowed. Write the value out.', line: alias });
  const root = doc.toJS() as unknown;
  if (!plain(root)) return { workflow: null, problems: [...problems, { level: 'error', message: 'A workflow is a mapping: it starts with `workflow: <id>`.', line: 1 }], ok: false };

  const err = (message: string, card?: string, line?: number) => problems.push({ level: 'error', message, card, line: line ?? (card ? cardLine.get(card) : undefined) });
  const warn = (message: string, card?: string) => problems.push({ level: 'warning', message, card, line: card ? cardLine.get(card) : undefined });
  const cardLine = new Map<string, number>();

  for (const key of Object.keys(root)) if (!ROOT_KEYS.includes(key)) err(`Unknown top-level key “${key}”. Allowed: ${ROOT_KEYS.join(', ')}.`, undefined, keyLine(key));
  function keyLine(key: string) {
    const pair = isMap(doc.contents) ? doc.contents.items.find(p => String((p.key as any)?.value) === key) : undefined;
    const r = (pair?.key as any)?.range as number[] | undefined;
    return r ? lineAt(r[0]) : undefined;
  }
  if (typeof root.workflow !== 'string' || !SLUG.test(root.workflow)) err('`workflow:` is the workflow’s id: lower-case words joined by “-”, e.g. review-loop.', undefined, keyLine('workflow') ?? 1);
  if (typeof root.name !== 'string' || !root.name.trim()) err('`name:` is required: a short title.', undefined, keyLine('name') ?? 1);

  // ---- the cards
  const cards: Card[] = [];
  for (const [section, kind] of SECTIONS) {
    const node = doc.get(section, true) as any;
    if (node == null) continue;
    if (!isMap(node)) { err(`\`${section}:\` is a mapping of id → card.`, undefined, keyLine(section)); continue; }
    for (const pair of node.items) {
      const id = String((pair.key as any).value);
      const start = lineAt((pair.key as any).range[0]);
      const endOffset = (pair.value as any)?.range?.[1] ?? (pair.key as any).range[1];
      const end = Math.max(start, lineAt(Math.max(0, endOffset - 1)));
      cardLine.set(id, start);
      const data = (root[section] as any)?.[id];
      if (!ID.test(id)) err(`“${id}” is not a card id: use lower-case words joined by “_”, starting with a letter.`, id, start);
      if (cards.some(c => c.id === id)) { err(`The id “${id}” is used twice. Ids are unique across events, triggers and actions.`, id, start); continue; }
      if (!plain(data)) { err(`Card “${id}” must be a mapping.`, id, start); continue; }
      cards.push({ id, kind, type: kind === 'trigger' ? 'trigger' : String(data.type ?? ''), data, line: start, endLine: end });
    }
  }
  const byId = new Map(cards.map(c => [c.id, c]));
  if (!cards.some(c => c.kind === 'trigger')) err('A workflow needs at least one trigger: it is what starts a run.');
  if (!cards.some(c => c.kind === 'action')) err('A workflow needs at least one action: it is what a run does.');

  const vars = plain(root.vars) ? root.vars : {};
  const limits = plain(root.limits) ? root.limits : {};
  for (const [k, v] of Object.entries(limits)) {
    if (!(k in limitDefaults)) err(`Unknown limit “${k}”. Limits: ${Object.keys(limitDefaults).join(', ')}.`, undefined, keyLine('limits'));
    else if (k === 'runtime' ? typeof v !== 'string' || !DURATION.test(v) : !Number.isInteger(v) || (v as number) < 1) err(`Limit “${k}” must be ${k === 'runtime' ? 'a duration such as 12h' : 'a whole number of 1 or more'}.`, undefined, keyLine('limits'));
  }
  for (const k of Object.keys(vars)) if (!ID.test(k)) err(`Variable “${k}”: use lower-case words joined by “_”.`, undefined, keyLine('vars'));
  const onFail = typeof root.on_fail === 'string' ? root.on_fail : undefined;
  if (root.on_fail != null && (!onFail || byId.get(onFail)?.kind !== 'action')) err('`on_fail:` names an action card: it runs when a run fails or is stopped.', undefined, keyLine('on_fail'));

  // ---- each card on its own
  for (const c of cards) {
    if (c.kind === 'event') checkEvent(c);
    else if (c.kind === 'trigger') checkTrigger(c);
    else checkAction(c);
  }
  function params(c: Card, defs: Param[], values: Record<string, any>, where: string) {
    const known = defs.map(p => p.name);
    for (const k of Object.keys(values)) if (!known.includes(k)) err(`${where} has no field “${k}”.${known.length ? ` It takes: ${known.join(', ')}.` : ' It takes no fields.'}`, c.id);
    for (const p of defs) {
      const v = values[p.name];
      if (v == null || v === '') { if (p.required) err(`${where} needs “${p.name}”: ${p.help}`, c.id); continue; }
      if (typeof v === 'string' && isTemplate(v) && p.type !== 'enum') continue; // checked when the run starts
      const bad = (what: string) => err(`${where}: “${p.name}” must be ${what}.`, c.id);
      if (p.type === 'enum' && !(p.options ?? []).includes(String(v))) bad(`one of ${(p.options ?? []).join(', ')}`);
      else if (p.type === 'number' && typeof v !== 'number') bad('a number');
      else if (p.type === 'duration' && !(typeof v === 'string' && DURATION.test(v))) bad('a duration such as 90s, 30m, 24h or 2d');
      else if (p.type === 'model' && !(typeof v === 'string' && MODEL.test(v))) bad('provider/model, e.g. openai/gpt-6');
      else if ((p.type === 'string' || p.type === 'text') && typeof v !== 'string' && !(p.name === 'after' && Array.isArray(v) && v.every(x => typeof x === 'string'))) bad('text');
    }
  }
  function checkEvent(c: Card) {
    const info = eventInfo(c.type);
    if (!info) { err(`Event “${c.id}” has ${c.type ? `unknown type “${c.type}”` : 'no type'}. Types: ${typesOf('event')}.`, c.id); return; }
    const { type: _type, ...rest } = c.data;
    params(c, info.params, rest, `Event “${c.id}” (${c.type})`);
  }
  function checkTrigger(c: Card) {
    params(c, triggerParams, c.data, `Trigger “${c.id}”`);
    const ev = typeof c.data.event === 'string' ? byId.get(c.data.event) : undefined;
    if (c.data.event != null && ev?.kind !== 'event') err(`Trigger “${c.id}”: “event: ${c.data.event}” is not an event card. Events: ${cards.filter(x => x.kind === 'event').map(x => x.id).join(', ') || 'none yet'}.`, c.id);
    if (c.data.after != null) {
      if (c.data.timeout == null) err(`Trigger “${c.id}” waits (it has \`after\`), so it needs a \`timeout\`: a wait without an end is how a run gets stuck for ever.`, c.id);
      for (const a of toList(c.data.after)) if (byId.get(a)?.kind === undefined || byId.get(a)?.kind === 'event') err(`Trigger “${c.id}”: after “${a}” is not a trigger or action card.`, c.id);
    } else if (c.data.timeout != null || c.data.on_timeout != null) warn(`Trigger “${c.id}” starts runs, so timeout and on_timeout do nothing here.`, c.id);
    if (c.data.until != null && !(plain(c.data.until) && Number.isInteger(c.data.until.count) && c.data.until.count > 1)) err(`Trigger “${c.id}”: until must be { count: N } with N of 2 or more.`, c.id);
    if (c.data.concurrency != null && !(plain(c.data.concurrency) && typeof c.data.concurrency.key === 'string' && ['skip', 'queue', undefined].includes(c.data.concurrency.on_conflict))) err(`Trigger “${c.id}”: concurrency must be { key: "…", on_conflict: skip | queue }.`, c.id);
    if (c.data.after == null && ev && /^agent\./.test(String(eventInfo(ev.type)?.type)) && c.data.where == null && c.data.concurrency == null) warn(`Trigger “${c.id}” starts a run for every ${ev.type} event. Add a \`where\` or a \`concurrency\` key.`, c.id);
  }
  function checkAction(c: Card) {
    const info = actionInfo(c.type);
    if (!info) { err(`Action “${c.id}” has ${c.type ? `unknown type “${c.type}”` : 'no type'}. Types: ${typesOf('action')}. There is no install or deploy action, on purpose.`, c.id); return; }
    const { type: _type, with: w, ...top } = c.data;
    params(c, [...actionCommon], top, `Action “${c.id}”`);
    if (w != null && !plain(w)) err(`Action “${c.id}”: \`with:\` is a mapping of the type’s fields.`, c.id);
    params(c, info.params, plain(w) ? w : {}, `Action “${c.id}” (${c.type})`);
    if (c.data.on_error === 'retry' && c.data.retries == null) warn(`Action “${c.id}” retries twice by default (retries: 2).`, c.id);
    const after = toList(c.data.after);
    if (!after.length && onFail !== c.id) err(`Action “${c.id}” has no \`after\`, so nothing ever runs it. Say which card it follows${onFail ? '' : ', or name it in `on_fail:`'}.`, c.id);
    for (const a of after) if (!byId.has(a) || byId.get(a)!.kind === 'event') err(`Action “${c.id}”: after “${a}” is not a trigger or action card.`, c.id);
    if (after.includes(c.id)) err(`Action “${c.id}” cannot come after itself. For a loop, go through another card.`, c.id);
  }
  function typesOf(kind: 'event' | 'action') { return (kind === 'event' ? eventTypesList() : actionTypesList()).join(', '); }

  // ---- the graph: loops, cards nothing reaches, references
  const flow = cards.filter(c => c.kind !== 'event');
  const succ = new Map<string, string[]>(flow.map(c => [c.id, []]));
  for (const c of flow) for (const a of toList(c.data.after)) if (succ.has(a) && !(a === c.id)) succ.get(a)!.push(c.id);
  const starts = flow.filter(c => c.kind === 'trigger' && c.data.after == null).map(c => c.id);
  const seen = new Set<string>(), onStack: string[] = [];
  const loops: string[][] = [];
  const walk = (id: string) => {
    seen.add(id); onStack.push(id);
    for (const s of succ.get(id) ?? []) {
      const at = onStack.indexOf(s);
      if (at >= 0) loops.push(onStack.slice(at));
      else if (!seen.has(s)) walk(s);
    }
    onStack.pop();
  };
  [...starts, ...(onFail && succ.has(onFail) ? [onFail] : [])].forEach(s => { if (!seen.has(s)) walk(s); });
  for (const id of succ.keys()) if (!seen.has(id)) { err(`“${id}” can never run: no starting trigger leads to it.`, id); walk(id); }
  for (const loop of loops) if (!loop.some(id => Number(byId.get(id)!.data.max_visits) > 1)) err(`Loop ${[...loop, loop[0]].join(' → ')} has no \`max_visits\`. Put \`max_visits: 3\` (or so) on one card of the loop, so it cannot go on for ever.`, loop[0]);
  const reach = (from: string, acc = new Set<string>()) => { for (const s of succ.get(from) ?? []) if (!acc.has(s)) { acc.add(s); reach(s, acc); } return acc; };
  const before = new Map<string, Set<string>>(flow.map(c => [c.id, new Set(flow.filter(o => reach(o.id).has(c.id)).map(o => o.id))]));
  const startFields = new Set<string>(triggerFields.map(f => f.name));
  for (const t of flow.filter(c => c.kind === 'trigger' && c.data.after == null)) for (const f of eventInfo(String(byId.get(String(t.data.event))?.type))?.fields ?? []) startFields.add(f.name);
  const eventFieldsOf = (c: Card) => new Set((eventInfo(String(byId.get(String(c.data.event))?.type))?.fields ?? []).map(f => f.name));

  const refs = (c: Card, label: string, text: string, expr: boolean, scope: { event?: Set<string>; trigger: boolean }) => {
    const code = (expr ? text : [...text.matchAll(/\$\{([^}]*)\}/g)].map(m => m[1]).join(' ; ')).replace(/'[^']*'|"[^"]*"/g, "''");
    if (!code.trim()) return;
    for (const m of code.matchAll(/\b([A-Za-z_]\w*)\s*\(/g)) if (!functions.includes(m[1])) err(`${label}: unknown function “${m[1]}”. Functions: ${functions.join(', ')}.`, c.id);
    for (const m of code.matchAll(/(?<![.\w])(steps|trigger|event|vars|run)\.([A-Za-z_]\w*)/g)) {
      const [, root, name] = m;
      if (!expressionRoots.includes(root)) continue;
      if (root === 'event') { if (!scope.event) err(`${label}: \`event.\` only exists in a trigger’s \`where\`. Here use \`trigger.\` (the event that started the run) or \`steps.<id>\`.`, c.id); else if (!scope.event.has(name)) err(`${label}: this event has no “${name}”. It has: ${[...scope.event].join(', ')}.`, c.id); }
      else if (root === 'trigger') { if (!scope.trigger) err(`${label}: a starting trigger has no \`trigger.\` yet: use \`event.\`.`, c.id); else if (!startFields.has(name)) err(`${label}: the starting event has no “${name}”. It has: ${[...startFields].join(', ')}.`, c.id); }
      else if (root === 'vars') { if (!(name in vars)) err(`${label}: no variable “${name}”. Define it under \`vars:\`.`, c.id); }
      else if (root === 'run') { if (!runFields.includes(name)) err(`${label}: run has no “${name}”. It has: ${runFields.join(', ')}.`, c.id); }
      else {
        const target = byId.get(name);
        if (!target || target.kind === 'event') err(`${label}: “steps.${name}” is not a trigger or action card.`, c.id);
        else if (!before.get(c.id)?.has(name) && c.id !== onFail) err(`${label}: “steps.${name}” may not have run when “${c.id}” runs. Only cards that come before it can be read.`, c.id);
        else if (target.kind === 'action') {
          const field = code.slice(m.index! + m[0].length).match(/^\.([A-Za-z_]\w*)/)?.[1];
          const fields = (actionInfo(target.type)?.fields ?? []).map(f => f.name);
          if (field && fields.length && !fields.includes(field)) err(`${label}: “steps.${name}” (${target.type}) has no “${field}”. It has: ${fields.join(', ')}.`, c.id);
        }
      }
    }
  };
  const scan = (c: Card, label: string, v: unknown, scope: { event?: Set<string>; trigger: boolean }) => {
    if (typeof v === 'string') refs(c, label, v, false, scope);
    else if (Array.isArray(v)) v.forEach(x => scan(c, label, x, scope));
    else if (plain(v)) Object.values(v).forEach(x => scan(c, label, x, scope));
  };
  for (const c of flow) {
    if (c.kind === 'trigger') {
      const starting = c.data.after == null;
      const scope = { event: eventFieldsOf(c), trigger: !starting };
      if (typeof c.data.where === 'string') refs(c, `Trigger “${c.id}” where`, c.data.where, true, scope);
      if (plain(c.data.concurrency)) scan(c, `Trigger “${c.id}” concurrency key`, c.data.concurrency.key, { event: scope.event, trigger: false });
    } else {
      const scope = { trigger: true };
      if (typeof c.data.if === 'string') refs(c, `Action “${c.id}” if`, c.data.if, true, scope);
      scan(c, `Action “${c.id}”`, c.data.with, scope);
    }
  }

  const ok = !problems.some(p => p.level === 'error');
  const workflow: Workflow = {
    id: String(root.workflow ?? ''), name: String(root.name ?? ''), description: typeof root.description === 'string' ? root.description : '',
    enabled: root.enabled !== false, migratedFrom: typeof root.migrated_from === 'string' ? root.migrated_from : undefined,
    vars, limits, onFail, cards,
  };
  return { workflow, problems, ok };
}

const eventTypesList = () => eventTypes.map(t => t.type);
const actionTypesList = () => actionTypes.map(t => t.type);

// What a card needs to be drawn: a one-line summary of what it does.
export function summaryOf(c: Card): string {
  if (c.kind === 'trigger') {
    const bits: string[] = [];
    if (c.data.where) bits.push(`where ${String(c.data.where)}`);
    if (c.data.until?.count) bits.push(`${c.data.until.count} events`);
    return bits.join(' · ') || (c.data.after ? 'waits for the event' : 'every time');
  }
  const info: TypeInfo | undefined = c.kind === 'event' ? eventInfo(c.type) : actionInfo(c.type);
  const values = c.kind === 'event' ? c.data : (c.data.with ?? {});
  try { return info?.summary?.(values) ?? ''; } catch { return ''; }
}

// The marks drawn on a card: the settings that change when it runs.
export function badgesOf(c: Card): string[] {
  const d = c.data, out: string[] = [];
  if (c.kind === 'trigger') {
    out.push(d.after != null ? 'waits' : 'starts a run');
    if (d.timeout) out.push(`≤ ${d.timeout}`);
    if (d.concurrency) out.push('one at a time');
  } else if (c.kind === 'action') {
    if (d.if != null) out.push('if');
    if (d.join === 'any') out.push('any');
    else if (toList(d.after).length > 1) out.push('all');
    if (d.max_visits) out.push(`loop ×${d.max_visits}`);
    if (d.on_error && d.on_error !== 'fail') out.push(String(d.on_error));
    if (actionInfo(c.type)?.approval === 'ask') out.push('asks you');
    if (actionInfo(c.type)?.approval === 'saved') out.push('approved text');
  }
  return out;
}

// ---- a short name for a card kind, used on the canvas
export const kindLabel: Record<CardKind, string> = { event: 'Event', trigger: 'Trigger', action: 'Action' };
export function typeLabel(c: Card): string {
  if (c.kind === 'trigger') return c.data.after != null ? 'Wait for' : 'Start when';
  return (c.kind === 'event' ? eventInfo(c.type) : actionInfo(c.type))?.label ?? (c.type || 'no type');
}
