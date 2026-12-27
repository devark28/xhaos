// The Workflows catalog: every event type and action type a workflow may use,
// with its parameters and what it hands to later actions. The JSON Schema
// (schema.ts, docs/workflows.schema.json), the validator (model.ts), the
// inspector on the canvas and docs/workflows-design.md all read this one
// table. The Go copy (app/workflow/catalog.go) runs; a test compares the two
// through the schema.
//
// The event kinds are the real ones from app/hook/event.go, plus the ones
// the engine adds (manual.run, webhook.received, custom.<name>, workflow.run_finished).

export type PartKind = 'event' | 'action';
export type ParamType = 'string' | 'text' | 'number' | 'boolean' | 'duration' | 'model' | 'enum' | 'expr' | 'object' | 'map' | 'json' | 'refs';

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
  // event: what `event.<name>` holds; action: what `actions.<id>.<name>` holds.
  fields: Field[];
  // actions that change something outside Xhaos need the owner's word:
  // 'saved' = the exact text is approved when the workflow is enabled;
  // 'ask' = each run waits for the owner (Questions).
  approval?: 'saved' | 'ask';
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
// The first line of a value, cut at a word and never inside a ${…} of a template, with … when cut.
export function first(v: unknown, n = 44): string {
  const line = String(v ?? '').split('\n')[0].trim();
  if (line.length <= n) return line;
  const holes: [number, number][] = [];
  for (const m of line.matchAll(/\$\{[^}]*\}?/g)) holes.push([m.index!, m.index! + m[0].length]);
  let cut = n;
  const hole = holes.find(([a, b]) => a < cut && cut < b);
  if (hole) cut = hole[0] < n / 2 ? hole[1] : hole[0]; // keep a ${…} that starts early whole, else stop before it
  else {
    const sp = line.lastIndexOf(' ', cut);
    if (sp > n / 2) cut = sp;
  }
  const head = line.slice(0, cut).trimEnd().replace(/[,;:(\-–]+$/, '').trimEnd();
  return head ? `${head}…` : `${line.slice(0, n)}…`;
}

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
  { type: 'agent.idle', kind: 'event', label: 'An agent has rested', group: 'Agents', help: 'It has been completed, paused or idle for the given time (a timer; survives restarts).', params: [...agentParams, p('idle_for', 'duration', 'How long it has rested. A timer; survives restarts.', { required: true })], fields: agentFields, summary: p0 => `rested ${p0.idle_for ?? '?'}` },
  { type: 'worktree.created', kind: 'event', label: 'An agent makes a worktree', group: 'Agents', help: 'An agent’s command created a git worktree.', params: agentParams, fields: [...agentFields, f('path', 'the new worktree'), f('repo', 'the project’s folder')] },
  { type: 'provider.limit_warning', kind: 'event', label: 'A provider limit is close', group: 'Providers', help: 'A window passed the warning share.', params: providerParams, fields: [...providerFields, f('utilization', 'how much of the window is used')] },
  { type: 'provider.limit_reached', kind: 'event', label: 'A provider limit is reached', group: 'Providers', help: 'A call was refused for a used-up limit or an empty balance. Once per block.', params: providerParams, fields: providerFields, summary: p0 => (has(p0.provider) ? String(p0.provider) : 'any provider') },
  { type: 'provider.limit_reset', kind: 'event', label: 'A provider limit resets', group: 'Providers', help: 'A window’s reset time came (a timer; also fires after a restart).', params: providerParams, fields: providerFields, summary: p0 => (has(p0.provider) ? String(p0.provider) : 'any provider') },
  { type: 'memory.saved', kind: 'event', label: 'An agent saves a note', group: 'Memories', help: 'An agent saved a private note.', params: [], fields: [f('id', 'the note'), f('source', 'the agent')] },
  { type: 'manual.run', kind: 'event', label: 'You press Run', group: 'Outside', help: 'The Run button of this workflow: it starts a run by hand, for this workflow only. Nothing else hears it. The box beside the button is event.data.', params: [], fields: [f('by', 'who pressed it: owner'), f('data', 'the JSON in the box beside the button (empty: {})'), f('workflow', 'the workflow whose Run button it was')], summary: () => 'when you press Run' },
  { type: 'webhook.received', kind: 'event', label: 'A webhook arrives', group: 'Outside', help: 'An outside program (CI, a deploy tool) POSTs JSON to this workflow’s inbox link. The body is event.body.', params: [p('name', 'string', 'The inbox’s name, shown in its link.', { required: true })], fields: [f('body', 'the JSON that was posted'), f('workflow', 'the workflow whose inbox link took it')], summary: p0 => `inbox ${p0.name ?? '?'}` },
  { type: 'workflow.run_finished', kind: 'event', label: 'A workflow run finishes', group: 'Workflows', help: 'Another workflow’s run ended. It counts as one level of depth.', params: [p('workflow', 'string', 'Only this workflow.'), p('status', 'enum', 'Only this ending.', { options: ['succeeded', 'failed', 'stopped'] })], fields: [f('workflow', 'its id'), f('run', 'the run'), f('status', 'how it ended')] },
  { type: CUSTOM_TYPE, kind: 'event', label: 'A custom event', group: 'Outside',
    help: 'An event you name, custom.<name> (lowercase letters, digits and _, at most 40 characters), fired by the event_emit tool or its HTTP endpoint: an agent, a script or you. Its payload is free JSON (at most 16 KB), read as event.data.…',
    params: [p('project', 'string', 'Only events emitted for this project (a name). Empty: every project.')],
    fields: [f('name', 'the event’s name, without custom.'), f('data', 'the JSON payload that was emitted'), f('emitted_by', 'who fired it: agent, mcp, http, owner or workflow'), f('emitter', 'who exactly: emitter.agent (its number), emitter.token (an MCP token’s name), or emitter.workflow and emitter.run'), f('project', 'the project it was emitted for, if any')],
    summary: p0 => (has(p0.project) ? `in ${p0.project}` : 'in every project') },
];

