// The supervisor chat's logic, without React: which agents are chats, which
// one is current, the status strip's counts, and what the text box does.
// The chat is an ordinary agent whose role is "Supervisor" (app/supervisor);
// the page keeps it out of the agents list and shows it in the chat tab.
import { activeAgents } from './model.ts';
import { resolveSubmit, unescapeMentions, type Intent } from './composer-target.ts';
import type { Agent } from './types.ts';

export const SUPERVISOR = 'Supervisor';
export const isSupervisor = (agent: Pick<Agent, 'role'>): boolean => agent.role === SUPERVISOR;

// workers are the agents the owner supervises: everything but the chats.
export const workers = (agents: Agent[]): Agent[] => agents.filter(agent => !isSupervisor(agent));

// startedBy names who started an agent when it was not the owner: the first
// message it got says so (its Via). "supervisor", or an MCP token's name.
export function startedBy(agent: Pick<Agent, 'activity'>): string | undefined {
  return agent.activity?.find(item => item.kind === 'user')?.via;
}

// chats lists the supervisor chats, newest first.
export const chats = (agents: Agent[]): Agent[] => agents.filter(isSupervisor).sort((a, b) => b.id - a.id);

// currentChat is the chat the panel shows: the one chosen, when it is still
// there; else the newest one that is not terminated (after a reload, or when
// the chosen one was deleted). fresh (the New chat button) shows an empty
// chat: the next message starts one.
export function currentChat(agents: Agent[], chosen: number | null, fresh = false): Agent | null {
  if (fresh) return null;
  const live = chats(agents).filter(chat => !chat.archivedAt && chat.status !== 'terminated');
  return live.find(chat => chat.id === chosen) || live[0] || null;
}

export interface Count { key: 'waiting' | 'running' | 'idle'; label: string; ids: number[] }
// statusCounts groups the agents under supervision (subagents too) as the
// strip shows them: waiting for the owner, running, and the rest at rest.
export function statusCounts(agents: Agent[]): Count[] {
  const live = activeAgents(workers(agents)).filter(agent => agent.status !== 'terminated');
  const ids = (...statuses: string[]) => live.filter(agent => statuses.includes(agent.status)).map(agent => agent.id);
  return [
    { key: 'waiting', label: 'need you', ids: ids('waiting') },
    { key: 'running', label: 'running', ids: ids('running') },
    { key: 'idle', label: 'idle', ids: ids('idle', 'paused', 'complete') },
  ];
}

// What the chat's text box does with what you submit: plain words go to the
// supervisor; /new, #12 attachments and "tell 12 ..." keep their old meaning.
export type ChatIntent = Intent | { kind: 'chat'; body: string };
export function resolveChatSubmit(text: string, recipients: number[] = []): ChatIntent {
  const intent = resolveSubmit(text, recipients);
  if (intent.kind === 'create' && !recipients.length && !/^\/new(\s|$)/.test(text.trim())) return { kind: 'chat', body: unescapeMentions(text.trim()) };
  return intent;
}

export const chatPlaceholder = (recipients: number[], project?: string): string => recipients.length
  ? `Message ${recipients.map(id => '#' + id).join(', ')} directly — or / for commands`
  : project ? `Ask the supervisor — /new starts an agent in ${project}, or / for commands` : 'Ask the supervisor — it can start, message and answer agents. /new starts an agent, / for commands';

// lastWords is the end of a chat's last reply, on one line, for the history.
export function lastWords(agent: Agent, max = 90): string {
  const reply = [...(agent.activity || [])].reverse().find(item => item.kind === 'assistant' && item.text.trim());
  const text = (reply?.text || '').replace(/[*_`>|]/g, '').replace(/\s+/g, ' ').trim();
  return text.length > max ? text.slice(0, max - 1) + '…' : text;
}

// chatKey is where the current chat is kept in this browser, per workspace.
export const chatKey = (workspaceId: string) => `xhaos-chat:${workspaceId}`;
