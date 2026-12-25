// Writing the canvas's edits back to the text. The text stays the source of
// truth: an edit changes one value in it (comments and the rest are kept),
// and the canvas is drawn again from the result.
import { Document, isMap, isScalar, isSeq, parseDocument } from 'yaml';
import { actionCommon, actionInfo, eventCommon, eventInfo, type Param } from './catalog.ts';
import type { Part } from './model.ts';

const section = { event: 'events', action: 'actions' } as const;

// Where a parameter lives in its part: an action's own fields are under `with`;
// an event entry's settings sit beside its `where` and `concurrency`.
export function pathOf(part: Part, name: string): string[] {
  if (part.kind !== 'action') return [name];
  if (actionInfo(part.type)?.params.some(p => p.name === name)) return ['with', name]; // the type's own field wins: a wait's `timeout` is in `with`
  return actionCommon.some(p => p.name === name) ? [name] : ['with', name];
}

export function paramsOf(part: Part): Param[] {
  if (part.kind === 'event') return [...(eventInfo(part.type)?.params ?? []), ...eventCommon];
  if (part.type === 'wait') return [...waitParamsOf(part), ...actionCommon.filter(p => p.name !== 'timeout')]; // a wait's timeout is in `with`
  return [...(actionInfo(part.type)?.params ?? []), ...actionCommon];
}

// A wait is a time (`delay`, alone) or an event: `event`, `where`, `timeout`,
// `until`, `on_timeout` and the settings of the kind it waits for (4.8 and the
// schema). The catalog lists the settings of every kind, the inspector shows one.
function waitParamsOf(part: Part): Param[] {
  const all = actionInfo('wait')?.params ?? [];
  const own = (names: string[]) => names.map(n => all.find(p => p.name === n)).filter((p): p is Param => !!p);
  const w = part.data.with ?? {};
  if (w.delay != null && w.event == null) return own(['delay']);
  if (w.event == null) return own(['event', 'delay']);
  const kind = typeof w.event === 'string' ? eventInfo(w.event) : undefined;
  const mine = ['event', 'delay', 'where', 'timeout', 'until', 'on_timeout'];
  return [...own(['event', 'where', 'timeout', 'until', 'on_timeout']), ...(kind?.params ?? []).filter(p => !mine.includes(p.name)).map(p => all.find(x => x.name === p.name) ?? p)];
}

// An empty value removes the field, so a default stays a default.
export function setField(text: string, part: Part, name: string, value: unknown): string {
  const doc = parseDocument(text, { version: '1.2' });
  const path = [section[part.kind], part.id, ...pathOf(part, name)];
  // A value that is there and is one plain value on one line is replaced where it stands: the rest of the text keeps its form.
  const old = doc.getIn(path, true);
  if (isScalar(old) && old.range && ['string', 'number', 'boolean'].includes(typeof value) && value !== '') {
    const shown = new Document(value).toString({ lineWidth: 0 }).trimEnd();
    if (!shown.includes('\n') && !text.slice(old.range[0], old.range[1]).includes('\n')) return text.slice(0, old.range[0]) + shown + text.slice(old.range[1]);
  }
  if (value === undefined || value === '' || (Array.isArray(value) && !value.length)) {
    doc.deleteIn(path);
    const parent = path.slice(0, -1);
    const node = parent.length > 2 ? doc.getIn(parent) : null;
    if (node && typeof node === 'object' && 'items' in node && !(node as { items: unknown[] }).items.length) doc.deleteIn(parent); // an empty `with:`
  } else doc.setIn(path, value);
  return doc.toString({ lineWidth: 0 });
}

export function setRoot(text: string, key: string, value: unknown): string {
  const doc = parseDocument(text, { version: '1.2' });
  doc.set(key, value);
  return doc.toString({ lineWidth: 0 });
}

export function removePart(text: string, part: Part): string {
  const doc = parseDocument(text, { version: '1.2' });
  doc.deleteIn([section[part.kind], part.id]);
  // Nothing may keep pointing at it: take it out of every `after` and `then` (and the key, when that leaves it empty).
  const ref = `${part.kind}s.${part.id}`;
  const actions = doc.get('actions', true);
  if (isMap(actions)) for (const pair of actions.items) {
    const action = pair.value;
    if (!isMap(action)) continue;
    for (const key of ['after', 'then']) {
      const v = action.get(key, true);
      if (isScalar(v) && v.value === ref) action.delete(key);
      else if (isSeq(v)) {
        v.items = v.items.filter(i => !(isScalar(i) && i.value === ref));
        if (!v.items.length) action.delete(key);
      }
    }
  }
  return doc.toString({ lineWidth: 0 });
}
