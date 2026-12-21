// Agent actions: expand/collapse, attach to the composer, decide tool calls,
// stop, terminate, create, message.
import { pendingCalls } from '../../backend-view.ts';
import { hasPendingQuestions } from '../../questions.ts';
import { createAttentionTracker, agentPath } from '../../attention.ts';
import { idempotencyKey } from '../../server-client.ts';
import { findModel, modelLabel } from '../../models.ts';
import { activeAgents, flatten, transition, restoreAgent, terminateAgent as markTerminated } from '../../model.ts';
import { update, get, workspace, workspaceOf, findAgent, findAgentIn, focusLater, toast, errorText, save } from './store.ts';
import { call, connected, isSample, catchUp } from './backend.ts';
import { clearComposer, currentChoice, focusComposer, modelOptions as modelOptionsNow } from './composer.ts';
import { showProviders, selectPanel } from './panels.ts';
import { projectName } from './projects.ts';
import { projectConflict } from '../../composer-target.ts';
import { terminateFlow } from '../../terminate-confirm.ts';
import type { Agent, Attachment } from '../../types.ts';

// Opening a card makes it the focus (the link's #agent=); closing it clears that.
export function toggleAgent(id: number) {
  update(s => {
    if (s.collapsed.has(id)) { s.collapsed.delete(id); s.focusAgent = id; }
    else { s.collapsed.add(id); if (s.focusAgent === id) s.focusAgent = null; }
  });
}
export function toggleCollapseAll() {
  update(s => {
    const agents = activeAgents(workspaceOf(s).agents);
    const close = !agents.every(a => s.collapsed.has(a.id));
    agents.forEach(a => (close ? s.collapsed.add(a.id) : s.collapsed.delete(a.id)));
  });
}
export function toggleRecipient(id: number) {
  update(s => {
    s.mode = 'message';
    if (s.selected.has(id)) s.selected.delete(id); else s.selected.add(id);
  });
  focusComposer();
}
export function detachRecipient(id: number) { update(s => { s.selected.delete(id); }); }
// revealAgent opens an agent's parents and toggles the agent itself.
export function revealAgent(id: number) {
  update(s => {
    agentPath(workspaceOf(s).agents, id).slice(0, -1).forEach(parentId => s.collapsed.delete(parentId));
    if (s.collapsed.has(id)) { s.collapsed.delete(id); s.focusAgent = id; }
    else { s.collapsed.add(id); if (s.focusAgent === id) s.focusAgent = null; }
  });
  focusLater(`[data-collapse="${id}"]`);
}

// decide answers one waiting tool call (callId), or every waiting call of
// the agent when callId is omitted.
export async function decide(id: number, action: 'approve' | 'reject', callId?: string) {
  if (connected() && !isSample(id)) {
    const agent = findAgent(id);
    const calls = callId ? [callId] : agent ? pendingCalls(agent) : [];
    if (!calls.length) { toast(`#${id} has nothing waiting for a decision.`); return; }
    for (const callId of calls) {
      try { await call('agent', 'Decide', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentId: id, callId, allow: action === 'approve' }); }
      catch (error) {
        // Decided already (another click, tab or PC): show where it stands.
        if (/already/i.test(errorText(error))) { void catchUp(); toast('That call was already decided; the card is now up to date.'); return; }
        toast(errorText(error)); return;
      }
      void catchUp(); // the result shows even if the live stream lags
    }
    return;
  }
  update(s => { const agent = findAgentIn(s, id); if (agent) transition(agent, action); });
  save();
}

// stopAgent cancels a backend agent's running turn (and any running command).
export async function stopAgent(id: number) {
  try {
    await call('agent', 'Stop', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentId: id });
    toast(`Stopped #${id}. Send it a message to continue.`);
  } catch (error) { toast(errorText(error)); }
}

export async function terminateAgent(id: number) {
  if (connected() && !isSample(id)) {
    try { await call('agent', 'Terminate', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentId: id }); }
    catch (error) { toast(errorText(error)); return; }
    update(s => { s.selected.delete(id); });
  } else {
    update(s => {
      markTerminated(workspaceOf(s).agents, id);
      s.selected.delete(id);
      const active = activeAgents(workspaceOf(s).agents);
      for (const target of [...s.selected]) if (!active.some(agent => agent.id === target)) s.selected.delete(target);
    });
    save();
  }
  toast(`Agent #${id} terminated. View retained history with /history.`);
}
// The card menu's Terminate agent asks first (terminate-confirm.ts); the
// typed /terminate and /remove call terminateAgent directly.
export const terminateAsk = terminateFlow(() => get().terminateAsk, id => update(s => { s.terminateAsk = id; }), id => void terminateAgent(id));

