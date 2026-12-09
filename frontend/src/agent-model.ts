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
