// SVG markup for the UI's line icons: the designed set (24×24 viewBox,
// 2 px stroke, round joins, butt ends, currentColor; see Icon.tsx).
// Each entry is the inner markup of the named file in the icon set's svg/icons/.
export const iconPaths = {
  // Two columns of agents. layout-two.svg
  grid: '<path d="M4.75 4L19.25 4A1.75 1.75 0 0 1 21 5.75L21 18.25A1.75 1.75 0 0 1 19.25 20L4.75 20A1.75 1.75 0 0 1 3 18.25L3 5.75A1.75 1.75 0 0 1 4.75 4ZM12 4L12 20"/>',
  // One column of agents (also the phone tab for the agents). layout-rows.svg
  list: '<path d="M4.75 4L19.25 4A1.75 1.75 0 0 1 21 5.75L21 18.25A1.75 1.75 0 0 1 19.25 20L4.75 20A1.75 1.75 0 0 1 3 18.25L3 5.75A1.75 1.75 0 0 1 4.75 4ZM3 12L21 12"/>',
  // plus.svg
  plus: '<path d="M12 4L12 20M4 12L20 12"/>',
  // A chevron, turned by its holder to open or close. chevron.svg
  arrow: '<path d="M9 5L14.76 10.76A1.75 1.75 0 0 1 14.76 13.24L9 19"/>',
  // send.svg
  send: '<path d="M10 12L20 12M14 6L18.76 10.76A1.75 1.75 0 0 1 18.76 13.24L14 18"/><rect x="6" y="11" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/><rect x="2" y="11" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/>',
  // Dictation. dictation.svg
  mic: '<path d="M10.75 3L13.25 3A1.75 1.75 0 0 1 15 4.75L15 10.25A1.75 1.75 0 0 1 13.25 12L10.75 12A1.75 1.75 0 0 1 9 10.25L9 4.75A1.75 1.75 0 0 1 10.75 3ZM5 9L5 12.28A1.75 1.75 0 0 0 5.51 13.51L7.49 15.49A1.75 1.75 0 0 0 8.72 16L15.28 16A1.75 1.75 0 0 0 16.51 15.49L18.49 13.51A1.75 1.75 0 0 0 19 12.28L19 9M12 16L12 21M8 21L16 21"/>',
  // search.svg
  search: '<circle cx="10" cy="10" r="6"/><path d="M15 15L21 21"/>',
  // MCP servers. mcp.svg
  plug: '<path d="M8 3L8 8M16 3L16 8M6.75 8L17.25 8A1.75 1.75 0 0 1 19 9.75L19 11.28A1.75 1.75 0 0 1 18.49 12.51L15.51 15.49A1.75 1.75 0 0 1 14.28 16L9.72 16A1.75 1.75 0 0 1 8.49 15.49L5.51 12.51A1.75 1.75 0 0 1 5 11.28L5 9.75A1.75 1.75 0 0 1 6.75 8ZM12 16L12 21"/>',
  // Channels. channels.svg
  chat: '<path d="M4.75 4L19.25 4A1.75 1.75 0 0 1 21 5.75L21 15.25A1.75 1.75 0 0 1 19.25 17L11.72 17A1.75 1.75 0 0 0 10.49 17.51L8.41 19.59A0.83 0.83 0 0 1 7 19L7 18.75A1.75 1.75 0 0 0 5.25 17L4.75 17A1.75 1.75 0 0 1 3 15.25L3 5.75A1.75 1.75 0 0 1 4.75 4Z"/><path d="M7 9L17 9M7 13L13 13"/>',
  // A side answer (/btw). aside.svg
  aside: '<path d="M4.75 4L19.25 4A1.75 1.75 0 0 1 21 5.75L21 15.25A1.75 1.75 0 0 1 19.25 17L11.72 17A1.75 1.75 0 0 0 10.49 17.51L8.41 19.59A0.83 0.83 0 0 1 7 19L7 18.75A1.75 1.75 0 0 0 5.25 17L4.75 17A1.75 1.75 0 0 1 3 15.25L3 5.75A1.75 1.75 0 0 1 4.75 4Z"/><rect x="7" y="9" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/><rect x="11" y="9" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/><rect x="15" y="9" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/>',
  // Boards. boards.svg
  board: '<path d="M4.75 4L19.25 4A1.75 1.75 0 0 1 21 5.75L21 14.25A1.75 1.75 0 0 1 19.25 16L4.75 16A1.75 1.75 0 0 1 3 14.25L3 5.75A1.75 1.75 0 0 1 4.75 4ZM8 21L10.76 18.24A1.75 1.75 0 0 1 13.24 18.24L16 21"/><path d="M7 12L8.76 10.24A1.75 1.75 0 0 1 11.24 10.24L11.76 10.76A1.75 1.75 0 0 0 14.24 10.76L16 9"/>',
  // The artifact tray. artifacts.svg
  tray: '<path d="M3 13L3 18.25A1.75 1.75 0 0 0 4.75 20L19.25 20A1.75 1.75 0 0 0 21 18.25L21 13M12 3L12 14M7 9L10.76 12.76A1.75 1.75 0 0 0 13.24 12.76L17 9"/>',
  // Memories. memories.svg
  memory: '<path d="M6.75 3L17.25 3A1.75 1.75 0 0 1 19 4.75L19 19.25A1.75 1.75 0 0 1 17.25 21L6.75 21A1.75 1.75 0 0 1 5 19.25L5 4.75A1.75 1.75 0 0 1 6.75 3ZM10 3L10 9.59A0.59 0.59 0 0 0 11 10L11 10A1.41 1.41 0 0 1 13 10L13 10A0.59 0.59 0 0 0 14 9.59L14 3M9 16L15 16"/>',
  // settings.svg
  settings: '<path d="M18.29 10L19.64 10A1.36 1.36 0 0 1 21 11.36L21 12.64A1.36 1.36 0 0 1 19.64 14L18.29 14A6.6 6.6 0 0 1 17.86 15.03L17.86 15.03L18.82 15.99A1.36 1.36 0 0 1 18.82 17.91L17.91 18.82A1.36 1.36 0 0 1 15.99 18.82L15.03 17.86A6.6 6.6 0 0 1 14 18.29L14 18.29L14 19.64A1.36 1.36 0 0 1 12.64 21L11.36 21A1.36 1.36 0 0 1 10 19.64L10 18.29A6.6 6.6 0 0 1 8.97 17.86L8.97 17.86L8.01 18.82A1.36 1.36 0 0 1 6.09 18.82L5.18 17.91A1.36 1.36 0 0 1 5.18 15.99L6.14 15.03A6.6 6.6 0 0 1 5.71 14L5.71 14L4.36 14A1.36 1.36 0 0 1 3 12.64L3 11.36A1.36 1.36 0 0 1 4.36 10L5.71 10A6.6 6.6 0 0 1 6.14 8.97L6.14 8.97L5.18 8.01A1.36 1.36 0 0 1 5.18 6.09L6.09 5.18A1.36 1.36 0 0 1 8.01 5.18L8.97 6.14A6.6 6.6 0 0 1 10 5.71L10 5.71L10 4.36A1.36 1.36 0 0 1 11.36 3L12.64 3A1.36 1.36 0 0 1 14 4.36L14 5.71A6.6 6.6 0 0 1 15.03 6.14L15.03 6.14L15.99 5.18A1.36 1.36 0 0 1 17.91 5.18L18.82 6.09A1.36 1.36 0 0 1 18.82 8.01L17.86 8.97A6.6 6.6 0 0 1 18.29 10Z"/><circle cx="12" cy="12" r="3"/>',
  // check.svg
  check: '<path d="M4 12L7.76 15.76A1.75 1.75 0 0 0 10.24 15.76L20 6"/>',
  // Questions from agents. questions.svg
  question: '<circle cx="12" cy="12" r="9"/><path d="M9 9L10.49 7.51A1.75 1.75 0 0 1 11.72 7L12.28 7A1.75 1.75 0 0 1 13.51 7.51L14.65 8.65A1.21 1.21 0 0 1 15 9.5L15 9.5A1.21 1.21 0 0 1 14.65 10.35L12.51 12.49A1.75 1.75 0 0 0 12 13.72L12 14"/><rect x="11" y="16" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/>',
  // expand.svg
  expand: '<path d="M3 9L3 4.75A1.75 1.75 0 0 1 4.75 3L9 3M15 3L19.25 3A1.75 1.75 0 0 1 21 4.75L21 9M21 15L21 19.25A1.75 1.75 0 0 1 19.25 21L15 21M9 21L4.75 21A1.75 1.75 0 0 1 3 19.25L3 15"/>',
  // shrink.svg
  shrink: '<path d="M9 3L9 7.25A1.75 1.75 0 0 1 7.25 9L3 9M21 9L16.75 9A1.75 1.75 0 0 1 15 7.25L15 3M15 21L15 16.75A1.75 1.75 0 0 1 16.75 15L21 15M3 15L7.25 15A1.75 1.75 0 0 1 9 16.75L9 21"/>',
  // Three columns of agents. layout-three.svg
  columns: '<path d="M4.75 4L19.25 4A1.75 1.75 0 0 1 21 5.75L21 18.25A1.75 1.75 0 0 1 19.25 20L4.75 20A1.75 1.75 0 0 1 3 18.25L3 5.75A1.75 1.75 0 0 1 4.75 4ZM9 4L9 20M15 4L15 20"/>',
  // Files and projects. files.svg
  folder: '<path d="M4.75 5L8.28 5A1.75 1.75 0 0 1 9.51 5.51L10.49 6.49A1.75 1.75 0 0 0 11.72 7L19.25 7A1.75 1.75 0 0 1 21 8.75L21 17.25A1.75 1.75 0 0 1 19.25 19L4.75 19A1.75 1.75 0 0 1 3 17.25L3 6.75A1.75 1.75 0 0 1 4.75 5Z"/>',
  // file.svg
  file: '<path d="M6.75 3L13.28 3A1.75 1.75 0 0 1 14.51 3.51L18.49 7.49A1.75 1.75 0 0 1 19 8.72L19 19.25A1.75 1.75 0 0 1 17.25 21L6.75 21A1.75 1.75 0 0 1 5 19.25L5 4.75A1.75 1.75 0 0 1 6.75 3ZM14 3L14 6.25A1.75 1.75 0 0 0 15.75 8L19 8"/>',
  // Nodes. nodes.svg
  server: '<path d="M4.75 3L19.25 3A1.75 1.75 0 0 1 21 4.75L21 8.25A1.75 1.75 0 0 1 19.25 10L4.75 10A1.75 1.75 0 0 1 3 8.25L3 4.75A1.75 1.75 0 0 1 4.75 3ZM4.75 14L19.25 14A1.75 1.75 0 0 1 21 15.75L21 19.25A1.75 1.75 0 0 1 19.25 21L4.75 21A1.75 1.75 0 0 1 3 19.25L3 15.75A1.75 1.75 0 0 1 4.75 14ZM12 7L18 7"/><rect x="6" y="6" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/><path d="M12 17L18 17"/><rect x="6" y="17" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/>',
  // A model. model.svg
  chip: '<path d="M7.75 6L16.25 6A1.75 1.75 0 0 1 18 7.75L18 16.25A1.75 1.75 0 0 1 16.25 18L7.75 18A1.75 1.75 0 0 1 6 16.25L6 7.75A1.75 1.75 0 0 1 7.75 6ZM11.75 10L12.25 10A1.75 1.75 0 0 1 14 11.75L14 12.25A1.75 1.75 0 0 1 12.25 14L11.75 14A1.75 1.75 0 0 1 10 12.25L10 11.75A1.75 1.75 0 0 1 11.75 10ZM9 2L9 6M15 2L15 6M9 18L9 22M15 18L15 22M2 9L6 9M2 15L6 15M18 9L22 9M18 15L22 15"/>',
  // close.svg
  close: '<path d="M6 6L18 18M18 6L6 18"/>',
  // The supervisor: the agent head with an antenna. supervisor.svg
  bot: '<path d="M5.75 7L18.25 7A1.75 1.75 0 0 1 20 8.75L20 18.25A1.75 1.75 0 0 1 18.25 20L5.75 20A1.75 1.75 0 0 1 4 18.25L4 8.75A1.75 1.75 0 0 1 5.75 7ZM12 2L12 7"/><rect x="8" y="11" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/><rect x="14" y="11" width="2" height="2" rx="0.5" fill="currentColor" stroke="none"/>',
  // More actions (agent and chat menus). more.svg
  more: '<rect x="3" y="10" width="4" height="4" rx="1" fill="currentColor" stroke="none"/><rect x="10" y="10" width="4" height="4" rx="1" fill="currentColor" stroke="none"/><rect x="17" y="10" width="4" height="4" rx="1" fill="currentColor" stroke="none"/>',
  // Workflows: two cards joined by a line (a placeholder; see workflows/icons.ts).
  workflow: '<path d="M3 3h7v7H3Z M14 14h7v7h-7Z M6.5 10v7.5H14"/>',
};
export type IconName = keyof typeof iconPaths;
