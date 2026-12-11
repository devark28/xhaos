// The Supervisor tab: a chat with the supervisor agent. A status strip on top,
// the conversation (replies as text, tool calls as compact expandable rows,
// approvals with Allow/Deny), and the composer's text box at the bottom.
// The header's 3-dots menu has the model, Approvals and the chats (state/supervisor.ts).
import { useEffect, useState, useRef, type MouseEvent } from 'react';
import * as stylex from '@stylexjs/stylex';
import { colors, fonts } from './theme/tokens.stylex.ts';
import { Button, StatusDot } from './kit.tsx';
import { Icon } from './Icon.tsx';
import { Transcript } from './Transcript.tsx';
import { ConfirmDialog } from './Confirm.tsx';
import { ComposerForm } from './Composer.tsx';
import { ApprovalItems, PolicyLabel, closeMenu } from './PolicyMenu.tsx';
import { useApp, workspaceOf } from './state/store.ts';
import { chooseChat, newChat, toggleHistory, askDeleteChat, deleteChat } from './state/supervisor.ts';
import { openAgents } from './state/location.ts';
import { chats, currentChat, lastWords, statusCounts } from '../supervisor.ts';
import { useNow } from './Danger.tsx';
import { call, connected } from './state/backend.ts';
import { toast, errorText } from './state/store.ts';
import type { Agent } from '../types.ts';

const dayOf = (iso?: string) => (iso ? new Date(iso).toLocaleDateString(undefined, { month: 'short', day: 'numeric' }) : '');

// The status strip: how many agents wait for you, run, and rest. Each count
// opens those agents' cards.
function StatusStrip() {
  const agents = useApp(s => workspaceOf(s).agents);
  const counts = statusCounts(agents);
  return (
    <div data-supervisor-status role="group" aria-label="Agents by state" {...stylex.props(st.strip)}>
      {counts.map(count => (
        <button key={count.key} type="button" data-status-count={count.key} disabled={!count.ids.length} title={count.ids.length ? `Show ${count.ids.map(id => '#' + id).join(', ')}` : undefined}
          onClick={() => openAgents(count.ids)} {...stylex.props(st.count, count.key === 'waiting' && count.ids.length > 0 && st.countWaiting)}>
          <StatusDot status={count.key === 'idle' ? 'idle' : count.key} size={6} />
          <b {...stylex.props(st.number)}>{count.ids.length}</b> {count.label}
        </button>
      ))}
    </div>
  );
}

function ChatMenu({ chat }: { chat: Agent | null }) {
  const backend = useApp(s => s.backendVersion !== null);
  const history = useApp(s => s.chatHistory);
  const done = (event: MouseEvent<HTMLElement>, then: () => void) => { closeMenu(event.currentTarget); then(); };
  return (
    <details data-agent-menu="supervisor" {...stylex.props(st.menu)}>
      <summary aria-label="Chat actions" title="Chat actions" {...stylex.props(st.dots)}>
        <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><circle cx="5" cy="12" r="1.7" /><circle cx="12" cy="12" r="1.7" /><circle cx="19" cy="12" r="1.7" /></svg>
      </summary>
      <div {...stylex.props(st.items)}>
        {chat && backend && <>
          <div role="separator" {...stylex.props(st.divider)} />
          <ApprovalItems agent={chat} close={closeMenu} />
        </>}
        <div role="separator" {...stylex.props(st.divider)} />
        <Button variant="menu" id="new-chat" onClick={event => done(event, newChat)} sx={st.item}>New chat</Button>
        <Button variant="menu" id="chat-history" onClick={event => done(event, toggleHistory)} sx={st.item}>{history ? 'Back to the chat' : 'Earlier chats'}</Button>
        {chat && <Button variant="menu" data-delete-chat={chat.id} onClick={event => done(event, () => askDeleteChat(chat.id))} sx={st.item}>Delete this chat…</Button>}
      </div>
    </details>
  );
}

function Header({ chat }: { chat: Agent | null }) {
  return (
    <div data-supervisor-header {...stylex.props(st.header)}>
      <span title={chat?.title} {...stylex.props(st.title)}>{chat ? chat.title : 'New chat'}</span>
      {chat && <span data-chat-model-label title="This chat's model" {...stylex.props(st.model)}>{chat.modelLabel || chat.model}</span>}
      {chat && <PolicyLabel agent={chat} />}
      <ChatMenu chat={chat} />
    </div>
  );
}

