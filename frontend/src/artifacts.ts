// The artifact tray, as the page shows it: rows, counts, URLs and texts. Pure
// functions (artifacts.test.ts); the state is ui/state/artifacts.ts.
import type { Artifact } from './types.ts';

// The server's download and preview address (package artifact, Path).
export const ARTIFACT_PATH = '/xhaos/artifact/';
export const artifactUrl = (id: number, preview = false): string => `${ARTIFACT_PATH}${id}${preview ? '?preview=1' : ''}`;

// The file name a download is saved under (the server sends the same).
export function downloadName(a: Pick<Artifact, 'name' | 'version'>): string {
  if (a.version <= 1) return a.name;
  const dot = a.name.lastIndexOf('.');
  const at = dot >= 0 ? dot : a.name.length; // like Go's filepath.Ext
  return `${a.name.slice(0, at)}-v${a.version}${a.name.slice(at)}`;
}

// artifactRows are the entries to show, newest first: one agent's, or all.
export function artifactRows(list: Artifact[], agentId?: number): Artifact[] {
  return list.filter(a => agentId === undefined || a.agentId === agentId).sort((a, b) => b.id - a.id);
}

// artifactCounts is how many entries each agent has.
export function artifactCounts(list: Artifact[]): Map<number, number> {
  const counts = new Map<number, number>();
  for (const a of list) counts.set(a.agentId, (counts.get(a.agentId) || 0) + 1);
  return counts;
}

// withArtifact adds an entry (or replaces the same id); an older page may see
// the same event twice.
export function withArtifact(list: Artifact[], a: Artifact): Artifact[] {
  return [a, ...list.filter(x => x.id !== a.id)].sort((x, y) => y.id - x.id);
}

export const withoutArtifact = (list: Artifact[], id: number): Artifact[] => list.filter(a => a.id !== id);

// Markdown entries are shown formatted; every other text entry as it is.
export const isMarkdown = (a: Pick<Artifact, 'name' | 'type'>): boolean => a.type === 'text/markdown' || /\.(md|markdown)$/i.test(a.name);

export const deleteArtifactText = (a: Pick<Artifact, 'name' | 'version'>): string =>
  `Delete '${a.name}'${a.version > 1 ? ` (version ${a.version})` : ''}? The file is removed for good. The agent cannot bring it back; only a new save adds it again.`;

// previewNote says what a preview leaves out ('' when it is whole).
export const previewNote = (truncated: boolean): string => truncated ? 'Showing the start of the file. Download it for the rest.' : '';

// emptyText is what the list says when it has nothing to show.
export const emptyText = (agentId?: number): string => agentId === undefined
  ? 'No artifacts yet. Files an agent saves for you (reports, exports, images) appear here.'
  : `Agent #${agentId} has not saved any artifacts.`;