const agentSelector = p('agents', 'object', 'Which agents: a selector (provider, status, project) or a list of ids.', { required: true });

// A wait's `with:` has its own fields, then the settings of every event kind it
// may wait for (the first help text of a name wins). The Go catalog builds the same list.
function waitParams(): Param[] {
  const out: Param[] = [
    p('event', 'string', 'The event kind to wait for.'),
    p('delay', 'duration', 'A pure time wait: how long.'),
    p('where', 'expr', 'A condition; incoming.… is the event being tested.'),
    p('timeout', 'duration', 'Required with event: how long to wait before on_timeout applies.'),
    p('until', 'object', 'count: N waits for N matching events (a join).'),
    p('on_timeout', 'enum', 'fail (default) or continue.', { options: ['fail', 'continue'] }),
  ];
  const seen = new Set(out.map(x => x.name));
  for (const t of eventTypes) for (const x of t.params) if (!seen.has(x.name)) { seen.add(x.name); out.push({ ...x, required: false }); }
  return out;
}

export const actionTypes: TypeInfo[] = [
  { type: 'agent.start', kind: 'action', label: 'Start an agent', group: 'Agents', help: 'A new, fresh agent: no history from the agent that caused the run. Each visit starts another one. With `result`, the agent must finish by calling submit_result, and the answer comes back as the completed event’s `result`.',
    params: [p('title', 'string', 'One line.'), p('task', 'text', 'What it is asked. A template.', { required: true }), p('model', 'model', 'provider/model, e.g. openai/gpt-6.', { required: true }), p('project', 'string', 'Where it works: any project, not only the one the run started in (a name). Empty: the project of the event that started the run.'), p('policy', 'object', 'access (ro, rw), review (manual, auto), commit (blocked, review, allowed). Never more than the owner approved when enabling.'), p('result', 'object', 'The shape of the answer it must submit: field → { enum | type }.')],
    fields: [f('agent', 'the new agent’s number')], summary: p0 => `${p0.model ?? '?'} · ${first(p0.title ?? p0.task, 36)}` },
  { type: 'agent.message', kind: 'action', label: 'Message an agent', group: 'Agents', help: 'Wakes the agent like a message from you, shown as coming from the workflow.',
    params: [p('to', 'expr', 'The agent’s number, e.g. ${event.agent.id}.', { required: true }), p('text', 'text', 'The message. A template.', { required: true })],
    fields: [f('delivered', 'true when it was sent')], summary: p0 => `to ${first(p0.to, 24)} · ${first(p0.text, 30)}` },
  { type: 'agent.terminate', kind: 'action', label: 'End an agent', group: 'Agents', help: 'Terminates the agent (and its subagents).', params: [p('agent', 'expr', 'The agent’s number.', { required: true })], fields: [f('ended', 'true when it ended')] },
  { type: 'model.switch', kind: 'action', label: 'Switch model', group: 'Agents', help: 'Moves agents to another provider and model, like the model menu. Every move is written to the moves ledger so it can be undone, even if this run is stopped.',
    params: [agentSelector, p('to', 'model', 'provider/model.', { required: true })], fields: [f('moved', 'the moves: a list of { agent, from }'), f('count', 'how many')], summary: p0 => `→ ${p0.to ?? '?'}` },
  { type: 'model.restore', kind: 'action', label: 'Move agents back', group: 'Agents', help: 'Moves agents back to where the moves ledger says they were, unless someone has since changed their model.',
    params: [p('moved', 'expr', 'The moves to undo, e.g. ${actions.move_agents_to_fallback.moved}.', { required: true })], fields: [f('restored', 'the agents that went back'), f('count', 'how many'), f('kept', 'agents left alone because their model had changed')], summary: p0 => `undo ${first(p0.moved, 30)}` },
  { type: 'run_command', kind: 'action', label: 'Run a command', group: 'Outside', approval: 'saved', help: 'Your own work in Xhaos’s sandbox: a script, a linter, a call to another tool. The exact text is approved when you enable the workflow, and again after any edit; it gets no secrets. Values reach it through `input`: JSON on stdin, and XHAOS_INPUT_<NAME> per field. A JSON object on stdout becomes `output`.',
    params: [p('run', 'text', 'The command, as fixed text: no ${…}. Approved word for word when the workflow is enabled.', { required: true }), p('in', 'string', 'Folder. Empty: the project of the event that started the run.'), p('access', 'enum', 'ro (default) or rw.', { options: ['ro', 'rw'] }), p('timeout', 'duration', 'Default 10m.'), p('input', 'map', 'Values for the command: one JSON object on stdin, and XHAOS_INPUT_<NAME> per top-level field.')],
    fields: [f('ok', 'true when it exited 0'), f('exit_code', 'the exit code'), f('output', 'the JSON object it printed, or else the last 4 KB of output')], summary: p0 => first(p0.run, 44) },
  { type: 'clean_caches', kind: 'action', label: 'Clean build caches', group: 'Outside', help: 'Removes git-ignored cache folders from the worktrees the event’s agent created (Settings → Build caches says which).', params: [], fields: [f('freed', 'bytes freed')], summary: () => 'the agent’s own worktrees' },
  { type: 'github.pull_request', kind: 'action', label: 'Open a pull request', group: 'Outside', approval: 'ask', help: 'Pushes the branch and opens a PR with a secret you named (its hosts must include github.com). Each run waits for your OK in Questions. There is no install or deploy action, by design.',
    params: [p('head', 'string', 'The branch.', { required: true }), p('base', 'string', 'Default main.'), p('title', 'string', 'The PR title.', { required: true }), p('body', 'text', 'The PR text. A template.'), p('secret', 'string', 'The name of a secret in Settings → Secrets.', { required: true })],
    fields: [f('url', 'the PR’s address'), f('number', 'its number')], summary: p0 => `${p0.head ?? '?'} → ${p0.base ?? 'main'}` },
  { type: 'owner.ask', kind: 'action', label: 'Ask the owner', group: 'Outside', help: 'Puts a question in Questions and waits for the answer.', params: [p('question', 'text', 'The question. A template.', { required: true }), p('options', 'object', 'A list of answers to pick from.')], fields: [f('answer', 'what you chose')] },
  { type: 'notify', kind: 'action', label: 'Notify me', group: 'Outside', help: 'A toast with a link, optionally a browser notification and a webhook POST (public addresses only).', params: [p('message', 'text', 'The text. A template.', { required: true }), p('link', 'expr', 'An agent number to link to.'), p('webhook', 'string', 'Also POST the message here.')], fields: [], summary: p0 => first(p0.message, 48) },
  { type: 'event.emit', kind: 'action', label: 'Emit an event', group: 'Outside', help: 'Emits custom.<name>, so other workflows can start on it. This is how one workflow forwards to another.',
    params: [p('name', 'string', 'custom.<name> to emit.', { required: true }), p('data', 'json', 'Free JSON, read as event.data by the workflows it starts.'), p('project', 'string', 'The project it is emitted in. Empty: the run\'s event\'s project.')],
    fields: [f('event_id', 'the event’s id'), f('runs', 'how many runs it started')], summary: p0 => first(p0.name, 40) },
  { type: 'wait', kind: 'action', label: 'Wait', group: 'Time', help: 'Holds the run until another event comes (`event`, with a `timeout`), or until a time has passed (`delay`). Whichever comes first resumes the run. Kept in the database: a restart loses nothing.',
    params: waitParams(), fields: [f('event', 'the event it matched, whole (empty when it timed out): event.result.verdict, …'), f('count', 'how many matched (with until)'), f('timed_out', 'true when the timeout came first (with on_timeout: continue)')],
    summary: p0 => (has(p0.delay) ? `${p0.delay}` : `${p0.event ?? '?'} · ≤ ${p0.timeout ?? '?'}`) },
];

