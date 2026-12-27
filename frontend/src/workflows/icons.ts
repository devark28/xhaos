// PLACEHOLDER icons for the Workflows canvas and list: one for each kind of
// part (event, action) and one for each event and action type, drawn on a 24×24 grid with
// plain strokes (the UI sets the stroke, mitered corners, square ends). A
// separate icon set is being designed; it replaces the strings below and
// nothing else changes: the canvas asks iconFor(kind, type) and never looks
// at a type name itself. A type with no icon here gets `fallback`.
import { CUSTOM_TYPE, isCustom, type PartKind } from './catalog.ts';

const agent = 'M3 4h11v11H3Z M6.5 9h1.5 M10 9h1.5'; // a square head: the small mark sits at its bottom right
const meter = 'M3 8h18v8H3Z';

export const kindIcons: Record<PartKind, string> = {
  event: 'M3 12h4l3-7 4 14 3-7h4', // a pulse: something happened
  action: 'M7 4l12 8-12 8Z', // play: do this
};

export const typeIcons: Record<string, string> = {
  'agent.created': `${agent} M18.5 15v7 M15 18.5h7`,
  'agent.started': `${agent} M16 15.5l5 3-5 3Z`,
  'agent.turn_ended': `${agent} M15.5 15.5h6v6h-6Z`,
  'agent.completed': `${agent} M15 18.5l2.5 2.5 4.5-5`,
  'agent.waiting': `${agent} M18.5 14.5v5 M18.5 21v1.5`,
  'agent.terminated': `${agent} M15.5 15.5l6 6 M21.5 15.5l-6 6`,
  'agent.idle': `${agent} M15.5 17h6 M15.5 21h6`,
  'worktree.created': 'M5 3h4v4H5Z M5 17h4v4H5Z M7 7v10 M15 3h4v4h-4Z M17 7v2l-10 5',
  'provider.limit_warning': `${meter} M7 8v8 M11 8v8`,
  'provider.limit_reached': `${meter} M3 8l18 8`,
  'provider.limit_reset': `${meter} M6 12h3`,
  'memory.saved': 'M6 3h9l4 4v14H6Z M9 12h7 M9 16h5',
  'custom.<name>': 'M5 5h14v14H5Z M9 12h6 M12 9v6',
  'manual.run': 'M7 4l13 8-13 8Z',
  'webhook.received': 'M4 14v6h16v-6 M12 3v12 M8 11l4 4 4-4',
  'workflow.run_finished': 'M5 3v18 M5 4h13l-3 4 3 4H5',

  'agent.start': `${agent} M16 15.5l5 3-5 3Z`,
  'agent.message': 'M3 5h18v11H10l-5 4v-4H3Z',
  'agent.terminate': `${agent} M15.5 15.5l6 6 M21.5 15.5l-6 6`,
  'model.switch': 'M4 8h14 M14 4l4 4-4 4 M20 16H6 M10 12l-4 4 4 4',
  'model.restore': 'M20 12H6 M10 6l-6 6 6 6 M20 5v14',
  run_command: 'M3 5h18v14H3Z M7 9l3 3-3 3 M12 15h5',
  clean_caches: 'M5 7h14 M9 7V4h6v3 M7 7l1 13h8l1-13',
  'github.pull_request': 'M5 3h4v4H5Z M5 17h4v4H5Z M7 7v10 M15 17h4v4h-4Z M17 17v-6h-5 M14 8l-3 3 3 3',
  'owner.ask': 'M3 3h18v18H3Z M9 9h6v3.5l-3 1.5v1.5 M12 18v1.5',
  notify: 'M6 17v-7l2-4h8l2 4v7 M4 17h16 M10 20h4',
  wait: 'M6 3h12 M6 21h12 M7 3c0 6 10 6 10 9s-10 3-10 9 M17 3c0 6-10 6-10 9', // an hourglass
  'event.emit': 'M4 12h9 M10 7l5 5-5 5 M18 5v14', // an arrow leaving
};

export const fallback = 'M5 5h14v14H5Z';

export const iconFor = (kind: PartKind, type?: string): string => {
  const t = type && isCustom(type) ? CUSTOM_TYPE : type; // every custom.<name> shares one icon
  return (t ? typeIcons[t] : undefined) ?? (t ? fallback : kindIcons[kind]);
};
