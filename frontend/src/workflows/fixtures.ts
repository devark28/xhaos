// Fixtures for the Workflows prototype: the workflows of docs/workflows-design.md
// (the examples there are checked by a test, and these are the same texts), and
// runs with their step history. Nothing here is read from a server; the real
// engine stores the same shapes.

export const reviewLoop = `workflow: review-loop
name: Review loop
description: |-
  A finished agent is reviewed by a fresh agent on another model. Problems go
  back to the first agent; when the reviewer passes it, you are told.
vars:
  reviewer_model: openai/gpt-6
limits:
  agents: 6
  steps: 40
  runtime: 12h

events:
  agent_finished:
    type: agent.completed
    where: event.agent.origin != 'workflow'
    concurrency: { key: "\${event.agent.id}", on_conflict: skip }

actions:
  start_reviewer:
    type: agent.start
    after: [events.agent_finished, actions.wait_for_fix]
    join: any
    max_visits: 3
    with:
      title: "Review of #\${event.agent.id}"
      model: \${vars.reviewer_model}
      project: \${event.agent.project}
      policy: { access: ro, review: manual, commit: blocked }
      task: |
        Review the work of agent #\${event.agent.id} on branch \${event.git.branch}.
        Read the diff only; change nothing. Finish by submitting a verdict.
      result:
        verdict: { enum: [pass, problems] }
        problems: { type: text }
    then: actions.wait_for_review

  wait_for_review:
    type: wait
    with:
      event: agent.completed
      where: incoming.agent.id == actions.start_reviewer.agent
      timeout: 2h
    then: [actions.send_back_to_author, actions.notify_owner_passed]

  send_back_to_author:
    type: agent.message
    if: actions.wait_for_review.event.result.verdict == 'problems'
    with:
      to: \${event.agent.id}
      text: |
        The reviewer found problems. Fix them, then finish again:
        \${actions.wait_for_review.event.result.problems}
    then: actions.wait_for_fix

  wait_for_fix:
    type: wait
    with:
      event: agent.completed
      where: incoming.agent.id == event.agent.id
      timeout: 24h

  notify_owner_passed:
    type: notify
    if: actions.wait_for_review.event.result.verdict == 'pass'
    with:
      message: "#\${event.agent.id} passed review."
      link: \${event.agent.id}

  notify_owner_stopped:
    type: notify
    with:
      message: "Review of #\${event.agent.id} stopped: \${run.stopped_because}"
      link: \${event.agent.id}

on_fail: actions.notify_owner_stopped
`;

export const limitFailover = `workflow: limit-failover
name: Limit failover
description: |-
  When Claude’s limit is reached, move its agents to another provider. When the
  limit resets, move them back and tell you.
vars:
  fallback: openai/gpt-6
limits:
  runtime: 8d

events:
  limit_reached:
    type: provider.limit_reached
    provider: claude
    concurrency: { key: "\${event.provider}", on_conflict: skip }

actions:
  move_agents_to_fallback:
    type: model.switch
    with:
      agents: { provider: claude, status: [running, idle, attention] }
      to: \${vars.fallback}
    then: [actions.notify_owner_moved, actions.wait_for_reset]

  notify_owner_moved:
    type: notify
    if: actions.move_agents_to_fallback.count > 0
    with:
      message: "\${event.provider} limit reached: \${actions.move_agents_to_fallback.count} agents moved to \${vars.fallback}."

  wait_for_reset:
    type: wait
    with:
      event: provider.limit_reset
      where: incoming.provider == event.provider
      timeout: 8d
    then: actions.move_agents_back

  move_agents_back:
    type: model.restore
    with:
      moved: \${actions.move_agents_to_fallback.moved}
    then: actions.notify_owner_restored

  notify_owner_restored:
    type: notify
    with:
      message: "\${event.provider} is back: \${actions.move_agents_back.count} agents moved home, \${actions.move_agents_back.kept} left alone."

  notify_owner_stopped:
    type: notify
    with:
      message: "Failover stopped: \${run.stopped_because}. Agents may still be on \${vars.fallback}; the moves ledger can undo it."

on_fail: actions.notify_owner_stopped
`;

