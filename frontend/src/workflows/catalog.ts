// The Workflows catalog: every event type and action type a workflow may use,
// with its parameters and what it hands to later steps. The JSON Schema
// (schema.ts, docs/workflows.schema.json), the validator (model.ts), the card
// inspector and docs/workflows-design.md all read this one table.
//
// PROTOTYPE: nothing here runs. The event kinds are the real ones from
// app/hook/event.go, plus a few new ones marked isNew.

export type CardKind = 'event' | 'when' | 'action';
export type ParamType = 'string' | 'text' | 'number' | 'boolean' | 'duration' | 'model' | 'enum' | 'expr' | 'object';

export interface Param {
  name: string;
  type: ParamType;
  help: string;
  required?: boolean;
  options?: string[]; // enum
}
export interface Field { name: string; help: string }

export interface TypeInfo {
  type: string;
  kind: 'event' | 'action';
  label: string;
  group: string;
  help: string;
  params: Param[];
  // event: what `event.<name>` holds; action: what `steps.<id>.<name>` holds.
  fields: Field[];
  // actions that change something outside Xhaos need the owner's word:
  // 'saved' = the exact text is approved when the workflow is enabled (like a
  // command hook); 'ask' = each run waits for the owner (Questions).
  approval?: 'saved' | 'ask';
  isNew?: boolean; // not an existing hook event/action
  summary?(params: Record<string, unknown>): string;
}

const p = (name: string, type: ParamType, help: string, extra: Partial<Param> = {}): Param => ({ name, type, help, ...extra });
const f = (name: string, help: string): Field => ({ name, help });

const agentFields = [
  f('agent', 'the agent: id, title, parent, project, provider, model, origin (owner, supervisor, mcp or workflow) and workflow (the run that started it)'),
  f('git', 'what its worktree holds: branch, worktree, head, changed_files'),
  f('result', 'what it submitted with submit_result, if it did'),
];
const agentParams = [p('project', 'string', 'Only agents in this project (a name). Empty: every project.')];
const providerFields = [f('provider', 'the provider id'), f('window', 'the limit window, e.g. 5h or weekly'), f('resets_at', 'when it resets')];
const providerParams = [p('provider', 'string', 'Only this provider. Empty: any.'), p('window', 'string', 'Only this limit window. Empty: any.')];
const has = (v: unknown) => typeof v === 'string' && v.trim() !== '';
const first = (v: unknown, n = 44) => String(v ?? '').split('\n')[0].trim().slice(0, n);

// `custom.<name>` is one catalog entry for every name: the name is the user's.
export const CUSTOM_TYPE = 'custom.<name>';
export const CUSTOM_NAME = /^custom\.[a-z][a-z0-9_]{0,39}$/;
export const isCustom = (type: string) => CUSTOM_NAME.test(type);