// Earlier chats, newest first: title, day and last words; click to open.
function HistoryList({ current }: { current: number | undefined }) {
  const agents = useApp(s => workspaceOf(s).agents);
  const list = chats(agents).filter(c => !c.archivedAt && c.status !== 'terminated');
  useNow(60_000);
  return (
    <div data-chat-history {...stylex.props(st.history)}>
      {!list.length && <p {...stylex.props(st.empty)}>No chats yet.</p>}
      {list.map(c => (
        <div key={c.id} data-chat-card={c.id} {...stylex.props(st.card, c.id === current && st.cardNow)}>
          <button type="button" data-open-chat={c.id} onClick={() => chooseChat(c.id)} {...stylex.props(st.cardOpen)}>
            <span {...stylex.props(st.cardTitle)}>{c.title}</span>
            <span {...stylex.props(st.cardMeta)}>{dayOf(c.createdAt)}{c.status === 'running' ? ' · working' : ''}</span>
            <span {...stylex.props(st.cardText)}>{lastWords(c) || 'No reply yet.'}</span>
          </button>
          <Button variant="icon" data-delete-chat={c.id} aria-label={`Delete chat ${c.title}`} title="Delete this chat" onClick={() => askDeleteChat(c.id)} sx={st.cardDelete}><Icon name="close" size={12} /></Button>
        </div>
      ))}
    </div>
  );
}

function Empty() {
  return (
    <div data-chat-empty {...stylex.props(st.intro)}>
      <Icon name="bot" size={22} />
      <p {...stylex.props(st.introText)}>Ask me about your agents. I can start them, message them, answer their questions within your approvals, and wait for what happens next.</p>
      <p {...stylex.props(st.hints)}>“What are the agents doing?” · “Start an agent: fix the login test” · “Answer the questions that are waiting”</p>
    </div>
  );
}

type Schedule = { id: number; cron: string; prompt: string; recurring: boolean; next_fire: string; last_fired: string };

function Schedules({ chat }: { chat: Agent }) {
  const ws = useApp(s => s.active);
  const [rows, setRows] = useState<Schedule[]>([]);
  const [error, setError] = useState('');
  useEffect(() => {
    let active = true;
    const refresh = async () => {
      if (!connected()) return;
      try {
        const list = await call<Schedule[]>('schedule', 'List', ws, chat.id);
        if (active) { setRows(list); setError(''); }
      } catch (err) { if (active) setError(errorText(err)); }
    };
    setRows([]);
    void refresh();
    const timer = setInterval(() => void refresh(), 5000);
    return () => { active = false; clearInterval(timer); };
  }, [ws, chat.id]);
  const remove = async (id: number) => {
    try { await call('schedule', 'Delete', ws, chat.id, id); setRows(current => current.filter(row => row.id !== id)); }
    catch (err) { toast(errorText(err)); }
  };
  return <details {...stylex.props(st.schedules)}>
    <summary>Schedules ({rows.length})</summary>
    {error && <p role="status">{error}</p>}
    {!rows.length && !error && <p>Ask the supervisor to schedule a check.</p>}
    {rows.map(row => <div key={row.id} {...stylex.props(st.schedule)}>
      <span title={`Cron: ${row.cron} · ${row.recurring ? 'Recurring' : 'Once'} · Last fired: ${row.last_fired.startsWith('0001') ? 'Never' : new Date(row.last_fired).toLocaleString()}`}>
        #{row.id} · {row.prompt}<br />Next: {new Date(row.next_fire).toLocaleString()}
      </span>
      <Button variant="icon" aria-label={`Delete schedule ${row.id}`} onClick={() => void remove(row.id)}><Icon name="close" size={12} /></Button>
    </div>)}
  </details>;
}

export function SupervisorChat() {
  const agents = useApp(s => workspaceOf(s).agents);
  const chosen = useApp(s => s.chatId), fresh = useApp(s => s.chatFresh), history = useApp(s => s.chatHistory);
  const asking = useApp(s => s.chatDelete);
  const chat = currentChat(agents, chosen, fresh);
  const doomed = asking === null ? undefined : agents.find(a => a.id === asking);
  const scroller = useRef<HTMLDivElement>(null);
  return (
    <section id="supervisor-chat" aria-label="Supervisor chat" {...stylex.props(st.root)}>
      <Header chat={chat} />
      <StatusStrip />
      {chat && <Schedules key={`${chat.id}`} chat={chat} />}
      <div ref={scroller} {...stylex.props(st.body)}>
        {history ? <HistoryList current={chat?.id} /> : chat ? <Transcript agent={chat} fill /> : <Empty />}
      </div>
      <div data-chat-composer {...stylex.props(st.composer)}><ComposerForm /></div>
      <ConfirmDialog open={doomed !== undefined} title="Delete this chat?" text={`“${doomed?.title ?? ''}” leaves your list. The agents it started keep running.`} action="Delete" focusCancel
        onConfirm={() => void deleteChat()} onCancel={() => askDeleteChat(null)} />
    </section>
  );
}