export const fixPipeline = `workflow: fix-pipeline
name: Fix pipeline
description: |-
  A fix agent finishes: build and test its branch; if that passes, open a pull
  request (after you say yes), wait for CI, and tell you. It never installs.
limits:
  runtime: 3h

events:
  fix_agent_finished:
    type: agent.completed
    where: startsWith(event.git.branch, 'fix/')
    concurrency: { key: "\${event.git.branch}", on_conflict: skip }

actions:
  run_tests:
    type: run_command
    on_error: continue
    with:
      in: \${event.git.worktree}
      run: go build ./... && go vet ./... && go test ./...
      timeout: 25m
    then: [actions.open_pr, actions.notify_owner_failed]

  open_pr:
    type: github.pull_request
    if: actions.run_tests.ok
    approval: ask
    with:
      head: \${event.git.branch}
      title: "Fix: \${event.agent.title}"
      body: "Opened by agent #\${event.agent.id}. Tests passed."
      secret: github-token
    then: actions.wait_for_ci

  wait_for_ci:
    type: wait
    with:
      event: webhook.received
      name: ci
      where: incoming.body.pr == actions.open_pr.number
      timeout: 30m
      on_timeout: continue
    then: actions.notify_owner_pr

  notify_owner_failed:
    type: notify
    if: "!actions.run_tests.ok"
    with:
      message: "Tests failed on \${event.git.branch}: no PR was opened."
      link: \${event.agent.id}

  notify_owner_pr:
    type: notify
    with:
      message: "PR \${actions.open_pr.url} is open. CI said: \${actions.wait_for_ci.event.body.status}."
      link: \${event.agent.id}
`;

export const hookClean = `workflow: clean-caches-of-resting-agents
name: Clean caches when an agent rests
description: Clean caches after a day.
events:
  agent_rested:
    type: agent.idle
    idle_for: 24h
    concurrency: { key: "\${event.agent.id}", on_conflict: skip }
actions:
  clean_agent_caches:
    type: clean_caches
`;

export const hookNotify = `workflow: notify-when-agent-finishes
name: Notify me when an agent finishes
events:
  agent_finished:
    type: agent.completed
    project: xhaos
    concurrency: { key: "\${event.agent.id}", on_conflict: queue }
actions:
  notify_owner:
    type: notify
    with:
      message: "\${event.agent.title} finished."
      link: \${event.agent.id}
`;

export const crossProject = `workflow: cross-review
name: Review app-a changes in app-b
events:
  app_a_agent_finished:
    type: agent.completed
    project: app-a
    where: event.agent.origin != 'workflow'
    concurrency: { key: "\${event.agent.id}", on_conflict: skip }
actions:
  start_reviewer_in_app_b:
    type: agent.start
    with:
      model: openai/gpt-6
      project: app-b
      task: "Review app-a’s change #\${event.agent.id}."
`;

export const announceFixReady = `workflow: announce-fix-ready
name: Announce a fix branch
events:
  fix_agent_finished:
    type: agent.completed
    where: startsWith(event.git.branch, 'fix/')
actions:
  emit_fix_ready:
    type: event.emit
    with:
      name: custom.fix_ready
      data: { branch: "\${event.git.branch}", agent: "\${event.agent.id}" }
`;

export const notifyFixReady = `workflow: notify-fix-ready
name: Tell me a fix is ready
events:
  fix_ready:
    type: custom.fix_ready
actions:
  notify_owner:
    type: notify
    with:
      message: "Fix ready on \${event.data.branch} (#\${event.data.agent})."
`;


export type StepStatus = 'done' | 'running' | 'waiting' | 'skipped' | 'failed' | 'pending';
export type RunStatus = 'running' | 'waiting' | 'succeeded' | 'failed' | 'stopped';
export interface StepRecord { action: string; visit: number; status: StepStatus; at: string; ms?: number; note: string; out?: Record<string, unknown> }
export interface Run {
  id: string;
  workflow: string;
  status: RunStatus;
  startedAt: string;
  endedAt?: string;
  cause: string; // the event that started it, in words
  where?: string; // the action it is at now (running or waiting)
  why?: string; // why it stopped, when it did not succeed
  agents: number[];
  steps: StepRecord[];
}
export interface WorkflowFixture { id: string; text: string; runs: Run[] }

