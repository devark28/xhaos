// Settings → Build caches: which build tools share a cache folder per project
// (a list of environment variables), how much the shared folders may hold in
// all, and which folders the "Clean build caches" hook action may remove. The
// action itself is a hook (Settings → Hooks); these are its settings, and
// they apply to every project of the workspace, whatever its language.
import { useEffect, useState } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors } from './theme/tokens.stylex.ts';
import { Button, Info } from './kit.tsx';
import { Toggle } from './AppearanceSettings.tsx';
import { call } from './state/backend.ts';
import { errorText, useApp } from './state/store.ts';
import { buildCachesText, cachesText, capText, parseBuildCaches, parseCaches, sameBuildCaches, type HookOverview } from '../hooks.ts';

const LIST_HINT = 'Each line is an environment variable that every command in every project gets, pointing at a folder in the project’s own cache (outside its worktrees), so all worktrees of a project use one cache per tool instead of one each. They are always on for the lines listed. Only tools whose caches are made to be shared belong here; never a folder that is part of one worktree (node_modules, a virtualenv, a CMake build folder). Trade-offs: two builds with the same tool at once in one project wait for its lock; a broken or poisoned cache affects every worktree of that project, never another project; the size limit below bounds the disk. A command that needs a clean build sets the variable itself for that one command (NAME=/tmp/x the-tool). “| by part” lets the size limit remove the folders inside one at a time; without it the folder goes whole.';
const CAP_HINT = 'The most all of a project’s shared build caches may hold together, in GB. When a “Clean build caches” hook runs and they are larger, the oldest folders go first, whichever tool they belong to, until they fit; a folder a build is using, or written to in the last few minutes, is left alone. The bytes freed show in the run log like any cleanup. 0: no limit.';
const FOLDERS_HINT = 'One folder name per line, relative to a worktree. “target | Cargo.toml” cleans target only where a Cargo.toml sits beside it. A folder is removed only when git ignores it and tracks no file in it, only in worktrees an agent created, and only up to 4 folders below a worktree’s root. Source folders and .git are refused. Not tied to a language: add any build output folder.';
const ADVANCED_HINT = 'Sharing is on for every listed tool; there is no reason to turn it off except to find out whether a shared cache causes a problem. Off: commands get none of the variables above, and each tool uses its own default place again. Applies to commands started afterwards.';

