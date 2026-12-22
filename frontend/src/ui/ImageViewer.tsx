// The large view of a picture in the artifact tray: a modal that fits the
// picture to the screen, zooms it to 100% on a click (the stage then scrolls),
// steps to the next and the one before of the same agent's tray with the arrow
// keys, the buttons or a swipe, and closes on Escape. Download is beside the
// name. A picture over the preview cap is not fetched: it says so and offers
// the download (the same for one that fails to load).
import { useEffect, useRef, useState, type KeyboardEvent, type TouchEvent } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors, breakpoints } from './theme/tokens.stylex.ts';
import { Button } from './kit.tsx';
import { fileSize } from '../attachments.ts';
import { artifactUrl, downloadName, imageTooLarge, neighbour, positionText, swipeStep, tooLargeText, viewerStep } from '../artifacts.ts';
import type { Artifact } from '../types.ts';

export function ImageViewer({ images, id, onShow, onClose }: {
  images: Artifact[]; // the pictures to step through, in the list's order
  id: number; // the one shown
  onShow: (id: number) => void;
  onClose: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const a = images.find(x => x.id === id);
  const [zoomed, setZoomed] = useState(false);
  const [failed, setFailed] = useState(false);
  const touch = useRef<{ x: number; y: number } | null>(null);
  useEffect(() => {
    const d = dialog.current;
    const opener = document.activeElement; // the thumbnail clicked: focus goes back to it
    if (d && !d.open) d.showModal();
    return () => {
      if (d?.open) d.close();
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus({ preventScroll: true });
    };
  }, []);
  useEffect(() => { setZoomed(false); setFailed(false); }, [id]);
  const next = neighbour(images, id, 1), before = neighbour(images, id, -1);
  // The next picture is fetched ahead, so stepping is quick.
  useEffect(() => { if (next && !imageTooLarge(next)) new Image().src = artifactUrl(next.id, true); }, [next?.id]);
  if (!a) return null;
  const go = (to: Artifact | null) => { if (to) onShow(to.id); };
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.ctrlKey || event.metaKey || event.altKey) return;
    const step = viewerStep(event.key);
    if (step) { event.preventDefault(); go(step > 0 ? next : before); }
  };
  const onTouchStart = (event: TouchEvent) => {
    const t = event.touches[0];
    touch.current = event.touches.length === 1 && t ? { x: t.clientX, y: t.clientY } : null; // two fingers pinch
  };
  const onTouchEnd = (event: TouchEvent) => {
    const from = touch.current, t = event.changedTouches[0];
    touch.current = null;
    if (!from || !t) return;
    const step = swipeStep(t.clientX - from.x, t.clientY - from.y, zoomed);
    if (step) go(step > 0 ? next : before);
  };
  const noPicture = imageTooLarge(a) || failed;
  return (
    <dialog ref={dialog} data-image-viewer={a.id} aria-label={`Picture ${a.name}`} onKeyDown={onKeyDown}
      onCancel={event => { event.preventDefault(); onClose(); }} {...stylex.props(s.dialog)}>
      <div {...stylex.props(s.frame)}>
        <div data-viewer-bar {...stylex.props(s.bar)}>
          <span data-viewer-name title={a.name} {...stylex.props(s.name)}>{a.name}{a.version > 1 ? ` v${a.version}` : ''}</span>
          <span data-viewer-position {...stylex.props(s.faint)}>{positionText(images, id)}</span>
          <span data-viewer-size {...stylex.props(s.faint, s.size)}>{fileSize(a.size)}</span>
          <span {...stylex.props(s.grow)} />
          {!noPicture && <Button data-viewer-zoom aria-pressed={zoomed} onClick={() => setZoomed(!zoomed)} sx={s.action}>{zoomed ? 'Fit' : '100%'}</Button>}
          <a data-viewer-download href={artifactUrl(a.id)} download={downloadName(a)} {...stylex.props(s.action, s.link)}>Download</a>
          <Button data-viewer-close onClick={onClose} aria-label="Close" sx={s.action}>Close</Button>
        </div>
        <div {...stylex.props(s.stageBox)}>
          <div data-viewer-stage data-zoomed={zoomed || undefined} onTouchStart={onTouchStart} onTouchEnd={onTouchEnd}
            onClick={event => { if (event.target === event.currentTarget && !zoomed) onClose(); }}
            {...stylex.props(s.stage, !zoomed && s.stageFit)}>
            {noPicture
              ? <div data-viewer-message {...stylex.props(s.message)}>
                  <p {...stylex.props(s.text)}>{failed ? 'Could not load the picture. Download it instead.' : tooLargeText}</p>
                  <a href={artifactUrl(a.id)} download={downloadName(a)} {...stylex.props(s.action, s.link)}>Download ({fileSize(a.size)})</a>
                </div>
              : <img key={a.id} src={artifactUrl(a.id, true)} alt={a.name} onError={() => setFailed(true)} draggable={false}
                  onClick={() => setZoomed(!zoomed)} {...stylex.props(s.img, zoomed ? s.imgFull : s.imgFit)} />}
          </div>
          <Button data-viewer-before disabled={!before} onClick={() => go(before)} aria-label="Previous picture" sx={[s.step, s.stepBefore]}>‹</Button>
          <Button data-viewer-next disabled={!next} onClick={() => go(next)} aria-label="Next picture" sx={[s.step, s.stepNext]}>›</Button>
        </div>
      </div>
    </dialog>
  );
}

