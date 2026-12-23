// Writing the canvas's edits back to the text. The text stays the source of
// truth: an edit changes one value in it (comments and the rest are kept),
// and the canvas is drawn again from the result.
import { parseDocument } from 'yaml';
import { actionCommon, actionInfo, eventInfo, triggerParams, type Param } from './catalog.ts';
import type { Card } from './model.ts';

const section = { event: 'events', trigger: 'triggers', action: 'actions' } as const;

// Where a parameter lives in its card: an action's own fields are under `with`.
export function pathOf(card: Card, name: string): string[] {
  if (card.kind !== 'action') return [name];
  return actionCommon.some(p => p.name === name) ? [name] : ['with', name];
}

export function paramsOf(card: Card): Param[] {
  if (card.kind === 'trigger') return triggerParams;
  if (card.kind === 'event') return eventInfo(card.type)?.params ?? [];
  return [...(actionInfo(card.type)?.params ?? []), ...actionCommon];
}

// An empty value removes the field, so a default stays a default.
export function setField(text: string, card: Card, name: string, value: unknown): string {
  const doc = parseDocument(text, { version: '1.2' });
  const path = [section[card.kind], card.id, ...pathOf(card, name)];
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

export function removeCard(text: string, card: Card): string {
  const doc = parseDocument(text, { version: '1.2' });
  doc.deleteIn([section[card.kind], card.id]);
  return doc.toString({ lineWidth: 0 });
}