// restore brings a terminated agent back. On the server it becomes idle (its
// status event shows the card again); a sample or prototype agent is only
// shown again.
export async function restore(id: number) {
  if (connected() && !isSample(id)) {
    try { await call('agent', 'Restore', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentId: id }); }
    catch (error) { toast(errorText(error)); return; }
    toast(`Agent #${id} restored. Message it to continue.`);
    return;
  }
  update(s => { restoreAgent(workspaceOf(s).agents, id); }); save();
}

// forkAgent makes a fork of an agent (its ⋯ menu, /fork): a new top-level agent that
// starts with the agent's whole conversation; the agent keeps running. With a task the
// fork starts on it; without one it waits, attached to the composer for the first message.
export async function forkAgent(sourceId: number, task = ''): Promise<boolean> {
  if (!connected() || isSample(sourceId)) { toast('Forking needs a backend agent.'); return false; }
  try {
    const fork = await call<Agent>('agent', 'Fork', { idempotencyKey: idempotencyKey(), workspaceId: get().active, sourceId, prompt: task });
    if (!task) update(s => { s.selected.clear(); s.selected.add(fork.id); s.mode = 'message'; });
    toast(task ? `Forked #${sourceId} as #${fork.id}; it is working on the task.` : `Forked #${sourceId} as #${fork.id}. It is attached to the composer: tell it what to do.`);
    return true;
  } catch (error) { toast(errorText(error)); return false; }
}

// setAgentModel switches an existing agent to another provider and model (an agent's
// 3-dots menu): its next turn uses them; the transcript stays. A sample agent, or any
// agent with no backend, has no server record: the choice is kept on the page only.
export async function setAgentModel(agentId: number, choiceId: string) {
  const choice = modelOptionsNow().find(c => c.id === choiceId) || ownChoice(agentId, choiceId);
  const agent = findAgent(agentId);
  if (!choice || !agent || (agent.provider === choice.provider && agent.model === choice.model)) return;
  if (!connected() || isSample(agentId)) {
    update(s => { const a = findAgentIn(s, agentId); if (a) { a.provider = choice.provider; a.model = choice.model; a.modelLabel = modelLabel(choice.provider, choice.model); } });
    save();
    return;
  }
  try { await call('agent', 'SetModel', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentId, provider: choice.provider, model: choice.model }); }
  catch (error) { toast(errorText(error)); }
}
// the agent's own model, shown ticked in its menu even when no provider lists it
function ownChoice(agentId: number, id: string) {
  const a = findAgent(agentId);
  return a?.provider && a.model && id === `${a.provider}/${a.model}` ? { id, provider: a.provider, model: a.model, label: a.model } : undefined;
}

// Ctrl/Cmd+Alt+N and bare /new: detach recipients so Enter creates a new agent.
// The chat's text box takes the words now, so with no recipient they go to the supervisor.
export function focusNewAgent() {
  update(s => { s.selected.clear(); s.mode = 'message'; });
  selectPanel('supervisor');
}

// serverIds lists the IDs of attachments stored on the backend.
const serverIds = (files: Attachment[]) => files.filter(f => f.server).map(f => f.id);