export function BuildCaches() {
  const ws = useApp(s => s.active);
  const [over, setOver] = useState<HookOverview | null>(null);
  const [share, setShare] = useState(true), [cap, setCap] = useState('20'), [list, setList] = useState(''), [caches, setCaches] = useState('');
  const [note, setNote] = useState('');

  const load = async () => {
    try {
      const o = await call<HookOverview>('hook', 'Hooks', ws);
      setOver(o); setShare(o.settings.shareBuildCaches); setCap(String(o.settings.buildCapGB)); setList(buildCachesText(o.settings.buildCaches)); setCaches(cachesText(o.settings.caches));
    } catch (e) { setNote(errorText(e)); }
  };
  useEffect(() => { void load(); }, [ws]);
  if (!over) return <p {...stylex.props(s.muted)}>{note || 'Loading…'}</p>;

  const capNumber = Number(cap.trim());
  const capOk = cap.trim() !== '' && Number.isInteger(capNumber) && capNumber >= 0;
  const saved = over.settings;
  const setSharing = async (on: boolean) => {
    setNote('');
    try { const out = await call<HookOverview['settings']>('hook', 'SetBuildCaches', { workspaceId: ws, share: on, buildCaches: saved.buildCaches, capGB: saved.buildCapGB }); setShare(out.shareBuildCaches); setOver({ ...over, settings: { ...over.settings, ...out } }); }
    catch (e) { setNote(errorText(e)); }
  };
  const save = async () => {
    if (!capOk) { setNote('The size limit is a whole number of GB (0: none).'); return; }
    const parsed = parseBuildCaches(list);
    if ('error' in parsed) { setNote(parsed.error); return; }
    try {
      // A list that is the default one is saved as "the default", so a later release's additions reach it.
      await call('hook', 'SetBuildCaches', { workspaceId: ws, share, buildCaches: sameBuildCaches(parsed.list, over.defaultBuildCaches) ? null : parsed.list, capGB: capNumber });
      await call('hook', 'SetCaches', { workspaceId: ws, caches: parseCaches(caches) });
      await load(); setNote('Saved.');
    } catch (e) { setNote(errorText(e)); }
  };

  return (
    <div data-build-caches {...stylex.props(s.root)}>
      <p {...stylex.props(s.muted)}>Keep build output from filling the disk, and let a project’s worktrees reuse each other’s builds. These apply to every project of the workspace; the cleaning itself runs from a hook with the action “Clean build caches” (Settings → Hooks).</p>
      <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Shared caches<Info text={LIST_HINT} /></span>
        <textarea data-build-cache-list rows={4} value={list} onChange={e => setList(e.target.value)} aria-label="Build cache variables, one NAME = folder per line" spellCheck={false} {...stylex.props(s.input, s.mono)} /></label>
      <span data-build-cache-rule {...stylex.props(s.muted)}>One per line: NAME = folder in the project’s shared cache. {sameBuildCaches(parseOr(list), over.defaultBuildCaches) ? 'This is the default list.' : <>Default: {buildCachesText(over.defaultBuildCaches).replace(/\n/g, ', ')}. <button type="button" data-build-cache-reset onClick={() => setList(buildCachesText(over.defaultBuildCaches))} {...stylex.props(s.link)}>Use the default list</button></>}</span>
      <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Size limit (GB)<Info text={CAP_HINT} /></span>
        <input data-target-cap inputMode="numeric" value={cap} onChange={e => setCap(e.target.value)} aria-label="Size limit of a project’s shared build caches, in GB" {...stylex.props(s.input)} /></label>
      <span {...stylex.props(s.muted)}>{share ? `A project’s shared caches, all tools together, are trimmed to ${capText(capNumber || 0)} when a cleanup runs.` : 'Sharing is off: each tool uses its own default cache place.'}</span>
      <label {...stylex.props(s.row)}><span {...stylex.props(s.label)}>Cache folders<Info text={FOLDERS_HINT} /></span>
        <textarea data-hooks-caches rows={5} value={caches} onChange={e => setCaches(e.target.value)} {...stylex.props(s.input, s.mono)} /></label>
      <span data-caches-rule {...stylex.props(s.muted)}>Only git-ignored folders with these names, at most 4 levels below a worktree’s root, and never a folder that holds tracked files. Default: {cachesText(over.defaultCaches).replace(/\n/g, ', ')}.</span>
      <details data-build-cache-advanced {...stylex.props(s.advanced)}>
        <summary {...stylex.props(s.summary)}>Advanced</summary>
        <Toggle name="share-build-caches" label="Pass the variables to commands" hint={ADVANCED_HINT} on={share} onChange={on => void setSharing(on)} />
      </details>
      <div {...stylex.props(s.actions)}>
        {note && <span data-hooks-note {...stylex.props(s.note)}>{note}</span>}
        <Button data-hooks-caches-save onClick={() => void save()}>Save</Button>
      </div>
    </div>
  );
}

// parseOr: the list the text reads as, or none while a line is unfinished.
const parseOr = (text: string) => { const p = parseBuildCaches(text); return 'list' in p ? p.list : []; };

const s = stylex.create({
  root: { display: 'flex', flexDirection: 'column', gap: 6, marginBottom: 12, fontSize: 11 },
  muted: { margin: 0, color: colors.textFaint, fontSize: 10.5, lineHeight: 1.5 },
  row: { display: 'grid', gridTemplateColumns: '110px 1fr', alignItems: 'center', gap: 8 },
  label: { color: colors.textFaint, fontSize: 10 },
  input: { minWidth: 0, backgroundColor: colors.input, color: colors.text, borderWidth: 0, borderRadius: 3, paddingBlock: 5, paddingInline: 7, fontSize: 11, fontFamily: 'inherit' },
  mono: { fontFamily: 'ui-monospace, monospace', resize: 'vertical' },
  link: { background: 'none', borderWidth: 0, padding: 0, color: colors.brand, fontSize: 'inherit', cursor: 'pointer', textDecoration: 'underline' },
  advanced: { display: 'flex', flexDirection: 'column', gap: 6 },
  summary: { color: colors.textFaint, fontSize: 10, cursor: 'pointer', marginBottom: 6 },
  actions: { display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 8 },
  note: { flexGrow: 1, minWidth: 0, color: colors.textMuted, fontSize: 10, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
});