export const allTypes = [...eventTypes, ...actionTypes];
export const typeInfo = (type: string): TypeInfo | undefined => allTypes.find(t => t.type === type);
export const eventInfo = (type: string) => eventTypes.find(t => t.type === (isCustom(type) ? CUSTOM_TYPE : type));
export const actionInfo = (type: string) => actionTypes.find(t => t.type === type);

// The fields every entry of `events:` has besides its type and the kind's own settings.
export const eventCommon: Param[] = [
  p('where', 'expr', 'A condition on the event, e.g. event.agent.origin != \'workflow\'.'),
  p('concurrency', 'object', 'key: one run per key; on_conflict: skip or queue.'),
];

// The fields every action has besides `with`.
export const actionCommon: Param[] = [
  p('after', 'refs', 'What must be done first: actions.<id>, or events.<id> (run only when that entry started the run). A list means all of them.'),
  p('join', 'enum', 'all (default) or any: with several `after`, wait for all or run on the first.', { options: ['all', 'any'] }),
  p('if', 'expr', 'Run only when this is true; otherwise it is skipped, and so is what depends only on it.'),
  p('on_error', 'enum', 'fail (default), continue or retry.', { options: ['fail', 'continue', 'retry'] }),
  p('retries', 'number', 'With on_error: retry. Default 2.'),
  p('timeout', 'duration', 'How long the step may take. Not on a wait: its timeout is in with.'),
  p('max_visits', 'number', 'How many times a loop may enter this action in one run. Default 1.'),
  p('approval', 'enum', 'ask or saved. Only where the type needs one.', { options: ['ask', 'saved'] }),
  p('then', 'refs', 'What runs next: actions.<id>, or a list (fan out). The same edge as an after on the other one.'),
];

