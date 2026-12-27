// The Workflows language: parse the text (YAML, or JSON, which is YAML), check
// it, and give the canvas what it needs (the parts, the line each one sits on).
// The text is the source of truth; nothing here keeps state of its own.
//
// This is the twin of the Go checker (app/workflow/check.go): the engine runs
// that one before it saves a workflow, this one gives the page instant
// feedback, and app/workflow/testdata/cases.json (written from cases.ts) keeps
// the two saying the same, word for word. Change a message in both.
import { LineCounter, isMap, parseDocument, visit } from 'yaml';
import { CUSTOM_NAME, actionCommon, actionInfo, actionTypes, eventCommon, eventInfo, eventTypes, expressionRoots, functions, isCustom, limitDefaults, runFields, startingVerbs, verbObject, type Param, type PartKind, type TypeInfo } from './catalog.ts';

// A part is one entry of `events:` or of `actions:`. The canvas draws each as a card.
export interface Part {
  id: string;
  kind: PartKind;
  type: string;
  data: Record<string, any>;
  line: number; // 1-based, where the part starts and ends in the text
  endLine: number;
}
// `part` is the id of the entry the problem is about (ids are unique across events and actions).
export interface Problem { level: 'error' | 'warning'; message: string; part?: string; line?: number }
export interface Workflow {
  id: string;
  name: string;
  description: string;
  enabled: boolean;
  vars: Record<string, unknown>;
  limits: Record<string, unknown>;
  onFail?: string; // the id of the action that runs when a run fails or is stopped
  parts: Part[];
}
export interface Parsed { workflow: Workflow | null; problems: Problem[]; ok: boolean }

export const ID = /^[a-z][a-z0-9_]*$/;
export const SLUG = /^[a-z][a-z0-9-]*$/;
const DURATION = /^(\d+[smhd])+$/;
const MODEL = /^[\w.-]+\/[\w.:-]+$/;
export const ROOT_KEYS = ['workflow', 'name', 'description', 'enabled', 'vars', 'limits', 'events', 'actions', 'on_fail'];
const SECTIONS: [string, PartKind][] = [['events', 'event'], ['actions', 'action']];

export const toList = (v: unknown): string[] => (v == null || v === '' ? [] : Array.isArray(v) ? v.map(String) : [String(v)]);
const isTemplate = (v: unknown) => typeof v === 'string' && v.includes('${');
const plain = (v: unknown): v is Record<string, any> => typeof v === 'object' && v !== null && !Array.isArray(v);
const sorted = (o: object) => Object.keys(o).sort();
const isInt = (v: unknown) => typeof v === 'number' && Number.isInteger(v);
const num = (v: unknown) => (typeof v === 'number' ? v : 0);

// The reference of an entry: events.<id> or actions.<id>.
export const refOf = (kind: PartKind, id: string) => `${kind}s.${id}`;
export const partRef = (p: Part) => refOf(p.kind, p.id);
const REF = /^(actions|events)\.(.*)$/;
// The references a `then` or `after` holds that are well formed: { kind, id } (the checker says what is wrong with the others).
export function refList(v: unknown): { kind: PartKind; id: string }[] {
  const out: { kind: PartKind; id: string }[] = [];
  for (const s of Array.isArray(v) ? v : v == null ? [] : [v]) {
    const m = typeof s === 'string' ? REF.exec(s) : null;
    if (m && ID.test(m[2])) out.push({ kind: m[1] === 'events' ? 'event' : 'action', id: m[2] });
  }
  return out;
}

const names = (list: TypeInfo[]) => list.map(t => t.type).join(', ');

function distance(a: string, b: string): number {
  let prev = Array.from({ length: b.length + 1 }, (_, j) => j);
  for (let i = 1; i <= a.length; i++) {
    const cur = [i];
    for (let j = 1; j <= b.length; j++) cur[j] = Math.min(prev[j] + 1, cur[j - 1] + 1, prev[j - 1] + (a[i - 1] === b[j - 1] ? 0 : 1));
    prev = cur;
  }
  return prev[b.length];
}
// The id of the list nearest to id (within two edits), or ''.
function closest(id: string, ids: string[]): string {
  let best = '', bestD = 3;
  for (const x of ids) { const d = distance(id, x); if (d < bestD) { best = x; bestD = d; } }
  return best;
}