export async function newAgent(prompt: string, attachments: Attachment[] = [], parentId = 0): Promise<boolean> {
  const choice = currentChoice();
  if (connected() && !isSample(parentId)) {
    if (!choice) { toast('Add a model provider first.'); showProviders(); return false; }
    try {
      // Subagents work in their parent's project; an attached project must match it.
      const attached = get().attachedProject;
      const parent = parentId ? findAgent(parentId) : undefined;
      if (parent && attached && (parent.projectId || 0) !== attached) {
        toast(`#${parentId} works in ${projectName(parent.projectId) || 'another project'}; its subagents do too. Detach ${projectName(attached)} to add one.`);
        return false;
      }
      const projectId = parentId ? 0 : attached || 0;
      const agent = await call<Agent>('agent', 'Create', { idempotencyKey: idempotencyKey(), workspaceId: get().active, parentId, projectId, prompt, provider: choice.provider, model: choice.model, attachments: serverIds(attachments) });
      clearComposer();
      toast(`Agent #${agent.id} created${parentId ? ` under #${parentId}` : ''}.`);
      return true;
    } catch (error) { toast(`Could not create agent: ${errorText(error)}`); return false; }
  }
  const local = choice || findModel(get().composerModelId);
  if (parentId && !findAgent(parentId)) { toast(`Agent #${parentId} not found.`); return false; }
  const id = Math.max(0, ...get().workspaces.flatMap(w => flatten(w.agents)).map(a => a.id)) + 1;
  update(s => {
    const parent = parentId ? findAgentIn(s, parentId) : undefined;
    const agent: Agent = {
      id, title: prompt.split('\n')[0].slice(0, 120), prompt, status: 'paused', role: parent ? 'Subagent' : 'New task',
      provider: local.provider, agentType: 'xhaos', modelId: local.model, model: local.label, modelLabel: local.label, time: '0m', progress: 0,
      message: 'Task queued locally. Connect a backend to execute.',
      activity: [{ kind: 'user', text: prompt, attachments }, { kind: 'system', text: 'Task queued locally. No backend is connected.' }],
      children: [],
    };
    if (parent) (parent.children ||= []).push(agent); else workspaceOf(s).agents.unshift(agent);
    s.collapsed.add(id); s.search = '';
  });
  save(); clearComposer(); toast(`Agent #${id} created in the prototype.`);
  return true;
}

export async function sendMessage(agentIds: number[], text: string, attachments: Attachment[] = []) {
  const real = agentIds.filter(id => connected() && !isSample(id));
  // A message never moves an agent to another project (see projectConflict).
  const attached = get().attachedProject;
  const conflict = projectConflict(real.map(id => findAgent(id)).filter(a => a !== undefined), attached);
  if (conflict) {
    toast(`#${conflict.id} works in ${projectName(conflict.projectId) || 'another project'}, not ${projectName(attached)}. Detach the project to message it.`);
    return;
  }
  if (real.length) {
    try { await call('agent', 'Message', { idempotencyKey: idempotencyKey(), workspaceId: get().active, agentIds: real, body: text, attachments: serverIds(attachments) }); }
    catch (error) { toast(`Could not send: ${errorText(error)}`); return; }
    agentIds = agentIds.filter(id => !real.includes(id));
    if (!agentIds.length) { clearComposer(); toast(`Sent to ${real.map(id => '#' + id).join(', ')}.`); return; }
  }
  if (!activeAgents(workspace().agents).some(agent => agentIds.includes(agent.id))) { toast('That agent is not active in this workspace.'); return; }
  update(s => {
    activeAgents(workspaceOf(s).agents).filter(agent => agentIds.includes(agent.id))
      .forEach(agent => (agent.activity ||= [{ kind: 'assistant', text: agent.message || '' }]).push({ kind: 'user', text, attachments }));
  });
  save(); clearComposer(); toast('Message saved locally. No backend is connected.');
}

// ---- attention -------------------------------------------------------------
const newlyWaitingAgents = createAttentionTracker();
// Scrolls a newly waiting agent (or its nearest visible ancestor) into view once.
export function notifyAttention() {
  const s = get();
  const agents = workspaceOf(s).agents;
  const ids = newlyWaitingAgents(s.active, agents).filter(id => { const agent = findAgentIn(s, id); return !agent || !hasPendingQuestions(agent); });
  if (!ids.length || s.search || !globalThis.requestAnimationFrame) return;
  const path = agentPath(agents, ids[0]);
  requestAnimationFrame(() => {
    const target = path.reverse().map(id => document.querySelector(`[data-agent-row-id="${id}"]`)).find(Boolean);
    const scroller = document.getElementById('agents');
    if (!target || !target.isConnected || !scroller) return;
    const viewport = scroller.getBoundingClientRect();
    const rect = target.getBoundingClientRect();
    if (rect.top >= viewport.top + 8 && rect.bottom <= viewport.bottom - 16) return;
    const top = scroller.scrollTop + rect.top - viewport.top - (scroller.clientHeight - rect.height) / 2;
    scroller.scrollTo({ top: Math.max(0, top), behavior: globalThis.matchMedia?.('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth' });
  });
}
