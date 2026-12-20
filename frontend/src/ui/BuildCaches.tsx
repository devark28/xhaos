// Settings → Build caches: where Rust builds go and how much of them is kept,
// and which folders the "Clean build caches" hook action may remove. The
// action itself is a hook (Settings → Hooks); these are its settings, and
// they apply to every project of the workspace, whatever its language.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button, Info } from './kit.tsx';
import { Toggle } from './AppearanceSettings.tsx';
import { call } from './state/backend.ts';
import { errorText, useApp } from './state/store.ts';
import { cachesText, capText, parseCaches, type HookOverview } from '../hooks.ts';

const SHARE_HINT = 'Every command in every project builds Rust into one folder per project (CARGO_TARGET_DIR, kept in the project’s cache outside its worktrees) instead of one target/ per worktree. Worktrees of a project reuse each other’s builds, and removing a worktree frees nothing because it holds no build. Trade-offs: cargo builds running at once in one project wait for each other on the folder’s lock, and a different branch rebuilds some of what another left. It applies to commands started afterwards and is not tied to any language: it is only an environment variable.';
const CAP_HINT = 'The most a project’s shared Rust folder may hold, in GB. When a “Clean build caches” hook runs and the folder is larger, its oldest build folders (debug, release, a target triple…) are removed until it fits, unless cargo is building in one. The bytes freed show in the run log like any cleanup. 0: no limit.';
const FOLDERS_HINT = 'One folder name per line, relative to a worktree. “target | Cargo.toml” cleans target only where a Cargo.toml sits beside it. A folder is removed only when git ignores it and tracks no file in it, only in worktrees an agent created, and only up to 4 folders below a worktree’s root. Source folders and .git are refused. Not tied to a language: add any build output folder.';

export function BuildCaches() {
  const ws = useApp(s => s.active);
  const [over, setOver] = useState<HookOverview | null>(null);
  const [share, setShare] = useState(true), [cap, setCap] = useState('20'), [caches, setCaches] = useState('');
  const [note, setNote] = useState('');

  const load = async () => {
    try {
      const o = await call<HookOverview>('hook', 'Hooks', ws);
      setOver(o); setShare(o.settings.shareRustTarget); setCap(String(o.settings.targetCapGB)); setCaches(cachesText(o.settings.caches));
    } catch (e) { setNote(errorText(e)); }
  };
  useEffect(() => { void load(); }, [ws]);
  if (!over) return <p {...stylex.props(s.muted)}>{note || 'Loading…'}</p>;

  const capNumber = Number(cap.trim());
  const capOk = cap.trim() !== '' && Number.isInteger(capNumber) && capNumber >= 0;
  const setSharing = async (on: boolean) => {
    setNote('');
    try { const out = await call<HookOverview['settings']>('hook', 'SetBuildCaches', { workspaceId: ws, shareRustTarget: on, targetCapGB: over.settings.targetCapGB }); setShare(out.shareRustTarget); setOver({ ...over, settings: { ...over.settings, ...out } }); }
    catch (e) { setNote(errorText(e)); }
  };
  const save = async () => {
    if (!capOk) { setNote('The size limit is a whole number of GB (0: none).'); return; }
    try {
      await call('hook', 'SetBuildCaches', { workspaceId: ws, shareRustTarget: share, targetCapGB: capNumber });
      await call('hook', 'SetCaches', { workspaceId: ws, caches: parseCaches(caches) });
      await load(); setNote('Saved.');
    } catch (e) { setNote(errorText(e)); }
  };

  return (
    <div data-build-caches {...stylex.props(s.root)}>
      <p {...stylex.props(s.muted)}>Keep build output from filling the disk. These apply to every project of the workspace; the cleaning itself runs from a hook with the action “Clean build caches” (Settings → Hooks).</p>
      <Toggle name="share-rust-target" label="Share Rust build output per project" hint={SHARE_HINT} on={share} onChange={on => void setSharing(on)} />
      <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Size limit (GB)<Info text={CAP_HINT} /></span>
        <input data-target-cap inputMode="numeric" value={cap} onChange={e => setCap(e.target.value)} aria-label="Size limit of a project’s shared Rust folder, in GB" {...stylex.props(s.input)} /></label>
      <span {...stylex.props(s.muted)}>{share ? `A project’s shared Rust folder is trimmed to ${capText(capNumber || 0)} when a cleanup runs.` : 'Sharing is off: Rust builds go to target/ in each worktree.'}</span>
      <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Cache folders<Info text={FOLDERS_HINT} /></span>
        <textarea data-hooks-caches rows={5} value={caches} onChange={e => setCaches(e.target.value)} {...stylex.props(s.input, s.mono)} /></label>
      <span data-caches-rule {...stylex.props(s.muted)}>Only git-ignored folders with these names, at most 4 levels below a worktree’s root, and never a folder that holds tracked files. Default: {cachesText(over.defaultCaches).replace(/\n/g, ', ')}.</span>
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
  actions: { display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 8 },
  note: { flexGrow: 1, minWidth: 0, color: colors.textMuted, fontSize: 10, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
});