const reviewRuns: Run[] = [
  {
    id: 'r-1042', workflow: 'review-loop', status: 'succeeded', startedAt: '2026-12-21T09:12:04Z', endedAt: '2026-12-21T10:41:37Z',
    cause: 'Agent #318 “Self-tuning route tolerances” completed', agents: [318, 331, 340],
    steps: [
      { action: 'agent_finished', visit: 1, status: 'done', at: '2026-12-21T09:12:04Z', ms: 40, note: 'Matched: origin is owner, not workflow. Concurrency key 318 is free.' },
      { action: 'start_reviewer', visit: 1, status: 'done', at: '2026-12-21T09:12:05Z', ms: 1900, note: 'Started #331 on openai/gpt-6 with no history from #318.', out: { agent: 331 } },
      { action: 'wait_for_review', visit: 1, status: 'done', at: '2026-12-21T09:41:50Z', ms: 1785000, note: 'Waited 29 min 45 s: #331 completed.', out: { verdict: 'problems' } },
      { action: 'send_back_to_author', visit: 1, status: 'done', at: '2026-12-21T09:41:51Z', ms: 220, note: 'Messaged #318 with 3 problems.', out: { delivered: true } },
      { action: 'notify_owner_passed', visit: 1, status: 'skipped', at: '2026-12-21T09:41:51Z', note: 'Skipped: verdict was “problems”, not “pass”.' },
      { action: 'wait_for_fix', visit: 1, status: 'done', at: '2026-12-21T10:03:20Z', ms: 1290000, note: 'Waited 21 min 29 s: #318 completed again.' },
      { action: 'start_reviewer', visit: 2, status: 'done', at: '2026-12-21T10:03:21Z', ms: 1500, note: 'Started #340 on openai/gpt-6. Visit 2 of 3.', out: { agent: 340 } },
      { action: 'wait_for_review', visit: 2, status: 'done', at: '2026-12-21T10:41:30Z', ms: 2289000, note: 'Waited 38 min 9 s: #340 completed.', out: { verdict: 'pass' } },
      { action: 'send_back_to_author', visit: 2, status: 'skipped', at: '2026-12-21T10:41:30Z', note: 'Skipped: verdict was “pass”.' },
      { action: 'notify_owner_passed', visit: 2, status: 'done', at: '2026-12-21T10:41:37Z', ms: 90, note: 'Notified you, linked to #318.' },
    ],
  },
  {
    id: 'r-1045', workflow: 'review-loop', status: 'waiting', startedAt: '2026-12-21T13:20:11Z',
    cause: 'Agent #352 “Calibration batch rw-19” completed', where: 'wait_for_review', agents: [352, 358],
    steps: [
      { action: 'agent_finished', visit: 1, status: 'done', at: '2026-12-21T13:20:11Z', ms: 38, note: 'Matched. Concurrency key 352 is free.' },
      { action: 'start_reviewer', visit: 1, status: 'done', at: '2026-12-21T13:20:12Z', ms: 2100, note: 'Started #358 on openai/gpt-6.', out: { agent: 358 } },
      { action: 'wait_for_review', visit: 1, status: 'waiting', at: '2026-12-21T13:20:14Z', note: 'Waiting for #358 to complete. Gives up at 15:20 (timeout 2h).' },
    ],
  },
  {
    id: 'r-1038', workflow: 'review-loop', status: 'failed', startedAt: '2026-12-20T16:02:44Z', endedAt: '2026-12-20T18:02:44Z',
    cause: 'Agent #296 “Upload throughput” completed', agents: [296, 301],
    why: 'wait_for_review timed out after 2h: agent #301 never completed (it is paused, waiting for you).',
    steps: [
      { action: 'agent_finished', visit: 1, status: 'done', at: '2026-12-20T16:02:44Z', ms: 41, note: 'Matched.' },
      { action: 'start_reviewer', visit: 1, status: 'done', at: '2026-12-20T16:02:46Z', ms: 1800, note: 'Started #301 on openai/gpt-6.', out: { agent: 301 } },
      { action: 'wait_for_review', visit: 1, status: 'failed', at: '2026-12-20T18:02:44Z', ms: 7200000, note: 'Timed out after 2h.' },
      { action: 'notify_owner_stopped', visit: 1, status: 'done', at: '2026-12-20T18:02:45Z', ms: 80, note: 'on_fail: notified you.' },
    ],
  },
];

