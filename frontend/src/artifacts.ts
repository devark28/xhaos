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

// ---- pictures -------------------------------------------------------------------

// A picture is a PNG, JPEG, GIF or WebP the server found by its bytes (never by
// its name; SVG is text, not a picture here, because it can carry script).
export const isImage = (a: Pick<Artifact, 'image'>): boolean => Boolean(a.image);

// imageTooLarge: a picture over the server's preview cap. The page does not
// ask for it; it says so and offers the download.
export const imageTooLarge = (a: Pick<Artifact, 'image' | 'tooLarge'>): boolean => isImage(a) && Boolean(a.tooLarge);

export const tooLargeText = 'Too large to preview. Download it.';

// imagesOfAgent are the pictures of one agent's tray, in the list's order
// (newest first): what the large view steps through.
export function imagesOfAgent(list: Artifact[], agentId: number): Artifact[] {
  return artifactRows(list, agentId).filter(isImage);
}

// neighbour is the picture `step` places on in the list (1 next, -1 before), or
// null at either end or when id is not in it.
export function neighbour<T extends { id: number }>(images: T[], id: number, step: number): T | null {
  const at = images.findIndex(a => a.id === id);
  return at < 0 ? null : images[at + step] ?? null;
}

// positionText is "3 of 42" for the large view.
export function positionText(images: { id: number }[], id: number): string {
  const at = images.findIndex(a => a.id === id);
  return at < 0 ? '' : `${at + 1} of ${images.length}`;
}

// A key in the large view: arrows step; the rest is not ours.
export function viewerStep(key: string): -1 | 1 | 0 {
  if (key === 'ArrowRight') return 1;
  if (key === 'ArrowLeft') return -1;
  return 0;
}

export const SWIPE_MIN = 48; // px a finger moves sideways to turn a page

// swipeStep is the step a finger's drag asks for: left turns to the next
// picture, right to the one before. A drag that is mostly vertical (a scroll,
// a pull) or short is none, and so is any drag while the picture is zoomed
// (it pans then).
export function swipeStep(dx: number, dy: number, zoomed: boolean): -1 | 0 | 1 {
  if (zoomed || Math.abs(dx) < SWIPE_MIN || Math.abs(dx) < Math.abs(dy) * 1.5) return 0;
  return dx < 0 ? 1 : -1;
}

// toggled is the set with id added, or removed when it was there: the pictures
// whose Preview is pressed. Nothing of a picture is fetched until it is in it.
export function toggled(set: ReadonlySet<number>, id: number): Set<number> {
  const now = new Set(set);
  if (!now.delete(id)) now.add(id);
  return now;
}