interface Scope { event?: string[]; incoming?: boolean; inFields?: string[]; actions?: boolean; run?: boolean }
interface Ref { kind: PartKind; id: string }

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

  const lineOf = new Map<string, number>();
  const err = (message: string, part?: string, line?: number) => problems.push({ level: 'error', message, part: part || undefined, line: line || (part ? lineOf.get(part) : undefined) });
  const warn = (message: string, part: string) => problems.push({ level: 'warning', message, part, line: lineOf.get(part) });
  function keyLine(key: string) {
    const pair = isMap(doc.contents) ? doc.contents.items.find(p => String((p.key as any)?.value) === key) : undefined;
    const r = (pair?.key as any)?.range as number[] | undefined;
    return r ? lineAt(r[0]) : undefined;
  }

  for (const key of sorted(root)) {
    if (ROOT_KEYS.includes(key)) continue;
    if (key === 'when') err(`“when” is gone: list the events that start the workflow under \`events:\`, each with its own \`where\` and \`concurrency\`. Allowed: ${ROOT_KEYS.join(', ')}.`, undefined, keyLine(key));
    else err(`Unknown top-level key “${key}”. Allowed: ${ROOT_KEYS.join(', ')}.`, undefined, keyLine(key));
  }
  if (typeof root.workflow !== 'string' || !SLUG.test(root.workflow)) err('`workflow:` is the workflow’s id: lower-case words joined by “-”, e.g. review-loop.', undefined, keyLine('workflow') ?? 1);
  if (typeof root.name !== 'string' || !root.name.trim()) err('`name:` is required: a short title.', undefined, keyLine('name') ?? 1);

  // ---- the parts
  const parts: Part[] = [];
  const byId = new Map<string, Part>();
  for (const [section, kind] of SECTIONS) {
    const node = doc.get(section, true) as any;
    if (node == null || (node.value === null && !isMap(node))) continue;
    if (!isMap(node)) { err(`\`${section}:\` is a mapping of id → ${kind}.`, undefined, keyLine(section)); continue; }
    for (const pair of node.items) {
      const id = String((pair.key as any).value);
      const start = lineAt((pair.key as any).range[0]);
      const endOffset = (pair.value as any)?.range?.[1] ?? (pair.key as any).range[1];
      const end = Math.max(start, lineAt(Math.max(0, endOffset - 1)));
      lineOf.set(id, start);
      const data = (root[section] as any)?.[id];
      if (!ID.test(id)) err(`“${id}” is not an id: use lower-case words joined by “_”, starting with a letter.`, id, start);
      if (byId.has(id)) { err(`The id “${id}” is used twice. Ids are unique across events and actions.`, id, start); continue; }
      if (!plain(data)) { err(`“${id}” must be a mapping.`, id, start); continue; }
      const part: Part = { id, kind, type: data.type == null ? '' : String(data.type), data, line: start, endLine: end };
      parts.push(part);
      byId.set(id, part);
    }
  }
  if (!parts.some(c => c.kind === 'event')) err('A workflow needs at least one event under `events:`: it is what starts a run.');
  if (!parts.some(c => c.kind === 'action')) err('A workflow needs at least one action: it is what a run does.');

  const vars = plain(root.vars) ? root.vars : {};
  const limits = plain(root.limits) ? root.limits : {};
  for (const k of sorted(limits)) {
    const v = limits[k];
    if (!(k in limitDefaults)) err(`Unknown limit “${k}”. Limits: ${Object.keys(limitDefaults).join(', ')}.`, undefined, keyLine('limits'));
    else if (k === 'runtime') { if (typeof v !== 'string' || !DURATION.test(v)) err(`Limit “${k}” must be a duration such as 12h.`, undefined, keyLine('limits')); }
    else if (!isInt(v) || (v as number) < 1) err(`Limit “${k}” must be a whole number of 1 or more.`, undefined, keyLine('limits'));
  }
  for (const k of sorted(vars)) if (!ID.test(k)) err(`Variable “${k}”: use lower-case words joined by “_”.`, undefined, keyLine('vars'));

  const after = new Map<string, Ref[]>();
  const then = new Map<string, Ref[]>();
  const ids = (kind: PartKind) => parts.filter(x => x.kind === kind).map(x => x.id);

  // `then`, `after` and `on_fail` point at things: one reference or a list. who names the action it is on ('' for the root).
  // Set when a reference is already an error: the graph is missing an edge, and what follows from that is not reported on top of it.
  let refBad = false;
  function refs(who: string, part: string, field: string, v: unknown, events: boolean, line: number): Ref[] {
    const prefix = who ? `${who}: ` : '';
    const [pointsAt, form] = events ? ['an action or an event entry', '`actions.<id>` or `events.<id>`'] : ['an action', '`actions.<id>`'];
    const fail = (msg: string) => { refBad = true; err(prefix + msg, part, line); };
    const items: unknown[] = Array.isArray(v) ? v : [v];
    if (!items.length) { fail(`\`${field}\` is empty. It points at ${pointsAt}: write ${form}.`); return []; }
    const out: Ref[] = [];
    for (const it of items) {
      if (typeof it !== 'string') { fail(`\`${field}\` takes references such as \`actions.notify_owner\`, or a list of them.`); continue; }
      const m = REF.exec(it);
      if (!m) {
        if (ID.test(it)) {
          let fix = `actions.${it}`;
          if (events && byId.get(it)?.kind === 'event') fix = `events.${it}`;
          fail(`\`${field}\` points at ${pointsAt}: write \`${fix}\`, not \`${it}\`.`);
        } else fail(`\`${field}\` “${it}” is not a reference. Write ${form}.`);
        continue;
      }
      const kind: PartKind = m[1] === 'events' ? 'event' : 'action', id = m[2];
      if (!ID.test(id)) { fail(`\`${field}\` “${it}” is not a reference: ids are lower-case words joined by “_”.`); continue; }
      if (kind === 'event' && !events) { fail(`\`${field}\` points at an action, and \`${it}\` is an event entry. To run an action only for that entry, put \`after: events.${id}\` on the action.`); continue; }
      const o = byId.get(id);
      if (!o || o.kind !== kind) {
        let msg = `there is no ${kind === 'action' ? 'action' : 'event entry'} ‘${id}’.`;
        if (o && events) msg += ` ‘${id}’ is ${o.kind === 'action' ? 'an action' : 'an event entry'}: write \`${o.kind}s.${id}\`.`;
        else if (closest(id, ids(kind))) msg += ` Did you mean \`${kind}s.${closest(id, ids(kind))}\`?`;
        else msg += ` ${kind === 'action' ? 'Actions' : 'Event entries'}: ${ids(kind).join(', ') || 'none yet'}.`;
        fail(msg);
        continue;
      }
      out.push({ kind, id });
    }
    return out;
  }

  let onFail: string | undefined;
  if (root.on_fail != null) {
    const rs = refs('', '', 'on_fail', root.on_fail, false, keyLine('on_fail') ?? 0);
    if (rs.length === 1) onFail = rs[0].id;
  }

  // the fields `event.` may have in an action: those of every entry
  const evFields: string[] = [];
  for (const x of parts) {
    if (x.kind !== 'event') continue;
    for (const f of eventInfo(x.type)?.fields ?? []) if (!evFields.includes(f.name)) evFields.push(f.name);
  }

  // ---- each part on its own
  function params(part: Part, defs: Param[], values: Record<string, any>, where: string) {
    const known = defs.map(d => d.name);
    for (const k of sorted(values)) if (!known.includes(k)) err(`${where} has no field “${k}”.${known.length ? ` It takes: ${known.join(', ')}.` : ' It takes no fields.'}`, part.id);
    for (const d of defs) {
      const v = values[d.name];
      if (v == null || v === '') { if (d.required) err(`${where} needs “${d.name}”: ${d.help}`, part.id); continue; }
      if (isTemplate(v) && d.type !== 'enum') continue; // checked when the run starts
      const bad = (what: string) => err(`${where}: “${d.name}” must be ${what}.`, part.id);
      if (d.type === 'enum') { if (!(d.options ?? []).includes(String(v))) bad(`one of ${(d.options ?? []).join(', ')}`); }
      else if (d.type === 'number') { if (typeof v !== 'number') bad('a number'); }
      else if (d.type === 'duration') { if (!(typeof v === 'string' && DURATION.test(v))) bad('a duration such as 90s, 30m, 24h or 2d'); }
      else if (d.type === 'model') { if (!(typeof v === 'string' && MODEL.test(v))) bad('provider/model, e.g. openai/gpt-6'); }
      else if (d.type === 'string' || d.type === 'text') { if (typeof v !== 'string') bad('text'); }
      else if (d.type === 'map') { if (!plain(v)) bad('a mapping'); }
    }
  }
  function checkConcurrency(part: Part, who: string) {
    const cc = part.data.concurrency;
    if (cc == null) return;
    const ok = plain(cc) && typeof cc.key === 'string' && (cc.on_conflict == null || cc.on_conflict === 'skip' || cc.on_conflict === 'queue');
    if (!ok) err(`${who}: concurrency must be { key: "…", on_conflict: skip | queue }.`, part.id);
  }
  function checkEvent(part: Part) {
    const info = eventInfo(part.type);
    if (!info) {
      const what = part.type ? `unknown type “${part.type}”` : 'no type';
      err(`Event “${part.id}” has ${what}. Types: ${names(eventTypes)}. A custom event is custom.<name>: lowercase letters, digits and _, starting with a letter.`, part.id);
      return;
    }
    const { type: _type, ...rest } = part.data;
    params(part, [...eventCommon, ...info.params], rest, `Event “${part.id}” (${part.type})`);
    checkConcurrency(part, `Event “${part.id}”`);
    const first = part.id.split('_')[0];
    if (part.id.includes('_') && startingVerbs.includes(first)) warn(`Event “${part.id}” starts with “${first}”, a verb actions use. Event entries say what happened, e.g. \`agent_finished\`.`, part.id);
    if (info.type.startsWith('agent.') && part.data.where == null && part.data.concurrency == null) warn(`Event “${part.id}” starts a run for every ${part.type} event. Add a \`where\` or a \`concurrency\` key.`, part.id);
  }
  function checkWait(part: Part, who: string, w: Record<string, any>) {
    if (part.data.timeout != null) err(`${who}: a wait’s \`timeout\` goes in its \`with:\`, next to \`event\`.`, part.id);
    const ev = w.event;
    const hasEv = ev != null && ev !== '';
    const hasDelay = w.delay != null && w.delay !== '';
    if (hasEv && hasDelay) err(`${who} (wait): \`with\` has both \`event\` and \`delay\`. Use \`delay\` for a pure time wait, or \`event\` with a \`timeout\`.`, part.id);
    else if (!hasEv && !hasDelay) err(`${who} (wait) needs \`event\` (with a \`timeout\`) or \`delay\`.`, part.id);
    else if (hasEv) {
      if (typeof ev === 'string' && !isTemplate(ev) && !eventInfo(ev)) err(`${who} (wait): “event: ${ev}” is not an event kind. Kinds: ${names(eventTypes)}.`, part.id);
      if (w.timeout == null) err(`${who} (wait) waits for an event, so it needs a \`timeout\` in \`with\`: a wait without an end is how a run gets stuck for ever.`, part.id);
      const et = typeof ev === 'string' ? eventInfo(ev) : undefined;
      if (et) waitSettings(part, who, ev, et, w);
    }
    if (w.until != null) {
      if (!(plain(w.until) && isInt(w.until.count) && w.until.count > 1)) err(`${who} (wait): until must be { count: N } with N of 2 or more.`, part.id);
    }
  }
  // The settings beside a wait's `event`: those of that kind, and no others.
  function waitSettings(part: Part, who: string, kind: string, et: TypeInfo, w: Record<string, any>) {
    const own = ['event', 'delay', 'where', 'timeout', 'until', 'on_timeout'];
    const takes = et.params.map(p => p.name);
    for (const k of sorted(w)) {
      if (!own.includes(k) && !takes.includes(k) && w[k] != null) err(`${who} (wait): “${k}” is not a setting of ${kind}.${takes.length ? ` It has: ${takes.join(', ')}.` : ' It has no settings.'}`, part.id);
    }
    for (const p of et.params) if (p.required && (w[p.name] == null || w[p.name] === '')) err(`${who} (wait for ${kind}) needs “${p.name}”: ${p.help}`, part.id);
  }
  function checkAction(part: Part) {
    const d = part.data;
    const info = actionInfo(part.type);
    if (!info) {
      const what = part.type ? `unknown type “${part.type}”` : 'no type';
      err(`Action “${part.id}” has ${what}. Types: ${names(actionTypes)}. There is no install or deploy action, on purpose.`, part.id);
      return;
    }
    const who = `Action “${part.id}”`;
    const { type: _type, with: withRaw, ...top } = d;
    params(part, actionCommon, top, who);
    if (withRaw != null && !plain(withRaw)) err(`${who}: \`with:\` is a mapping of the type’s fields.`, part.id);
    const w: Record<string, any> = plain(withRaw) ? withRaw : {};
    params(part, info.params, w, `${who} (${part.type})`);
    if (d.on_error === 'retry' && d.retries == null) warn(`${who} retries twice by default (retries: 2).`, part.id);
    if (part.type === 'wait') checkWait(part, who, w);
    else if (part.type === 'run_command') {
      if (typeof w.run === 'string' && w.run.includes('${')) err(`${who} (run_command): \`run\` is fixed text with no \${…}, because the owner approves its exact words. Pass values through \`input\`.`, part.id);
    } else if (part.type === 'event.emit') {
      if (typeof w.name === 'string' && !isTemplate(w.name) && !isCustom(w.name)) err(`${who} (event.emit): “name” must be custom.<name>: lowercase letters, digits and _, starting with a letter, at most 40 characters after the dot.`, part.id);
    }
    if (d.after != null) after.set(part.id, refs(who, part.id, 'after', d.after, true, 0));
    if (d.then != null) then.set(part.id, refs(who, part.id, 'then', d.then, false, 0));
    for (const r of after.get(part.id) ?? []) if (r.kind === 'action' && r.id === part.id) err(`${who} cannot come after itself. For a loop, go through another action.`, part.id);
    for (const r of then.get(part.id) ?? []) if (r.id === part.id) err(`${who} cannot come after itself. For a loop, go through another action.`, part.id);
    if (!part.id.includes('_')) warn(`Action “${part.id}” is one word. Actions are verb + object, e.g. \`${verbObject[part.type] || 'notify_owner'}\`.`, part.id);
  }
  for (const part of parts) (part.kind === 'event' ? checkEvent : checkAction)(part);

  // ---- the graph: loops, actions nothing reaches, and what expressions read
  const actions = parts.filter(x => x.kind === 'action');
  const succ = new Map<string, string[]>();
  const hasIn = new Set<string>();
  const edge = (from: string, to: string) => {
    if (from === to || succ.get(from)?.includes(to)) return;
    succ.set(from, [...(succ.get(from) ?? []), to]);
    hasIn.add(to);
  };
  for (const x of actions) for (const r of after.get(x.id) ?? []) edge(r.id, x.id);
  for (const x of actions) for (const r of then.get(x.id) ?? []) edge(x.id, r.id);
  if (onFail && hasIn.has(onFail)) err(`Action “${onFail}” is the \`on_fail\` action: nothing may point at it. It runs only when a run fails or is stopped.`, onFail);
  const starts = [...parts.filter(x => x.kind === 'event').map(x => x.id), ...actions.filter(x => !hasIn.has(x.id) && x.id !== onFail).map(x => x.id)];
  const seen = new Set<string>(), onStack: string[] = [], loops: string[][] = [];
  const walk = (id: string) => {
    seen.add(id); onStack.push(id);
    for (const s of succ.get(id) ?? []) {
      const at = onStack.indexOf(s);
      if (at >= 0) loops.push(onStack.slice(at));
      else if (!seen.has(s)) walk(s);
    }
    onStack.pop();
  };
  for (const s of onFail && byId.has(onFail) ? [...starts, onFail] : starts) if (!seen.has(s)) walk(s);
  for (const x of actions) if (!seen.has(x.id)) { err(`“${x.id}” can never run: no event entry or entry action leads to it.`, x.id); walk(x.id); }
  for (const loop of loops) if (!loop.some(id => num(byId.get(id)?.data.max_visits) > 1)) err(`Loop ${[...loop, loop[0]].join(' → ')} has no \`max_visits\`. Put \`max_visits: 3\` (or so) on one action of the loop, so it cannot go on for ever.`, loop[0]);
  const reachOf = new Map<string, Set<string>>();
  for (const x of actions) {
    const acc = new Set<string>();
    const rec = (id: string) => { for (const s of succ.get(id) ?? []) if (!acc.has(s)) { acc.add(s); rec(s); } };
    rec(x.id);
    reachOf.set(x.id, acc);
  }
  const before = new Map<string, Set<string>>(actions.map(x => [x.id, new Set(actions.filter(o => reachOf.get(o.id)!.has(x.id)).map(o => o.id))]));

  const reads = (part: Part, label: string, text: string, expr: boolean, sc: Scope) => {
    const code = (expr ? text : [...text.matchAll(/\$\{([^}]*)\}/g)].map(m => m[1]).join(' ; ')).replace(/'[^']*'|"[^"]*"/g, "''");
    if (!code.trim()) return;
    for (const m of code.matchAll(/\b([A-Za-z_]\w*)\s*\(/g)) if (!functions.includes(m[1])) err(`${label}: unknown function “${m[1]}”. Functions: ${functions.join(', ')}.`, part.id);
    for (const m of code.matchAll(/(event|incoming|actions|vars|run|steps|start)\.([A-Za-z_]\w*)/g)) {
      if (m.index! > 0 && /[A-Za-z0-9_.]/.test(code[m.index! - 1])) continue;
      const [, rootName, name] = m;
      if (!expressionRoots.includes(rootName) && rootName !== 'steps' && rootName !== 'start') continue;
      if (rootName === 'event') { if (sc.event?.length && !sc.event.includes(name)) err(`${label}: the event has no “${name}”. It has: ${sc.event.join(', ')}.`, part.id); }
      else if (rootName === 'incoming') {
        if (!sc.incoming) err(`${label}: \`incoming.\` only exists in a wait’s \`where\`: it is the event the wait is testing. Elsewhere use \`event.\`, the event that started the run.`, part.id);
        else if (sc.inFields?.length && !sc.inFields.includes(name)) err(`${label}: the incoming event has no “${name}”. It has: ${sc.inFields.join(', ')}.`, part.id);
      }
      else if (rootName === 'start') err(`${label}: \`start.\` is now \`event.\`, the event that started the run.`, part.id);
      else if (rootName === 'steps') err(`${label}: \`steps.\` is now \`actions.\`: write \`actions.<id>\`.`, part.id);
      else if (rootName === 'vars') { if (!(name in vars)) err(`${label}: no variable “${name}”. Define it under \`vars:\`.`, part.id); }
      else if (rootName === 'run') {
        if (!sc.run) err(`${label}: \`run.\` does not exist yet when an event entry is tested.`, part.id);
        else if (!runFields.includes(name)) err(`${label}: run has no “${name}”. It has: ${runFields.join(', ')}.`, part.id);
      } else {
        if (!sc.actions) { err(`${label}: \`actions.\` does not exist yet when an event entry is tested. Only \`event.\` and \`vars.\` are there.`, part.id); continue; }
        const target = byId.get(name);
        if (!target || target.kind !== 'action') err(`${label}: “actions.${name}” is not an action.`, part.id);
        else if (!before.get(part.id)?.has(name) && part.id !== onFail && !refBad) err(`${label}: “actions.${name}” may not have run when “${part.id}” runs. Only actions that come before it can be read.`, part.id);
        else {
          const field = /^\.([A-Za-z_]\w*)/.exec(code.slice(m.index! + m[0].length))?.[1];
          const fields = (actionInfo(target.type)?.fields ?? []).map(f => f.name);
          if (field && fields.length && !fields.includes(field)) err(`${label}: “actions.${name}” (${target.type}) has no “${field}”. It has: ${fields.join(', ')}.`, part.id);
        }
      }
    }
  };
  const scan = (part: Part, label: string, v: unknown, sc: Scope) => {
    if (typeof v === 'string') reads(part, label, v, false, sc);
    else if (Array.isArray(v)) v.forEach(x => scan(part, label, x, sc));
    else if (plain(v)) for (const k of sorted(v)) scan(part, label, v[k], sc);
  };
  for (const x of parts) {
    if (x.kind === 'event') {
      const info = eventInfo(x.type);
      if (!info) continue;
      const sc: Scope = { event: info.fields.map(f => f.name) };
      const label = `Event “${x.id}”`;
      if (typeof x.data.where === 'string') reads(x, `${label} where`, x.data.where, true, sc);
      if (plain(x.data.concurrency)) scan(x, `${label} concurrency key`, x.data.concurrency.key, sc);
      continue;
    }
    const sc: Scope = { event: evFields, actions: true, run: true };
    const label = `Action “${x.id}”`;
    if (typeof x.data.if === 'string') reads(x, `${label} if`, x.data.if, true, sc);
    const w = plain(x.data.with) ? x.data.with : {};
    for (const k of sorted(w)) {
      if (x.type === 'run_command' && k === 'run') continue;
      if (x.type === 'wait' && k === 'where') {
        const ws: Scope = { ...sc, incoming: true };
        if (typeof w.event === 'string') { const info = eventInfo(w.event); if (info) ws.inFields = info.fields.map(f => f.name); }
        if (typeof w[k] === 'string') reads(x, `${label} where`, w[k], true, ws);
        continue;
      }
      scan(x, label, w[k], sc);
    }
  }

  const ok = !problems.some(p => p.level === 'error');
  const workflow: Workflow = {
    id: String(root.workflow ?? ''), name: String(root.name ?? ''), description: typeof root.description === 'string' ? root.description : '',
    enabled: root.enabled !== false,
    vars, limits, onFail, parts,
  };
  return { workflow, problems, ok };
}