const st = stylex.create({
  schedules: { paddingInline: 12, paddingBlock: 6, fontSize: 11, color: colors.textMuted, maxHeight: 180, overflowY: 'auto', flexShrink: 0 },
  schedule: { display: 'flex', justifyContent: 'space-between', gap: 8, paddingBlock: 6 },
  root: { flexGrow: 1, minHeight: 0, display: 'flex', flexDirection: 'column' },
  header: { display: 'flex', alignItems: 'center', gap: 8, minHeight: 38, flexShrink: 0, paddingInline: 12, backgroundColor: colors.panelHead },
  title: { minWidth: 0, flexGrow: 1, flexShrink: 1, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontSize: 12, fontWeight: 500 },
  model: { flexShrink: 1, minWidth: 0, maxWidth: '35%', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontSize: 10, color: colors.textFaint },
  strip: { display: 'flex', flexWrap: 'wrap', gap: 4, flexShrink: 0, paddingBlock: 6, paddingInline: 10, borderBottomWidth: 1, borderBottomStyle: 'solid', borderBottomColor: colors.lineFaint },
  count: { display: 'inline-flex', alignItems: 'center', gap: 5, paddingBlock: 3, paddingInline: 7, borderWidth: 0, borderRadius: 3, backgroundColor: { default: 'transparent', ':hover:not(:disabled)': colors.hover }, color: colors.textMuted, fontFamily: 'inherit', fontSize: 10, cursor: { default: 'pointer', ':disabled': 'default' }, opacity: { default: 1, ':disabled': 0.55 } },
  countWaiting: { color: colors.brand },
  number: { fontWeight: 500, color: colors.text },
  body: { flexGrow: 1, minHeight: 0, display: 'flex', flexDirection: 'column' },
  composer: { flexShrink: 0, borderTopWidth: 1, borderTopStyle: 'solid', borderTopColor: colors.lineFaint, paddingInline: 4 },
  menu: { position: 'relative', flexShrink: 0 },
  dots: { display: 'flex', alignItems: 'center', justifyContent: 'center', width: 30, height: 30, cursor: 'pointer', listStyle: 'none', borderRadius: 3, color: { default: colors.textDim, ':hover': colors.text }, backgroundColor: { default: null, ':hover': colors.hover } },
  items: { position: 'absolute', right: 0, top: 'calc(100% + 3px)', minWidth: 200, width: 'max-content', maxWidth: 'min(300px, calc(100vw - 32px))', maxHeight: '70dvh', overflowY: 'auto', padding: 4, backgroundColor: colors.selected, borderRadius: 4, boxShadow: `0 6px 20px ${colors.shadow}`, zIndex: 40, fontSize: 11 },
  heading: { display: 'block', paddingBlock: 4, paddingInline: 8, fontSize: 9, color: colors.textFaint },
  item: { display: 'flex', alignItems: 'center', gap: 8, width: '100%', textAlign: 'left', paddingBlock: 6, paddingInline: 8, fontSize: 11 },
  none: { display: 'block', paddingBlock: 4, paddingInline: 8, color: colors.textFaint },
  radio: { width: 8, height: 8, borderRadius: '50%', borderWidth: 1, borderStyle: 'solid', borderColor: colors.lineBright, flexShrink: 0 },
  radioOn: { backgroundColor: colors.brand, borderColor: colors.brand },
  divider: { height: 1, marginBlock: 4, marginInline: 6, backgroundColor: colors.line },
  history: { flexGrow: 1, minHeight: 0, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: 6, padding: 10 },
  empty: { color: colors.textFaint, margin: 0, fontSize: 11 },
  card: { position: 'relative', display: 'flex', alignItems: 'flex-start', borderWidth: 1, borderStyle: 'solid', borderColor: colors.line, borderRadius: 4, backgroundColor: colors.card },
  cardNow: { borderColor: colors.brandLine },
  cardOpen: { flexGrow: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: 2, textAlign: 'left', padding: 9, borderWidth: 0, backgroundColor: 'transparent', color: 'inherit', fontFamily: 'inherit', cursor: 'pointer' },
  cardTitle: { fontSize: 11, color: colors.text, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
  cardMeta: { fontSize: 9, color: colors.textFaint },
  cardText: { fontSize: 10, color: colors.textDim, overflow: 'hidden', textOverflow: 'ellipsis', display: '-webkit-box', WebkitLineClamp: 2, WebkitBoxOrient: 'vertical' },
  cardDelete: { margin: 4, width: 24, height: 24, padding: 0, color: colors.textFaint },
  intro: { display: 'flex', flexDirection: 'column', alignItems: 'center', gap: 8, margin: 'auto', padding: 20, textAlign: 'center', color: colors.textDim, fontFamily: fonts.sans },
  introText: { margin: 0, fontSize: 12, lineHeight: 1.6, maxWidth: 320, color: colors.textMuted },
  hints: { margin: 0, fontSize: 10, lineHeight: 1.7, maxWidth: 320, color: colors.textFaint },
});
