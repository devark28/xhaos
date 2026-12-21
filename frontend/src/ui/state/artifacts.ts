// The artifact tray's state: the workspace's entries (metadata only; the
// bytes are fetched on download or preview), kept current by the stream.
import { call } from './backend.ts';
import { get, update, toast, errorText } from './store.ts';
import { openPanel } from './panels.ts';
import { withArtifact, withoutArtifact } from '../../artifacts.ts';
import type { Artifact, BackendEvent } from '../../types.ts';

// The tray loads when its panel opens (loadArtifacts), not with the page; after
// that the live events keep it current, and a resync reloads it.
let loaded = false;
export const artifactsAreLoaded = () => loaded;
export async function loadArtifacts() {
  if (!loaded) await refreshArtifacts();
}

// refreshArtifacts loads every agent's entries, newest first.
export async function refreshArtifacts() {
  try {
    const list: { artifacts: Artifact[] } = await call('artifact', 'List', { workspaceId: get().active, agentId: 0 });
    update(s => { s.artifacts = list.artifacts; });
    loaded = true;
  } catch (error) { toast(`Could not load artifacts: ${errorText(error)}`); }
}

// onArtifactEvent applies artifact.created / artifact.deleted; false for other events.
export function onArtifactEvent(event: BackendEvent): boolean {
  if (event.kind === 'artifact.created') {
    update(s => { s.artifacts = withArtifact(s.artifacts, event.data as Artifact); });
    return true;
  }
  if (event.kind === 'artifact.deleted') {
    update(s => { s.artifacts = withoutArtifact(s.artifacts, Number(event.data?.id)); });
    return true;
  }
  return false;
}

// deleteArtifact removes an entry for good (the owner, after the dialog).
export async function deleteArtifact(id: number) {
  try {
    await call('artifact', 'Delete', get().active, id);
    update(s => { s.artifacts = withoutArtifact(s.artifacts, id); });
  } catch (error) { toast(`Could not delete the artifact: ${errorText(error)}`); }
}

// showArtifacts opens the Artifacts tab, on one agent's entries or all of them.
export function showArtifacts(agentId?: number) { openPanel('artifacts', agentId === undefined ? {} : { agentId }); }