const failoverRuns: Run[] = [
  {
    id: 'r-1040', workflow: 'limit-failover', status: 'waiting', startedAt: '2026-12-21T11:05:00Z',
    cause: 'claude: the 5h limit was reached', where: 'wait_for_reset', agents: [],
    steps: [
      { action: 'limit_reached', visit: 1, status: 'done', at: '2026-12-21T11:05:00Z', ms: 12, note: 'Matched. Concurrency key claude is free.' },
      { action: 'move_agents_to_fallback', visit: 1, status: 'done', at: '2026-12-21T11:05:01Z', ms: 640, note: 'Moved 4 agents from claude to openai/gpt-6. Written to the moves ledger.', out: { count: 4, moved: '[#300, #305, #311, #320]' } },
      { action: 'notify_owner_moved', visit: 1, status: 'done', at: '2026-12-21T11:05:01Z', ms: 30, note: 'Notified you: 4 agents moved.' },
      { action: 'wait_for_reset', visit: 1, status: 'waiting', at: '2026-12-21T11:05:01Z', note: 'Waiting for claude to reset at 16:00. Survives a restart: the timer is stored.' },
    ],
  },
  {
    id: 'r-1031', workflow: 'limit-failover', status: 'succeeded', startedAt: '2026-12-19T08:30:10Z', endedAt: '2026-12-19T13:00:04Z',
    cause: 'claude: the 5h limit was reached', agents: [],
    steps: [
      { action: 'limit_reached', visit: 1, status: 'done', at: '2026-12-19T08:30:10Z', ms: 11, note: 'Matched.' },
      { action: 'move_agents_to_fallback', visit: 1, status: 'done', at: '2026-12-19T08:30:11Z', ms: 590, note: 'Moved 3 agents to openai/gpt-6.', out: { count: 3 } },
      { action: 'notify_owner_moved', visit: 1, status: 'done', at: '2026-12-19T08:30:11Z', ms: 28, note: 'Notified you.' },
      { action: 'wait_for_reset', visit: 1, status: 'done', at: '2026-12-19T13:00:00Z', ms: 16190000, note: 'Waited 4 h 30 min: claude reset (the restart at 10:12 did not lose the wait).' },
      { action: 'move_agents_back', visit: 1, status: 'done', at: '2026-12-19T13:00:01Z', ms: 410, note: 'Moved 2 agents home. Left alone: #290 (you changed its model).', out: { count: 2, kept: 1 } },
      { action: 'notify_owner_restored', visit: 1, status: 'done', at: '2026-12-19T13:00:04Z', ms: 25, note: 'Notified you.' },
    ],
  },
];