// What a part needs to be drawn: a one-line summary of what it does.
export function summaryOf(c: Part): string {
  const info: TypeInfo | undefined = c.kind === 'event' ? eventInfo(c.type) : actionInfo(c.type);
  const values = c.kind === 'event' ? c.data : (c.data.with ?? {});
  let text = '';
  try { text = info?.summary?.(values) ?? ''; } catch { text = ''; }
  if (c.kind === 'event') return [text, c.data.where ? `where ${String(c.data.where)}` : ''].filter(Boolean).join(' · ') || 'every time';
  return text;
}

// The marks drawn on a part: the settings that change when it runs.
export function badgesOf(c: Part): string[] {
  const d = c.data, out: string[] = [];
  if (c.kind === 'event') {
    out.push('starts a run');
    if (d.concurrency) out.push('one at a time');
  } else {
    if (c.type === 'wait') { out.push('waits'); if (d.with?.timeout) out.push(`≤ ${d.with.timeout}`); if (d.with?.until?.count) out.push(`${d.with.until.count} events`); }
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

// ---- a short name for a kind, used on the canvas
export const kindLabel: Record<PartKind, string> = { event: 'Event', action: 'Action' };
export function typeLabel(c: Part): string {
  return (c.kind === 'event' ? eventInfo(c.type) : actionInfo(c.type))?.label ?? (c.type || 'no type');
}

export { CUSTOM_NAME };

// A step's output value as one short line: an event is its type and the agent it is about.
export function eventSummary(v: unknown, kind = ''): string {
  if (v == null || typeof v !== 'object' || Array.isArray(v)) return String(v);
  const o = v as Record<string, unknown>;
  const rec = (x: unknown) => (x && typeof x === 'object' ? x as Record<string, unknown> : {});
  kind ||= typeof o.type === 'string' ? o.type : '';
  const agent = rec(o.agent);
  const bits = [kind, agent.id != null ? `agent #${agent.id}` : '', typeof agent.title === 'string' ? agent.title : ''].filter(Boolean);
  return bits.length ? bits.join(' · ') : Object.keys(o).slice(0, 3).join(', ') || '{}';
}
