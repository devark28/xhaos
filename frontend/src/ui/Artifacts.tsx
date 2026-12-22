// The Artifacts panel: the files agents saved in their trays for you, newest
// first, one card each: name, agent, size, time, Preview (text, markdown, and
// PNG, JPEG, GIF, WebP pictures), Download and Delete (asks first). Nothing of
// a picture is fetched until its Preview is pressed: then its thumbnail shows
// on the card (Hide collapses it) and a click on the thumbnail opens the large
// view. Opened from an agent's card it shows that
// agent's files; Show all lists every agent's. Agents only add: nothing here
// edits an entry, and a file saved again under the same name is a new card
// ("v2"). Entries stay when the agent terminates.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors, fonts } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { ConfirmDialog } from './Confirm.tsx';
import { ImageViewer } from './ImageViewer.tsx';
import { formatTime } from './appearance.ts';
import { fileSize } from '../attachments.ts';
import { markdown } from '../markdown.ts';
import { useApp, findAgentIn, errorText } from './state/store.ts';
import { artifactsAreLoaded, deleteArtifact, loadArtifacts, showArtifacts } from './state/artifacts.ts';
import { artifactRows, artifactUrl, deleteArtifactText, downloadName, emptyText, imagesOfAgent, imageTooLarge, isImage, isMarkdown, previewNote, toggled, tooLargeText } from '../artifacts.ts';
import type { Artifact } from '../types.ts';

type Preview = { state: 'loading' } | { state: 'error'; message: string } | { state: 'ready'; text: string; truncated: boolean };

// The preview of one text entry, fetched when opened.
function PreviewBody({ a }: { a: Artifact }) {
  const [view, setView] = useState<Preview>({ state: 'loading' });
  useEffect(() => {
    let live = true;
    fetch(artifactUrl(a.id, true), { credentials: 'same-origin' })
      .then(async r => {
        if (!r.ok) throw new Error(`${r.status} ${(await r.text()).trim()}`);
        const text = await r.text();
        if (live) setView({ state: 'ready', text, truncated: r.headers.get('X-Artifact-Truncated') === '1' });
      })
      .catch(error => { if (live) setView({ state: 'error', message: errorText(error) }); });
    return () => { live = false; };
  }, [a.id]);
  if (view.state === 'loading') return <p data-preview-state="loading" {...stylex.props(styles.muted)}>Loading…</p>;
  if (view.state === 'error') return <p data-preview-state="error" {...stylex.props(styles.error)}>Could not load the preview: {view.message}</p>;
  return (
    <div data-preview={a.id}>
      {isMarkdown(a)
        ? <div {...stylex.props(styles.markdown)}><div className="markdown-body" dangerouslySetInnerHTML={{ __html: markdown(view.text) }} /></div>
        : <pre {...stylex.props(styles.pre)}>{view.text}</pre>}
      {view.truncated && <p data-preview-truncated {...stylex.props(styles.muted)}>{previewNote(true)}</p>}
    </div>
  );
}

// The thumbnail of a picture, mounted only once its Preview is pressed (so
// nothing is fetched before): a button that opens the large view. A picture
// over the preview cap is not asked for.
function Thumb({ a, onOpen }: { a: Artifact; onOpen: () => void }) {
  const [failed, setFailed] = useState(false);
  const none = imageTooLarge(a) || failed;
  return (
    <button type="button" data-artifact-thumb={a.id} data-thumb-state={imageTooLarge(a) ? 'too-large' : failed ? 'error' : 'image'} onClick={onOpen}
      aria-label={`View ${a.name}`} title={none ? undefined : `View ${a.name}`} {...stylex.props(styles.thumb)}>
      {none
        ? <span {...stylex.props(styles.thumbNote)}>{failed ? 'Could not load the preview' : tooLargeText}</span>
        : <img src={artifactUrl(a.id, true)} alt="" loading="lazy" decoding="async" draggable={false} onError={() => setFailed(true)} {...stylex.props(styles.thumbImg)} />}
    </button>
  );
}

function AgentLabel({ id }: { id: number }) {
  const title = useApp(s => findAgentIn(s, id)?.title);
  return <>#{id}{title ? ` ${title}` : ''}</>;
}

// A long tray shows its newest entries first and the rest on request. (When
// the shared MoreList of the scalable-lists change is in main, it replaces this.)
const FIRST = 20;
const STEP = 20;

