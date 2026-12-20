// Page-wide keyboard and pointer behavior, installed once at startup.
import { get } from './state/store.ts';
import { closeBtw } from './state/composer.ts';
import { focusNewAgent } from './state/agents.ts';
import { showMessageComposer } from './state/panels.ts';

const openMenus = () => [...document.querySelectorAll<HTMLDetailsElement>('[data-agent-menu][open]')];

export function installKeys() {
  // Clicking anywhere else closes open agent menus. The path is read from the
  // event, not from event.target: a click that swaps the menu's content (the
  // Model line opening its picker) removes the clicked button before this runs.
  window.addEventListener('click', event => {
    const inside = event.composedPath().some(node => node instanceof Element && node.matches('[data-agent-menu]'));
    if (!inside) openMenus().forEach(menu => { menu.open = false; });
  });
  window.addEventListener('keydown', event => {
    // Escape closes the topmost open thing: an agent menu, then the /btw
    // answer. (The side panel is always open.) Fields that use Escape
    // themselves call preventDefault.
    if (event.key === 'Escape' && !event.defaultPrevented) {
      const menus = openMenus();
      if (menus.length) { menus.forEach(menu => { menu.open = false; }); menus[0].querySelector('summary')?.focus({ preventScroll: true }); return; }
      if (get().btw) { closeBtw(); return; }
    }
    // Ctrl/Cmd+Alt+N: a new agent. Ctrl/Cmd+K: back to the message composer.
    if (event.key.toLowerCase() === 'n' && (event.ctrlKey || event.metaKey) && event.altKey) { event.preventDefault(); focusNewAgent(); }
    if ((event.ctrlKey || event.metaKey) && event.key === 'k') { event.preventDefault(); showMessageComposer(); }
  });
}