const s = stylex.create({
  dialog: { width: '100%', height: '100%', maxWidth: 'none', maxHeight: 'none', margin: 0, padding: 0, borderWidth: 0, backgroundColor: colors.bg, color: colors.text, '::backdrop': { backgroundColor: 'rgba(0,0,0,0.7)' } },
  frame: { display: 'flex', flexDirection: 'column', width: '100%', height: '100%', minHeight: 0 },
  bar: { display: 'flex', alignItems: 'center', gap: 10, padding: 8, paddingInline: 12, flexShrink: 0, backgroundColor: colors.panelHead, borderBottomWidth: 1, borderBottomStyle: 'solid', borderBottomColor: colors.line, fontSize: 12, minWidth: 0 },
  name: { color: colors.textStrong, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0, flexShrink: 1 },
  faint: { color: colors.textFaint, fontSize: 11, whiteSpace: 'nowrap', flexShrink: 0 },
  size: { display: { default: 'inline', [breakpoints.narrow]: 'none' } },
  grow: { flexGrow: 1 },
  action: { display: 'inline-flex', alignItems: 'center', flexShrink: 0, minHeight: { default: 26, [breakpoints.narrow]: 34 }, paddingInline: 10, fontSize: 12, color: colors.text, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineStrong, borderRadius: 4, backgroundColor: { default: 'transparent', ':hover': colors.hover } },
  link: { textDecoration: 'none' },
  stageBox: { position: 'relative', flex: 1, minHeight: 0, backgroundColor: colors.sunken },
  stage: { position: 'absolute', inset: 0, overflow: 'auto', display: 'flex' },
  stageFit: { touchAction: 'pan-y pinch-zoom', overflow: 'hidden' },
  img: { display: 'block', margin: 'auto', userSelect: 'none' },
  imgFit: { maxWidth: '100%', maxHeight: '100%', objectFit: 'contain', cursor: 'zoom-in' },
  imgFull: { maxWidth: 'none', maxHeight: 'none', flexShrink: 0, cursor: 'zoom-out' },
  message: { margin: 'auto', display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 12, padding: 16, textAlign: 'center' },
  text: { margin: 0, fontSize: 13, color: colors.textSoft },
  step: { position: 'absolute', top: '50%', transform: 'translateY(-50%)', width: { default: 40, [breakpoints.narrow]: 36 }, height: { default: 56, [breakpoints.narrow]: 48 }, display: 'flex', alignItems: 'center', justifyContent: 'center', fontSize: 28, lineHeight: 1, color: colors.textStrong, backgroundColor: { default: colors.menu, ':hover': colors.control }, borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineStrong, borderRadius: 6, opacity: { default: 0.9, ':disabled': 0.25 } },
  stepBefore: { left: 8 },
  stepNext: { right: 8 },
});
