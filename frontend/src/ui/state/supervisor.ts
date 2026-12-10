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
import { setAgentModel } from './agents.ts';
import type { Agent, Attachment, ModelChoice } from '../../types.ts';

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

// chatChoice is the open chat's own model among the choices, if it has one.
export function chatChoice(): ModelChoice | null {
  const chat = theChat();
  return (chat && modelOptions().find(c => c.provider === chat.provider && c.model === chat.model)) || null;
}
// pickModel is the composer's model dropdown: the choice for new chats and agents,
// and, with a chat open, the chat's model from its next turn on (the transcript stays).
export async function pickModel(id: string) {
  if (id === '__providers') { showProviders(); return; }
  const choice = modelOptions().find(c => c.id === id);
  if (!choice) return;
  setModel(id);
  const chat = theChat();
  if (chat) await setAgentModel(chat.id, id);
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