// The names a workflow's `limits:` may set, with their defaults.
export const limitDefaults: Record<string, { value: string | number; help: string }> = {
  depth: { value: 3, help: 'How many workflow starts, messages and emits may lead to one another.' },
  agents: { value: 5, help: 'Agents one run may start.' },
  steps: { value: 50, help: 'Effector visits in one run, loops included.' },
  runtime: { value: '24h', help: 'How long one run may live.' },
  runs_per_hour: { value: 10, help: 'Runs one workflow may start in an hour.' },
  concurrent: { value: 3, help: 'Runs of one workflow active at once.' },
};

// The roots an expression may start from, and where each is valid.
// What is under `event.agent` and `event.git`, for suggestions (the agentFields' help says it in words).
export const eventSubFields: Record<string, string[]> = {
  agent: ['id', 'title', 'parent', 'project', 'provider', 'model', 'origin', 'workflow'],
  git: ['branch', 'worktree', 'head', 'changed_files'],
};
export const expressionRoots = ['event', 'incoming', 'actions', 'vars', 'run'];
export const functions = ['len', 'startsWith', 'contains', 'endsWith'];
export const runFields = ['id', 'started_by', 'visits', 'stopped_because', 'started_at'];

// An action id is verb + object. The checker warns about one word, and about an
// event entry that starts like an action (an event says what happened).
export const startingVerbs = ['start', 'send', 'message', 'terminate', 'switch', 'restore', 'clean', 'open', 'ask', 'notify', 'wait', 'emit', 'move'];
export const verbObject: Record<string, string> = {
  'agent.start': 'start_agent', 'agent.message': 'message_agent', 'agent.terminate': 'terminate_agent',
  'model.switch': 'switch_model', 'model.restore': 'restore_model', run_command: 'run_script',
  clean_caches: 'clean_caches', 'github.pull_request': 'open_pull_request', 'owner.ask': 'ask_owner',
  notify: 'notify_owner', wait: 'wait_for_event', 'event.emit': 'emit_event',
};

export const eventLabels = Object.fromEntries(allTypes.map(t => [t.type, t.label]));
