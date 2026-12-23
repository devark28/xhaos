// One card as the canvas draws it (both canvases use it, so they look the same):
// the kind's icon and name, the card's id, its type's icon and name, what it does
// in a line or two, and a few badges. Kind and type are told apart by the icons
// and the words, not by colour; the accent marks the selected card, red a problem.
import * as stylex from '@stylexjs/stylex';
import { colors, fonts } from './theme/tokens.stylex.ts';
import { WfIcon, statusWord } from './WorkflowBits.tsx';
import { NODE_H } from '../workflows/graph.ts';
import { badgesOf, kindLabel, summaryOf, typeLabel, type Card } from '../workflows/model.ts';
import type { StepStatus } from '../workflows/fixtures.ts';

export type CardState = { status: StepStatus; visits: number };

export function CardFace({ card, selected, problems, state, onPick }: { card: Card; selected: boolean; problems: number; state?: CardState; onPick(id: string): void }) {
  const summary = summaryOf(card);
  const badges = badgesOf(card);
  const compact = card.kind === 'event';
  return (
    <button type="button" data-card={card.id} data-kind={card.kind} data-card-status={state?.status} aria-pressed={selected} onClick={() => onPick(card.id)}
      style={{ height: NODE_H[card.kind] }}
      {...stylex.props(c.card, compact && c.compact, selected && c.on, problems ? c.bad : undefined, state && c.run, state && c[state.status])}>
      <span {...stylex.props(c.top)}>
        <WfIcon kind={card.kind} size={12} />
        <span {...stylex.props(c.kind)}>{kindLabel[card.kind]}</span>
        <span {...stylex.props(c.id)}>{card.id}</span>
        {state && <span data-card-visits {...stylex.props(c.visit)}>{statusWord[state.status]}{state.visits > 1 ? ` ×${state.visits}` : ''}</span>}
        {problems ? <span title={`${problems} problem${problems > 1 ? 's' : ''}`} {...stylex.props(c.bang)}>!</span> : null}
      </span>
      <span {...stylex.props(c.title)}><WfIcon kind={card.kind} type={card.kind === 'trigger' ? undefined : card.type} size={14} /><span {...stylex.props(c.titleText)}>{typeLabel(card)}</span></span>
      {summary && <span {...stylex.props(c.summary, compact && c.one)}>{summary}</span>}
      {badges.length > 0 && !compact && <span {...stylex.props(c.badges)}>{badges.map(b => <span key={b} {...stylex.props(c.badge)}>{b}</span>)}</span>}
    </button>
  );
}

const c = stylex.create({
  card: {
    display: 'flex', flexDirection: 'column', gap: 3, alignItems: 'flex-start', textAlign: 'left', width: '100%', boxSizing: 'border-box', overflow: 'hidden',
    paddingBlock: 8, paddingInline: 10, borderRadius: 3, borderWidth: 1, borderStyle: 'solid', borderColor: { default: colors.line, ':hover': colors.lineStrong },
    backgroundColor: colors.card, color: colors.text, cursor: 'pointer', fontFamily: 'inherit', fontSize: 11,
  },
  compact: { backgroundColor: colors.sunken, borderStyle: 'dashed' },
  on: { borderColor: colors.brand, backgroundColor: colors.raised, boxShadow: `0 0 0 1px ${colors.brand}` },
  bad: { borderColor: colors.danger },
  run: { cursor: 'default' },
  top: { display: 'flex', alignItems: 'center', gap: 5, width: '100%', minWidth: 0, color: colors.textFaint },
  kind: { fontSize: 9, textTransform: 'uppercase', letterSpacing: '0.07em', fontWeight: 600, flexShrink: 0 },
  id: { fontFamily: fonts.mono, fontSize: 10, color: colors.textFaint, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis', minWidth: 0 },
  visit: { marginLeft: 'auto', fontSize: 9, color: colors.textMuted, flexShrink: 0 },
  bang: { marginLeft: 'auto', color: colors.danger, fontWeight: 700 },
  title: { display: 'flex', alignItems: 'center', gap: 6, minWidth: 0, width: '100%', color: colors.textStrong, fontSize: 12, lineHeight: 1.3 },
  titleText: { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0 },
  summary: { color: colors.textDim, fontSize: 10, lineHeight: 1.4, overflowWrap: 'anywhere', display: '-webkit-box', WebkitLineClamp: 2, WebkitBoxOrient: 'vertical', overflow: 'hidden' },
  one: { WebkitLineClamp: 1 },
  badges: { display: 'flex', gap: 4, marginTop: 'auto', overflow: 'hidden', maxWidth: '100%' },
  badge: { fontSize: 9, color: colors.textMuted, backgroundColor: colors.chip, borderRadius: 2, paddingInline: 5, paddingBlock: 1, whiteSpace: 'nowrap' },
  // Run states on the canvas: a failure is red and what is live takes the accent; the rest is dimmed or plain.
  running: { borderColor: colors.brand },
  waiting: { borderColor: colors.brand, borderStyle: 'dashed' },
  done: {},
  failed: { borderColor: colors.danger },
  skipped: { opacity: 0.5 },
  pending: { opacity: 0.45 },
});