export const eventTypes: TypeInfo[] = [
  { type: 'agent.created', kind: 'event', label: 'An agent is created', group: 'Agents', help: 'A new agent or subagent exists.', params: agentParams, fields: agentFields },
  { type: 'agent.started', kind: 'event', label: 'An agent starts a turn', group: 'Agents', help: 'A turn began: the agent went from not running to running.', params: agentParams, fields: agentFields },
  { type: 'agent.turn_ended', kind: 'event', label: 'An agent’s turn ends', group: 'Agents', help: 'A turn ended, whatever the outcome.', params: [...agentParams, p('outcome', 'enum', 'Only this outcome.', { options: ['complete', 'attention', 'paused', 'idle'] })], fields: [...agentFields, f('outcome', 'complete, attention, paused or idle')] },
  { type: 'agent.completed', kind: 'event', label: 'An agent completes a turn', group: 'Agents', help: 'A turn ended with the agent’s answer.', params: agentParams, fields: agentFields, summary: p0 => (has(p0.project) ? `in ${p0.project}` : 'in every project') },
  { type: 'agent.waiting', kind: 'event', label: 'An agent needs you', group: 'Agents', help: 'It waits for an approval, a question or an error.', params: agentParams, fields: agentFields },
  { type: 'agent.terminated', kind: 'event', label: 'An agent is terminated', group: 'Agents', help: 'You ended it for good.', params: agentParams, fields: agentFields, summary: p0 => (has(p0.project) ? `in ${p0.project}` : 'in every project') },
  { type: 'agent.idle', kind: 'event', label: 'An agent has rested', group: 'Agents', help: 'It has been completed, paused or idle for the given time (a timer; survives restarts).', params: [...agentParams, p('after', 'duration', 'How long it rests first, e.g. 24h.', { required: true })], fields: agentFields, summary: p0 => `rested ${p0.after ?? '?'}` },
  { type: 'worktree.created', kind: 'event', label: 'An agent makes a worktree', group: 'Agents', help: 'An agent’s command created a git worktree.', params: agentParams, fields: [...agentFields, f('path', 'the new worktree'), f('repo', 'the project’s folder')] },
  { type: 'provider.limit_warning', kind: 'event', label: 'A provider limit is close', group: 'Providers', help: 'A window passed the warning share.', params: providerParams, fields: [...providerFields, f('utilization', 'how much of the window is used')] },
  { type: 'provider.limit_reached', kind: 'event', label: 'A provider limit is reached', group: 'Providers', help: 'A call was refused for a used-up limit or an empty balance. Once per block.', params: providerParams, fields: providerFields, summary: p0 => (has(p0.provider) ? String(p0.provider) : 'any provider') },
  { type: 'provider.limit_reset', kind: 'event', label: 'A provider limit resets', group: 'Providers', help: 'A window’s reset time came (a timer; also fires after a restart).', params: providerParams, fields: providerFields, summary: p0 => (has(p0.provider) ? String(p0.provider) : 'any provider') },
  { type: 'memory.saved', kind: 'event', label: 'An agent saves a note', group: 'Memories', help: 'An agent saved a private note.', params: [], fields: [f('id', 'the note'), f('source', 'the agent')] },
  { type: 'time.elapsed', kind: 'event', label: 'Some time passes', group: 'Time', help: 'The given time after the when card began to wait (or after the run started, as the first when card of a schedule). A timer row in the database: it survives restarts.', params: [p('after', 'duration', 'How long, e.g. 30m.', { required: true })], fields: [f('at', 'when it fired')], isNew: true, summary: p0 => `after ${p0.after ?? '?'}` },
  { type: 'webhook.received', kind: 'event', label: 'A webhook arrives', group: 'Outside', help: 'An outside program (CI, a deploy tool) POSTs JSON to this workflow’s inbox link. The body is event.body.', params: [p('name', 'string', 'The inbox’s name, shown in its link.', { required: true })], fields: [f('body', 'the JSON that was posted')], isNew: true, summary: p0 => `inbox ${p0.name ?? '?'}` },
  { type: CUSTOM_TYPE, kind: 'event', label: 'A custom event', group: 'Outside', isNew: true,
    help: 'An event you name, custom.<name> (lowercase letters, digits and _, at most 40 characters), fired by the event_emit tool or its HTTP endpoint: an agent, a script or you. Its payload is free JSON (at most 16 KB), read as event.data.…',
    params: [p('project', 'string', 'Only events emitted for this project (a name). Empty: every project.')],
    fields: [f('name', 'the event’s name, without custom.'), f('data', 'the JSON payload that was emitted'), f('emitted_by', 'who fired it: agent (with its id), mcp, http or owner'), f('project', 'the project it was emitted for, if any')],
    summary: p0 => (has(p0.project) ? `in ${p0.project}` : 'in every project') },
  { type: 'workflow.run_finished', kind: 'event', label: 'A workflow run finishes', group: 'Workflows', help: 'Another workflow’s run ended. It counts as one level of depth.', params: [p('workflow', 'string', 'Only this workflow.'), p('status', 'enum', 'Only this ending.', { options: ['succeeded', 'failed', 'stopped'] })], fields: [f('workflow', 'its id'), f('run', 'the run'), f('status', 'how it ended')], isNew: true },
];

const agentSelector = p('agents', 'object', 'Which agents: a selector (provider, status, project) or a list of ids.', { required: true });

