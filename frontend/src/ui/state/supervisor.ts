// The supervisor chat's actions: starting and choosing chats, sending, the
// model switch, the New agent form. The chat is an ordinary agent (role
// "Supervisor"); the page creates and messages it through the same Agents
// service every agent uses, and the supervisor's own tools run on the server.
import { idempotencyKey } from '../../server-client.ts';
import { chatKey, currentChat } from '../../supervisor.ts';
import { update, get, workspaceOf, toast, errorText } from './store.ts';
import { call, connected } from './backend.ts';
import { clearComposer, currentChoice, modelOptions, setModel } from './composer.ts';
import { showProviders } from './panels.ts';
import type { Agent, Attachment } from '../../types.ts';

const serverIds = (files: Attachment[]) => files.filter(f => f.server).map(f => f.id);

// theChat is the chat the panel shows now, if it has one.
export const theChat = (): Agent | null => { const s = get(); return currentChat(workspaceOf(s).agents, s.chatId, s.chatFresh); };

function keepChat(id: number | null) {
  try { const key = chatKey(get().active); if (id === null) localStorage.removeItem(key); else localStorage.setItem(key, String(id)); } catch { /* per-browser only */ }
}
// restoreChat brings back the chat open before a reload (the agents are loaded by now).
export function restoreChat() {
  let id: number | null = null;
  try { id = Number(localStorage.getItem(chatKey(get().active))) || null; } catch { /* none kept */ }
  if (id) update(s => { s.chatId = id; });
}
export function chooseChat(id: number) { update(s => { s.chatId = id; s.chatFresh = false; s.chatHistory = false; }); keepChat(id); }
export function newChat() { update(s => { s.chatFresh = true; s.chatHistory = false; s.chatId = null; }); keepChat(null); }
export function toggleHistory() { update(s => { s.chatHistory = !s.chatHistory; }); }

// sendChat sends the owner's words to the current chat; with none, they start one.
export async function sendChat(body: string, attachments: Attachment[] = []): Promise<boolean> {
  if (!connected()) { toast('The supervisor chat needs the Go backend.'); return false; }
  const chat = theChat();
  if (chat) {
    try { await call('agent', 'Message', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentIds: [chat.id], body, attachments: serverIds(attachments) }); }
    catch (error) { toast(`Could not send: ${errorText(error)}`); return false; }
    clearComposer();
    return true;
  }
  const choice = currentChoice();
  if (!choice) { toast('Add a model provider first.'); showProviders(); return false; }
  try {
    const created = await call<Agent>('agent', 'Create', { idempotencyKey: idempotencyKey(), workspaceId: get().active, role: 'Supervisor', prompt: body, provider: choice.provider, model: choice.model, attachments: serverIds(attachments) });
    update(s => { s.chatId = created.id; s.chatFresh = false; s.chatHistory = false; });
    keepChat(created.id);
    clearComposer();
    return true;
  } catch (error) { toast(`Could not start the chat: ${errorText(error)}`); return false; }
}

// setChatModel switches the chat's provider and model from its menu; its next
// turn uses them and the transcript stays. New agents use the same choice.
export async function setChatModel(id: string) {
  if (id === '__providers') { showProviders(); return; }
  const choice = modelOptions().find(c => c.id === id);
  if (!choice) return;
  setModel(id);
  const chat = theChat();
  if (!chat || (chat.provider === choice.provider && chat.model === choice.model)) return;
  try { await call('agent', 'SetModel', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentId: chat.id, provider: choice.provider, model: choice.model }); }
  catch (error) { toast(errorText(error)); }
}

export function askDeleteChat(id: number | null) { update(s => { s.chatDelete = id; }); }
export async function deleteChat() {
  const id = get().chatDelete;
  update(s => { s.chatDelete = null; });
  if (id === null) return;
  try { await call('agent', 'Terminate', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentId: id }); }
  catch (error) { toast(errorText(error)); return; }
  if (get().chatId === id) { update(s => { s.chatId = null; }); keepChat(null); }
  toast('Chat deleted.');
}

// ---- the New agent form -------------------------------------------------------
export function openNewAgent() { update(s => { s.selected.clear(); s.newAgentOpen = true; }); }
export function closeNewAgent() { update(s => { s.newAgentOpen = false; }); }
// startAgent makes a top-level agent in a project (0: the first) on a model.
export async function startAgent(prompt: string, projectId: number, choiceId: string): Promise<boolean> {
  const choice = modelOptions().find(c => c.id === choiceId) || currentChoice();
  if (!connected()) { toast('Starting agents needs the Go backend.'); return false; }
  if (!choice) { toast('Add a model provider first.'); showProviders(); return false; }
  if (!prompt.trim()) { toast('Describe the task first.'); return false; }
  try {
    const agent = await call<Agent>('agent', 'Create', { idempotencyKey: idempotencyKey(), workspaceId: get().active, projectId, prompt: prompt.trim(), provider: choice.provider, model: choice.model });
    update(s => { s.newAgentOpen = false; });
    toast(`Agent #${agent.id} created.`);
    return true;
  } catch (error) { toast(`Could not create agent: ${errorText(error)}`); return false; }
}