const pipelineRuns: Run[] = [
  {
    id: 'r-1044', workflow: 'fix-pipeline', status: 'waiting', startedAt: '2026-12-21T12:40:00Z',
    cause: 'Agent #349 “Fix recovery hold” completed on fix/recovery-hold', where: 'open_pr', agents: [349],
    steps: [
      { action: 'fix_agent_finished', visit: 1, status: 'done', at: '2026-12-21T12:40:00Z', ms: 35, note: 'Matched: fix/recovery-hold starts with fix/.' },
      { action: 'run_tests', visit: 1, status: 'done', at: '2026-12-21T12:40:01Z', ms: 412000, note: 'Passed (exit 0) in 6 min 52 s.', out: { ok: true, exit_code: 0 } },
      { action: 'open_pr', visit: 1, status: 'waiting', at: '2026-12-21T12:46:54Z', note: 'Waiting for your OK in Questions before the PR is opened.' },
      { action: 'notify_owner_failed', visit: 1, status: 'skipped', at: '2026-12-21T12:46:54Z', note: 'Skipped: tests passed.' },
    ],
  },
  {
    id: 'r-1036', workflow: 'fix-pipeline', status: 'succeeded', startedAt: '2026-12-20T09:00:00Z', endedAt: '2026-12-20T09:38:40Z',
    cause: 'Agent #281 “Offload throughput” completed on fix/offload-throughput', agents: [281],
    steps: [
      { action: 'fix_agent_finished', visit: 1, status: 'done', at: '2026-12-20T09:00:00Z', ms: 33, note: 'Matched.' },
      { action: 'run_tests', visit: 1, status: 'done', at: '2026-12-20T09:00:01Z', ms: 388000, note: 'Passed in 6 min 28 s.', out: { ok: true, exit_code: 0 } },
      { action: 'open_pr', visit: 1, status: 'done', at: '2026-12-20T09:08:20Z', ms: 2200, note: 'You said yes at 09:08. Opened PR #21.', out: { number: 21, url: 'github.com/…/pull/21' } },
      { action: 'notify_owner_failed', visit: 1, status: 'skipped', at: '2026-12-20T09:06:30Z', note: 'Skipped: tests passed.' },
      { action: 'wait_for_ci', visit: 1, status: 'done', at: '2026-12-20T09:38:39Z', ms: 1819000, note: 'Waited 30 min: CI posted “success”.', out: { status: 'success' } },
      { action: 'notify_owner_pr', visit: 1, status: 'done', at: '2026-12-20T09:38:40Z', ms: 60, note: 'Notified you.' },
    ],
  },
  {
    id: 'r-1029', workflow: 'fix-pipeline', status: 'succeeded', startedAt: '2026-12-18T15:10:00Z', endedAt: '2026-12-18T15:21:30Z',
    cause: 'Agent #262 “Autocal one-press” completed on fix/autocal-one-press', agents: [262],
    steps: [
      { action: 'fix_agent_finished', visit: 1, status: 'done', at: '2026-12-18T15:10:00Z', ms: 33, note: 'Matched.' },
      { action: 'run_tests', visit: 1, status: 'failed', at: '2026-12-18T15:10:01Z', ms: 689000, note: 'Failed (exit 1). on_error: continue, so the run went on.', out: { ok: false, exit_code: 1 } },
      { action: 'open_pr', visit: 1, status: 'skipped', at: '2026-12-18T15:21:30Z', note: 'Skipped: tests failed.' },
      { action: 'notify_owner_failed', visit: 1, status: 'done', at: '2026-12-18T15:21:30Z', ms: 45, note: 'Notified you.' },
    ],
  },
];

const hookRuns = (id: string, rows: [string, string, string, string][]): Run[] => rows.map(([run, at, note, cause], i) => ({
  id: run, workflow: id, status: 'succeeded', startedAt: at, endedAt: at, cause, agents: [],
  steps: [{ action: id === 'notify-when-agent-finishes' ? 'notify_owner' : 'clean_agent_caches', visit: 1, status: 'done', at, ms: 20 + i, note }],
}));

import { largeWorkflow } from './large.ts';
export const largeText = largeWorkflow();
export const fixtures: WorkflowFixture[] = [
  { id: 'review-loop', text: reviewLoop, runs: reviewRuns },
  { id: 'limit-failover', text: limitFailover, runs: failoverRuns },
  { id: 'fix-pipeline', text: fixPipeline, runs: pipelineRuns },
  { id: 'clean-caches-of-resting-agents', text: hookClean, runs: hookRuns('clean-caches-of-resting-agents', [['r-1041', '2026-12-21T10:00:00Z', 'Freed 1.3 GB in 2 worktrees.', 'Agent #188 has rested 24h'], ['r-1033', '2026-12-20T07:30:00Z', 'Freed 220 MB in 1 worktree.', 'Agent #201 has rested 24h']]) },
  { id: 'notify-when-agent-finishes', text: hookNotify, runs: hookRuns('notify-when-agent-finishes', [['r-1046', '2026-12-21T13:50:00Z', 'Notified you.', 'Agent #352 completed'], ['r-1043', '2026-12-21T11:44:00Z', 'Notified you.', 'Agent #347 completed']]) },
  { id: 'cross-review', text: crossProject, runs: [] },
  { id: 'announce-fix-ready', text: announceFixReady, runs: [] },
  { id: 'notify-fix-ready', text: notifyFixReady, runs: [] },
  { id: 'release-train', text: largeText, runs: [] },
];
