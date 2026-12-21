// Settings → Build caches: the cleanup side of build output. Which folders the
// "Clean build caches" hook action may remove (in a worktree, or in a project's
// own cache folder), and how much a project's cache folders may hold. Making
// tools share a cache is a line in Settings → Command environment; these
// settings apply to every project of the workspace, whatever its language.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button, Info } from './kit.tsx';
import { openPanel } from './state/panels.ts';
import { call } from './state/backend.ts';
import { errorText, useApp } from './state/store.ts';
import { cachesText, capText, parseCaches, type HookOverview } from '../hooks.ts';

const FOLDERS_HINT = 'One folder per line. A plain name is relative to a worktree: “target | Cargo.toml” cleans target only where a Cargo.toml sits beside it; it is removed only when git ignores it and tracks no file in it, only in worktrees an agent created, and only up to 4 folders below a worktree’s root. Source folders and .git are refused. A name that starts with $XHAOS_PROJECT_CACHE/ is a folder in the project’s own cache, outside its worktrees: the place a line in Settings → Command environment points a tool’s cache at. Those are held to the size limit, oldest first; add “| whole” to a line to remove that folder only in one piece. Not tied to a language: add any build output folder.';
const CAP_HINT = 'The most the $XHAOS_PROJECT_CACHE folders listed above may hold together, per project, in GB. When a “Clean build caches” hook runs and they are larger, the oldest folders go first, whichever line they belong to, until they fit; a folder a build is using, or written to in the last few minutes, is left alone. The bytes freed show in the run log like any cleanup. 0: no limit.';

export function BuildCaches() {
  const ws = useApp(s => s.active);
  const [over, setOver] = useState<HookOverview | null>(null);
  const [cap, setCap] = useState('20'), [caches, setCaches] = useState('');
  const [note, setNote] = useState('');

  const load = async () => {
    try {
      const o = await call<HookOverview>('hook', 'Hooks', ws);
      setOver(o); setCap(String(o.settings.buildCapGB)); setCaches(cachesText(o.settings.caches));
    } catch (e) { setNote(errorText(e)); }
  };
  useEffect(() => { void load(); }, [ws]);
  if (!over) return <p {...stylex.props(s.muted)}>{note || 'Loading…'}</p>;

  const capNumber = Number(cap.trim());
  const capOk = cap.trim() !== '' && Number.isInteger(capNumber) && capNumber >= 0;
  const save = async () => {
    if (!capOk) { setNote('The size limit is a whole number of GB (0: none).'); return; }
    try {
      await call('hook', 'SetBuildCaches', { workspaceId: ws, capGB: capNumber });
      await call('hook', 'SetCaches', { workspaceId: ws, caches: parseCaches(caches) });
      await load(); setNote('Saved.');
    } catch (e) { setNote(errorText(e)); }
  };

  return (
    <div data-build-caches {...stylex.props(s.root)}>
      <p {...stylex.props(s.muted)}>Keep build output from filling the disk: cleaned by a hook with the action “Clean build caches” (<button type="button" data-open-hooks onClick={() => openPanel('settings', { section: 'hooks' })} {...stylex.props(s.link)}>Settings → Hooks</button>). To share one cache between a project’s worktrees, point a tool at it in <button type="button" data-open-command-env onClick={() => openPanel('settings', { section: 'command-env' })} {...stylex.props(s.link)}>Settings → Command environment</button> and list the folder here.</p>
      <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Cache folders<Info text={FOLDERS_HINT} /></span>
        <textarea data-hooks-caches rows={6} value={caches} onChange={e => setCaches(e.target.value)} aria-label="Cache folders, one per line" spellCheck={false} {...stylex.props(s.input, s.mono)} /></label>
      <span data-caches-rule {...stylex.props(s.muted)}>One per line. A plain name: only git-ignored folders with that name, at most 4 levels below a worktree’s root, never one that holds tracked files. $XHAOS_PROJECT_CACHE/name: a folder in the project’s own cache. Default: {cachesText(over.defaultCaches).replace(/\n/g, ', ')}.</span>
      <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Size limit (GB)<Info text={CAP_HINT} /></span>
        <input data-target-cap inputMode="numeric" value={cap} onChange={e => setCap(e.target.value)} aria-label="Size limit of a project’s cache folders, in GB" {...stylex.props(s.input)} /></label>
      <span {...stylex.props(s.muted)}>A project’s $XHAOS_PROJECT_CACHE folders listed above are trimmed to {capText(capNumber || 0)} when a cleanup runs.</span>
      <div {...stylex.props(s.actions)}>
        {note && <span data-hooks-note {...stylex.props(s.note)}>{note}</span>}
        <Button data-hooks-caches-save onClick={() => void save()}>Save</Button>
      </div>
    </div>
  );
}

const s = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 6, marginBottom: 12, fontSize: 11 },
  muted: { margin: 0, color: colors.textFaint, fontSize: 10.5, lineHeight: 1.5 },
  row: { display: 'grid', gridTemplateColumns: '110px 1fr', alignItems: 'center', gap: 8 },
  label: { color: colors.textFaint, fontSize: 10 },
  input: { minWidth: 0, backgroundColor: colors.input, color: colors.text, borderWidth: 0, borderRadius: 3, paddingBlock: 5, paddingInline: 7, fontSize: 11, fontFamily: 'inherit' },
  mono: { fontFamily: 'ui-monospace, monospace', resize: 'vertical' },
  link: { padding: 0, borderWidth: 0, backgroundColor: 'transparent', color: colors.textSub, textDecorationLine: 'underline', cursor: 'pointer', fontFamily: 'inherit', fontSize: 'inherit' },
  actions: { display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 8 },
  note: { flexGrow: 1, minWidth: 0, color: colors.textMuted, fontSize: 10, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
});