export function ArtifactList({ agentId }: { agentId?: number }) {
  const all = useApp(s => s.artifacts);
  const rows = artifactRows(all, agentId);
  // The tray is read as the panel opens (once; the live events keep it current).
  const [loaded, setLoaded] = useState(artifactsAreLoaded());
  useEffect(() => { void loadArtifacts().then(() => setLoaded(true)); }, []);
  const [shown, setShown] = useState(FIRST);
  const [previewing, setPreviewing] = useState<number | null>(null);
  const [pictures, setPictures] = useState<ReadonlySet<number>>(new Set()); // pictures whose Preview is pressed
  const togglePicture = (id: number) => setPictures(was => toggled(was, id));
  const [viewing, setViewing] = useState<number | null>(null); // the picture in the large view
  const [deleting, setDeleting] = useState<number | null>(null);
  const [busy, setBusy] = useState(false);
  const asked = rows.find(a => a.id === deleting); // gone elsewhere: the dialog closes
  const remove = async () => {
    if (!asked || busy) return;
    setBusy(true);
    try { await deleteArtifact(asked.id); } finally { setBusy(false); setDeleting(null); }
  };
  const viewed = all.find(a => a.id === viewing); // deleted meanwhile: the view closes
  const viewable = viewed ? imagesOfAgent(all, viewed.agentId) : [];
  if (!loaded && !rows.length) return <p data-artifacts-loading {...stylex.props(styles.muted)}>Loading…</p>;
  if (!rows.length) return <p data-artifacts-empty {...stylex.props(styles.muted)}>{emptyText(agentId)}</p>;
  return (
    <div data-artifact-list {...stylex.props(styles.list)}>
      {rows.slice(0, shown).map(a => (
        <section key={a.id} data-artifact={a.id} {...stylex.props(styles.row)}>
          <div {...stylex.props(styles.line)}>
            <span data-artifact-name title={a.name} {...stylex.props(styles.name)}>{a.name}</span>
            {a.version > 1 && <span data-artifact-version title={`Saved again under the same name; downloads as ${downloadName(a)}`} {...stylex.props(styles.tag)}>v{a.version}</span>}
          </div>
          <div data-artifact-meta {...stylex.props(styles.meta)}>
            <button type="button" data-artifact-agent={a.agentId} onClick={() => showArtifacts(a.agentId)} title={`Show only #${a.agentId}'s artifacts`} {...stylex.props(styles.agent)}><AgentLabel id={a.agentId} /></button>
            <span data-artifact-size>{fileSize(a.size)}</span>
            <time data-artifact-time dateTime={a.createdAt} title={new Date(a.createdAt).toLocaleString()}>{formatTime(a.createdAt)}</time>
          </div>
          <div {...stylex.props(styles.actions)}>
            {isImage(a) && <Button data-preview-artifact={a.id} aria-pressed={pictures.has(a.id)} onClick={() => togglePicture(a.id)}>{pictures.has(a.id) ? 'Hide' : 'Preview'}</Button>}
            {a.text && <Button data-preview-artifact={a.id} aria-pressed={previewing === a.id} onClick={() => setPreviewing(previewing === a.id ? null : a.id)}>{previewing === a.id ? 'Hide' : 'Preview'}</Button>}
            <a data-download-artifact={a.id} href={artifactUrl(a.id)} download={downloadName(a)} {...stylex.props(styles.download)}>Download</a>
            <Button data-delete-artifact={a.id} onClick={() => setDeleting(a.id)}>Delete</Button>
          </div>
          {previewing === a.id && <PreviewBody a={a} />}
          {isImage(a) && pictures.has(a.id) && <Thumb a={a} onOpen={() => setViewing(a.id)} />}
        </section>
      ))}
      {(rows.length > shown || shown > FIRST) && (
        <div {...stylex.props(styles.foot)}>
          {rows.length > shown && <Button data-list-more onClick={() => setShown(shown + STEP)}>Show {Math.min(STEP, rows.length - shown)} more</Button>}
          {rows.length > shown && <span {...stylex.props(styles.muted)}>{rows.length - shown} not shown</span>}
          {shown > FIRST && <Button data-list-less onClick={() => setShown(FIRST)}>Show fewer</Button>}
        </div>
      )}
      {viewed && <ImageViewer images={viewable} id={viewed.id} onShow={setViewing} onClose={() => setViewing(null)} />}
      <ConfirmDialog open={asked !== undefined} text={asked ? deleteArtifactText(asked) : ''} action="Delete" busy={busy}
        onConfirm={() => void remove()} onCancel={() => setDeleting(null)} />
    </div>
  );
}

// The panel's heading action: back to every agent's files.
export function ShowAll() {
  return <Button id="artifacts-show-all" onClick={() => showArtifacts()}>Show all agents</Button>;
}

const styles = stylex.create({
  list: { display: 'flex', flexDirection: 'column', gap: 6 },
  foot: { display: 'flex', alignItems: 'center', gap: 8, marginTop: 2 },
  muted: { color: colors.textFaint, fontSize: 12, margin: 0 },
  error: { color: colors.danger, fontSize: 12, margin: 0 },
  row: { display: 'flex', flexDirection: 'column', gap: 4, padding: 8, borderRadius: 4, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineFaint, minWidth: 0 },
  line: { display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 },
  name: { fontSize: 12, color: colors.text, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0 },
  tag: { fontSize: 10, color: colors.brand, flexShrink: 0 },
  meta: { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 8, fontSize: 10, color: colors.textFaint, minWidth: 0 },
  agent: { backgroundColor: 'transparent', borderWidth: 0, padding: 0, cursor: 'pointer', color: colors.textMuted, fontFamily: 'inherit', fontSize: 10, maxWidth: '100%', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', textDecoration: { default: 'none', ':hover': 'underline' } },
  actions: { display: 'flex', flexWrap: 'wrap', gap: 4, fontSize: 11 },
  download: { display: 'inline-flex', alignItems: 'center', paddingInline: 8, borderRadius: 4, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineFaint, color: 'inherit', textDecoration: 'none', fontSize: 11, backgroundColor: { default: 'transparent', ':hover': colors.hover } },
  thumb: { display: 'flex', alignItems: 'center', justifyContent: 'center', width: '100%', height: 120, padding: 0, overflow: 'hidden', cursor: 'pointer', borderRadius: 4, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineFaint, backgroundColor: colors.chip, color: colors.textFaint },
  thumbImg: { width: '100%', height: '100%', objectFit: 'cover', objectPosition: 'top left', display: 'block' },
  thumbNote: { fontSize: 11, padding: 8, textAlign: 'center' },
  pre: { margin: 0, marginTop: 4, padding: 8, maxHeight: 320, overflow: 'auto', fontFamily: fonts.mono, fontSize: 11, lineHeight: 1.5, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', backgroundColor: colors.chip, borderRadius: 4 },
  markdown: { marginTop: 4, padding: 8, maxHeight: 320, overflow: 'auto', fontSize: 12, borderRadius: 4, backgroundColor: colors.chip, overflowWrap: 'anywhere' },
});