export const actionTypes: TypeInfo[] = [
  { type: 'agent.start', kind: 'action', label: 'Start an agent', group: 'Agents', help: 'A new, fresh agent: no history from the agent that caused the run. Each visit starts another one. With `result`, the agent must finish by calling submit_result, and the answer comes back as the completed event’s `result`.',
    params: [p('title', 'string', 'One line.'), p('task', 'text', 'What it is asked. A template.', { required: true }), p('model', 'model', 'provider/model, e.g. openai/gpt-6.', { required: true }), p('project', 'string', 'Where it works: any project, not only the one the run started in (a name). Empty: the project of the event that started the run.'), p('policy', 'object', 'access (ro, rw), review (manual, auto), commit (blocked, review, allowed). Never more than the owner approved when enabling.'), p('result', 'object', 'The shape of the answer it must submit: field → { enum | type }.')],
    fields: [f('agent', 'the new agent’s number')], summary: p0 => `${p0.model ?? '?'} · ${first(p0.title ?? p0.task, 36)}` },
  { type: 'agent.message', kind: 'action', label: 'Message an agent', group: 'Agents', help: 'Wakes the agent like a message from you, shown as coming from the workflow.',
    params: [p('to', 'expr', 'The agent’s number, e.g. ${start.agent.id}.', { required: true }), p('text', 'text', 'The message. A template.', { required: true })],
    fields: [f('delivered', 'true when it was sent')], summary: p0 => `to ${first(p0.to, 24)} · ${first(p0.text, 30)}` },
  { type: 'agent.terminate', kind: 'action', label: 'End an agent', group: 'Agents', help: 'Terminates the agent (and its subagents).', params: [p('agent', 'expr', 'The agent’s number.', { required: true })], fields: [f('ended', 'true when it ended')] },
  { type: 'model.switch', kind: 'action', label: 'Switch model', group: 'Agents', help: 'Moves agents to another provider and model, like the model menu. Every move is written to the moves ledger so it can be undone, even if this run is stopped.',
    params: [agentSelector, p('to', 'model', 'provider/model.', { required: true })], fields: [f('moved', 'the moves: a list of { agent, from }'), f('count', 'how many')], summary: p0 => `→ ${p0.to ?? '?'}` },
  { type: 'model.restore', kind: 'action', label: 'Move agents back', group: 'Agents', help: 'Moves agents back to where the moves ledger says they were, unless someone has since changed their model.',
    params: [p('moved', 'expr', 'The moves to undo, e.g. ${steps.failover.moved}.', { required: true })], fields: [f('restored', 'the agents that went back'), f('count', 'how many'), f('kept', 'agents left alone because their model had changed')], summary: p0 => `undo ${first(p0.moved, 30)}` },
  { type: 'command', kind: 'action', label: 'Run a command', group: 'Outside', approval: 'saved', help: 'A shell command in Xhaos’s sandbox. The exact text is approved when you enable the workflow, and again after any edit; it gets no secrets.',
    params: [p('run', 'text', 'The script. $XHAOS_RUN, $XHAOS_STEP and the event’s variables are set, as for a command hook.', { required: true }), p('in', 'string', 'Folder. Empty: the project of the event that started the run.'), p('access', 'enum', 'ro (default) or rw.', { options: ['ro', 'rw'] }), p('timeout', 'duration', 'Default 10m.')],
    fields: [f('ok', 'true when it exited 0'), f('exit_code', 'the exit code'), f('output', 'the last 4 KB of output')], summary: p0 => first(p0.run, 44) },
  { type: 'clean_caches', kind: 'action', label: 'Clean build caches', group: 'Outside', help: 'Removes git-ignored cache folders from the worktrees the event’s agent created (Settings → Build caches says which).', params: [], fields: [f('freed', 'bytes freed')], summary: () => 'the agent’s own worktrees' },
  { type: 'github.pull_request', kind: 'action', label: 'Open a pull request', group: 'Outside', approval: 'ask', help: 'Pushes the branch and opens a PR with a secret you named (its hosts must include github.com). Each run waits for your OK in Questions. There is no install or deploy action, by design.',
    params: [p('head', 'string', 'The branch.', { required: true }), p('base', 'string', 'Default main.'), p('title', 'string', 'The PR title.', { required: true }), p('body', 'text', 'The PR text. A template.'), p('secret', 'string', 'The name of a secret in Settings → Secrets.', { required: true })],
    fields: [f('url', 'the PR’s address'), f('number', 'its number')], isNew: true, summary: p0 => `${p0.head ?? '?'} → ${p0.base ?? 'main'}` },
  { type: 'owner.ask', kind: 'action', label: 'Ask the owner', group: 'Outside', help: 'Puts a question in Questions and waits for the answer.', params: [p('question', 'text', 'The question. A template.', { required: true }), p('options', 'object', 'A list of answers to pick from.')], fields: [f('answer', 'what you chose')], isNew: true },
  { type: 'notify', kind: 'action', label: 'Notify me', group: 'Outside', help: 'A toast with a link, optionally a browser notification and a webhook POST (public addresses only).', params: [p('message', 'text', 'The text. A template.', { required: true }), p('link', 'expr', 'An agent number to link to.'), p('webhook', 'string', 'Also POST the message here.')], fields: [], summary: p0 => first(p0.message, 48) },
];

