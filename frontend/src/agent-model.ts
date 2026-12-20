// The Model section of an agent's 3-dots menu, without React: whether the
// agent gets one, and the choices grouped by provider.
import { modelLabel } from './models.ts';
import type { Agent, ModelChoice, Provider } from './types.ts';

// showsModelMenu: every agent has the Model section (sample agents, subagents,
// agents made before the section existed, agents whose provider is gone)
// except one that is terminated, which can no longer run.
export const showsModelMenu = (agent: Pick<Agent, 'status'>): boolean => agent.status !== 'terminated';

export interface ModelItem { id: string; model: string; label: string; current: boolean }
export interface ModelGroup { provider: string; name: string; items: ModelItem[]; missing?: boolean }

// modelGroups lists every provider's models, one group per provider in the
// order given, and marks the agent's own. An agent on a provider (or model)
// that is not among the choices still shows it, ticked, so the menu says
// what it runs on; a group with no usable model is left out.
export function modelGroups(choices: ModelChoice[], providers: Provider[], now: { provider?: string; model?: string }): ModelGroup[] {
  const groups: ModelGroup[] = [];
  const named = (id: string) => providers.find(p => p.id === id);
  const group = (id: string): ModelGroup => {
    let found = groups.find(g => g.provider === id);
    if (!found) { found = { provider: id, name: named(id)?.name || id, items: [] }; groups.push(found); }
    return found;
  };
  for (const choice of choices) {
    const kind = named(choice.provider)?.kind || choice.provider;
    group(choice.provider).items.push({ id: choice.id, model: choice.model, label: modelLabel(kind, choice.model),
      current: choice.provider === now.provider && choice.model === now.model });
  }
  if (now.provider && now.model && !groups.some(g => g.items.some(item => item.current))) {
    const own = group(now.provider);
    if (!named(now.provider)) own.missing = true;
    own.items.unshift({ id: `${now.provider}/${now.model}`, model: now.model, label: modelLabel(named(now.provider)?.kind || now.provider, now.model), current: true });
  }
  return groups;
}

// ---- the picker behind the menu's one "Model" item ---------------------------
// The ⋯ menu shows one line, "Model: <current> ›"; it opens a compact picker
// so many providers do not make the menu long.

// The picker gets a search box once it lists more models than this.
export const SEARCH_MIN_MODELS = 8;

export const modelCount = (groups: ModelGroup[]): number => groups.reduce((n, g) => n + g.items.length, 0);
export const needsSearch = (groups: ModelGroup[]): boolean => modelCount(groups) > SEARCH_MIN_MODELS;

// currentModelLabel: the model the agent runs on, for the menu item.
export function currentModelLabel(groups: ModelGroup[], fallback: string): string {
  for (const g of groups) for (const item of g.items) if (item.current) return item.label;
  return fallback;
}

// filterGroups keeps the models that match every word of the query, in the
// model's name, id or provider's name; groups left empty go.
export function filterGroups(groups: ModelGroup[], query: string): ModelGroup[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return groups;
  return groups
    .map(g => ({ ...g, items: g.items.filter(item => { const hay = `${item.label} ${item.id} ${g.name}`.toLowerCase(); return words.every(w => hay.includes(w)); }) }))
    .filter(g => g.items.length);
}

export const flatItems = (groups: ModelGroup[]): ModelItem[] => groups.flatMap(g => g.items);

// startIndex: where the highlight begins, on the current model if listed.
export const startIndex = (items: ModelItem[]): number => Math.max(0, items.findIndex(i => i.current));

// moveActive: the highlighted row after a key. Up and Down wrap around; Home
// and End jump; anything else leaves it (clamped to the list).
export function moveActive(count: number, active: number, key: string): number {
  if (count <= 0) return 0;
  switch (key) {
    case 'ArrowDown': return (active + 1) % count;
    case 'ArrowUp': return (active - 1 + count) % count;
    case 'Home': return 0;
    case 'End': return count - 1;
    default: return Math.min(Math.max(active, 0), count - 1);
  }
}
