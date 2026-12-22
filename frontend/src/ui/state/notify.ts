// A notify hook ran (hook.Notice, kind 'notify'): the page shows its line as a
// toast that opens the agent, and, when the page is hidden and the owner
// allowed it, as the browser's own notification. Nothing is stored: a page
// that was closed learns of it from the hook's Runs.
import { get, toast } from './store.ts';
import { showAgent } from './location.ts';
import type { HookNotice } from '../../hooks.ts';

// canNotify: this browser has notifications, and the owner has not decided yet or allowed them.
export const notificationState = (): 'unsupported' | NotificationPermission =>
  typeof Notification === 'undefined' ? 'unsupported' : Notification.permission;

export async function allowNotifications(): Promise<NotificationPermission | 'unsupported'> {
  if (typeof Notification === 'undefined') return 'unsupported';
  try { return await Notification.requestPermission(); } catch { return Notification.permission; }
}

export function onHookNotice(n: HookNotice) {
  if (n?.kind !== 'notify' || !n.text || n.workspaceId !== get().active) return;
  toast(n.text, n.agentId || undefined);
  if (typeof document === 'undefined' || !document.hidden || notificationState() !== 'granted') return;
  try {
    const note = new Notification('Xhaos', { body: n.text, tag: 'xhaos-hook' });
    note.onclick = () => { globalThis.focus(); if (n.agentId) showAgent(n.agentId); note.close(); };
  } catch { /* a browser that refuses (some phones) still has the toast */ }
}