export const allTypes = [...eventTypes, ...actionTypes];
export const typeInfo = (type: string): TypeInfo | undefined => allTypes.find(t => t.type === type);
export const eventInfo = (type: string) => eventTypes.find(t => t.type === (isCustom(type) ? CUSTOM_TYPE : type));
export const actionInfo = (type: string) => actionTypes.find(t => t.type === type);

// What a when card hands on: the event that matched.
export const whenFields: Field[] = [f('event', 'the event that matched (its payload)'), f('matched', 'how many events matched (with until.count)')];

// The fields of a when card (the same for every when card).
export const whenParams: Param[] = [
  p('event', 'string', 'The event card this waits for (an id from events:).', { required: true }),
  p('after', 'string', 'Without it the when card starts a run. With it, the run waits here once that card is done.'),
  p('where', 'expr', 'A condition on the event, e.g. event.agent.id == steps.review.agent.'),
  p('timeout', 'duration', 'How long a wait may last before it fails the run.'),
  p('on_timeout', 'enum', 'fail (default) or continue.', { options: ['fail', 'continue'] }),
  p('until', 'object', 'count: N waits for N matching events (a join).'),
  p('concurrency', 'object', 'key: one run per key; on_conflict: skip or queue.'),
];

// The fields every action card has besides `with`.
export const actionCommon: Param[] = [
  p('after', 'string', 'Which cards must be done first. A list means all of them (join).'),
  p('join', 'enum', 'all (default) or any: with several `after`, wait for all or run on the first.', { options: ['all', 'any'] }),
  p('if', 'expr', 'Run only when this is true; otherwise the card is skipped, and so is what depends only on it.'),
  p('on_error', 'enum', 'fail (default), continue or retry.', { options: ['fail', 'continue', 'retry'] }),
  p('retries', 'number', 'With on_error: retry. Default 2.'),
  p('timeout', 'duration', 'How long the step may take.'),
  p('max_visits', 'number', 'How many times a loop may enter this card in one run. Default 1.'),
  p('approval', 'enum', 'ask or saved. Only where the type needs one.', { options: ['ask', 'saved'] }),
];

// The names a workflow's `limits:` may set, with their defaults.
export const limitDefaults: Record<string, { value: string | number; help: string }> = {
  depth: { value: 3, help: 'How many workflow starts and messages may lead to one another (as for hooks).' },
  agents: { value: 5, help: 'Agents one run may start.' },
  steps: { value: 50, help: 'Card executions in one run, loops included.' },
  runtime: { value: '24h', help: 'How long one run may live.' },
  runs_per_hour: { value: 10, help: 'Runs one workflow may start in an hour.' },
  concurrent: { value: 3, help: 'Runs of one workflow active at once.' },
};

// The roots an expression may start from, and where each is valid.
export const expressionRoots = ['start', 'event', 'steps', 'vars', 'run'];
export const functions = ['len', 'startsWith', 'contains', 'endsWith'];
export const runFields = ['id', 'visits', 'stopped_because', 'started_at'];

export const eventLabels = Object.fromEntries(allTypes.map(t => [t.type, t.label]));
