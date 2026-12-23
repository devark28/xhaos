// Fixtures for the Workflows prototype: three real workflows written in the
// language, two hooks written as workflows, and runs with their step history. Nothing here
// is read from a server; the real engine would store the same shapes.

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
  worker_done:
    type: agent.completed
  reviewer_done:
    type: agent.completed

when:
  finished:
    event: worker_done
    where: event.agent.origin != 'workflow'
    concurrency: { key: "\${event.agent.id}", on_conflict: skip }
  review_back:
    event: reviewer_done
    after: review
    where: event.agent.id == steps.review.agent
    timeout: 2h
  fixed:
    event: worker_done
    after: send_back
    where: event.agent.id == start.agent.id
    timeout: 24h

actions:
  review:
    type: agent.start
    after: [finished, fixed]
    join: any
    max_visits: 3
    with:
      title: "Review of #\${start.agent.id}"
      model: \${vars.reviewer_model}
      project: \${start.agent.project}
      policy: { access: ro, review: manual, commit: blocked }
      task: |
        Review the work of agent #\${start.agent.id} on branch \${start.git.branch}.
        Read the diff only; change nothing. Finish by submitting a verdict.
      result:
        verdict: { enum: [pass, problems] }
        problems: { type: text }
  send_back:
    type: agent.message
    after: review_back
    if: steps.review_back.event.result.verdict == 'problems'
    with:
      to: \${start.agent.id}
      text: |
        The reviewer found problems. Fix them, then finish again:
        \${steps.review_back.event.result.problems}
  tell_owner:
    type: notify
    after: review_back
    if: steps.review_back.event.result.verdict == 'pass'
    with:
      message: "#\${start.agent.id} passed review."
      link: \${start.agent.id}
  tell_stuck:
    type: notify
    with:
      message: "Review of #\${start.agent.id} stopped: \${run.stopped_because}"
      link: \${start.agent.id}

on_fail: tell_stuck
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
  limit_hit:
    type: provider.limit_reached
    provider: claude
  limit_reset:
    type: provider.limit_reset
    provider: claude

when:
  limit:
    event: limit_hit
    concurrency: { key: "\${event.provider}", on_conflict: skip }
  reset:
    event: limit_reset
    after: failover
    where: event.provider == start.provider
    timeout: 8d

actions:
  failover:
    type: model.switch
    after: limit
    with:
      agents: { provider: claude, status: [running, idle, attention] }
      to: \${vars.fallback}
  say_failover:
    type: notify
    after: failover
    if: steps.failover.count > 0
    with:
      message: "\${start.provider} limit reached: \${steps.failover.count} agents moved to \${vars.fallback}."
  restore:
    type: model.restore
    after: reset
    with:
      moved: \${steps.failover.moved}
  say_restored:
    type: notify
    after: restore
    with:
      message: "\${start.provider} is back: \${steps.restore.count} agents moved home, \${steps.restore.kept} left alone."

  say_stopped:
    type: notify
    with:
      message: "Failover stopped: \${run.stopped_because}. Agents may still be on \${vars.fallback}; the moves ledger can undo it."

on_fail: say_stopped
`;

export const fixPipeline = `workflow: fix-pipeline
name: Fix pipeline
description: |-
  A fix agent finishes: build and test its branch; if that passes, open a pull
  request (after you say yes), wait for CI, and tell you. It never installs.
limits:
  runtime: 3h

events:
  fix_done:
    type: agent.completed
  ci_result:
    type: webhook.received
    name: ci

when:
  finished:
    event: fix_done
    where: startsWith(event.git.branch, 'fix/')
    concurrency: { key: "\${event.git.branch}", on_conflict: skip }
  ci:
    event: ci_result
    after: open_pr
    where: event.body.pr == steps.open_pr.number
    timeout: 30m
    on_timeout: continue

actions:
  test:
    type: command
    after: finished
    on_error: continue
    timeout: 25m
    with:
      in: \${start.git.worktree}
      run: |
        go build ./... && go vet ./... && go test ./...
  open_pr:
    type: github.pull_request
    after: test
    if: steps.test.ok
    approval: ask
    with:
      head: \${start.git.branch}
      title: "Fix: \${start.agent.title}"
      body: "Opened by agent #\${start.agent.id}. Tests passed."
      secret: github-token
  tell_failed:
    type: notify
    after: test
    if: "!steps.test.ok"
    with:
      message: "Tests failed on \${start.git.branch}: no PR was opened."
      link: \${start.agent.id}
  tell_pr:
    type: notify
    after: ci
    with:
      message: "PR \${steps.open_pr.url} is open. CI said: \${steps.ci.event.body.status}."
      link: \${start.agent.id}
`;

// Two hooks, written as workflows: one when card, one action.
export const hookClean = `workflow: hook-clean-old-worktrees
name: Clean caches when an agent rests
description: Was the hook “Clean caches after a day”.
events:
  rested:
    type: agent.idle
    after: 24h
when:
  rested_agent:
    event: rested
    concurrency: { key: "\${event.agent.id}", on_conflict: skip }
actions:
  clean:
    type: clean_caches
    after: rested_agent
`;

export const hookNotify = `workflow: hook-tell-me-when-done
name: Notify me when an agent finishes
description: Was the hook “Tell me when xhaos agents finish”.
events:
  finished_event:
    type: agent.completed
    project: xhaos
when:
  finished:
    event: finished_event
    concurrency: { key: "\${event.agent.id}", on_conflict: queue }
actions:
  tell:
    type: notify
    after: finished
    with:
      message: "\${start.agent.title} finished."
      link: \${start.agent.id}
`;

// Two projects, and an event you name: react in project app-a, start a reviewer in project app-b.
export const crossProject = `workflow: cross-review
name: Review app-a changes in app-b
description: Reacts to a finished agent in app-a, and to a custom event an agent or script emits, and starts a reviewer in app-b.
events:
  done:
    type: agent.completed
    project: app-a
  shipped:
    type: custom.change_ready
when:
  on_done:
    event: done
    where: event.agent.origin != 'workflow'
    concurrency: { key: "\${event.agent.id}", on_conflict: skip }
  on_shipped:
    event: shipped
    where: event.data.project == 'app-a'
    concurrency: { key: "\${event.data.change}", on_conflict: skip }
actions:
  review:
    type: agent.start
    after: [on_done, on_shipped]
    with:
      model: openai/gpt-6
      project: app-b
      task: "Review app-a’s change \${start.data.change}."
`;

export type StepStatus = 'done' | 'running' | 'waiting' | 'skipped' | 'failed' | 'pending';
export type RunStatus = 'running' | 'waiting' | 'succeeded' | 'failed' | 'stopped';
export interface StepRecord { card: string; visit: number; status: StepStatus; at: string; ms?: number; note: string; out?: Record<string, unknown> }
export interface Run {
  id: string;
  workflow: string;
  status: RunStatus;
  startedAt: string;
  endedAt?: string;
  cause: string; // the event that started it, in words
  where?: string; // the card it is at now (running or waiting)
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
      { card: 'finished', visit: 1, status: 'done', at: '2026-12-21T09:12:04Z', ms: 40, note: 'Matched: origin is owner, not workflow. Concurrency key 318 is free.' },
      { card: 'review', visit: 1, status: 'done', at: '2026-12-21T09:12:05Z', ms: 1900, note: 'Started #331 on openai/gpt-6 with no history from #318.', out: { agent: 331 } },
      { card: 'review_back', visit: 1, status: 'done', at: '2026-12-21T09:41:50Z', ms: 1785000, note: 'Waited 29 min 45 s: #331 completed.', out: { verdict: 'problems' } },
      { card: 'send_back', visit: 1, status: 'done', at: '2026-12-21T09:41:51Z', ms: 220, note: 'Messaged #318 with 3 problems.', out: { delivered: true } },
      { card: 'tell_owner', visit: 1, status: 'skipped', at: '2026-12-21T09:41:51Z', note: 'Skipped: verdict was “problems”, not “pass”.' },
      { card: 'fixed', visit: 1, status: 'done', at: '2026-12-21T10:03:20Z', ms: 1290000, note: 'Waited 21 min 29 s: #318 completed again.' },
      { card: 'review', visit: 2, status: 'done', at: '2026-12-21T10:03:21Z', ms: 1500, note: 'Started #340 on openai/gpt-6. Visit 2 of 3.', out: { agent: 340 } },
      { card: 'review_back', visit: 2, status: 'done', at: '2026-12-21T10:41:30Z', ms: 2289000, note: 'Waited 38 min 9 s: #340 completed.', out: { verdict: 'pass' } },
      { card: 'send_back', visit: 2, status: 'skipped', at: '2026-12-21T10:41:30Z', note: 'Skipped: verdict was “pass”.' },
      { card: 'tell_owner', visit: 2, status: 'done', at: '2026-12-21T10:41:37Z', ms: 90, note: 'Notified you, linked to #318.' },
    ],
  },
  {
    id: 'r-1045', workflow: 'review-loop', status: 'waiting', startedAt: '2026-12-21T13:20:11Z',
    cause: 'Agent #352 “Calibration batch rw-19” completed', where: 'review_back', agents: [352, 358],
    steps: [
      { card: 'finished', visit: 1, status: 'done', at: '2026-12-21T13:20:11Z', ms: 38, note: 'Matched. Concurrency key 352 is free.' },
      { card: 'review', visit: 1, status: 'done', at: '2026-12-21T13:20:12Z', ms: 2100, note: 'Started #358 on openai/gpt-6.', out: { agent: 358 } },
      { card: 'review_back', visit: 1, status: 'waiting', at: '2026-12-21T13:20:14Z', note: 'Waiting for #358 to complete. Gives up at 15:20 (timeout 2h).' },
    ],
  },
  {
    id: 'r-1038', workflow: 'review-loop', status: 'failed', startedAt: '2026-12-20T16:02:44Z', endedAt: '2026-12-20T18:02:44Z',
    cause: 'Agent #296 “Upload throughput” completed', agents: [296, 301],
    why: 'review_back timed out after 2h: agent #301 never completed (it is paused, waiting for you).',
    steps: [
      { card: 'finished', visit: 1, status: 'done', at: '2026-12-20T16:02:44Z', ms: 41, note: 'Matched.' },
      { card: 'review', visit: 1, status: 'done', at: '2026-12-20T16:02:46Z', ms: 1800, note: 'Started #301 on openai/gpt-6.', out: { agent: 301 } },
      { card: 'review_back', visit: 1, status: 'failed', at: '2026-12-20T18:02:44Z', ms: 7200000, note: 'Timed out after 2h.' },
      { card: 'tell_stuck', visit: 1, status: 'done', at: '2026-12-20T18:02:45Z', ms: 80, note: 'on_fail: notified you.' },
    ],
  },
];

const failoverRuns: Run[] = [
  {
    id: 'r-1040', workflow: 'limit-failover', status: 'waiting', startedAt: '2026-12-21T11:05:00Z',
    cause: 'claude: the 5h limit was reached', where: 'reset', agents: [],
    steps: [
      { card: 'limit', visit: 1, status: 'done', at: '2026-12-21T11:05:00Z', ms: 12, note: 'Matched. Concurrency key claude is free.' },
      { card: 'failover', visit: 1, status: 'done', at: '2026-12-21T11:05:01Z', ms: 640, note: 'Moved 4 agents from claude to openai/gpt-6. Written to the moves ledger.', out: { count: 4, moved: '[#300, #305, #311, #320]' } },
      { card: 'say_failover', visit: 1, status: 'done', at: '2026-12-21T11:05:01Z', ms: 30, note: 'Notified you: 4 agents moved.' },
      { card: 'reset', visit: 1, status: 'waiting', at: '2026-12-21T11:05:01Z', note: 'Waiting for claude to reset at 16:00. Survives a restart: the timer is stored.' },
    ],
  },
  {
    id: 'r-1031', workflow: 'limit-failover', status: 'succeeded', startedAt: '2026-12-19T08:30:10Z', endedAt: '2026-12-19T13:00:04Z',
    cause: 'claude: the 5h limit was reached', agents: [],
    steps: [
      { card: 'limit', visit: 1, status: 'done', at: '2026-12-19T08:30:10Z', ms: 11, note: 'Matched.' },
      { card: 'failover', visit: 1, status: 'done', at: '2026-12-19T08:30:11Z', ms: 590, note: 'Moved 3 agents to openai/gpt-6.', out: { count: 3 } },
      { card: 'say_failover', visit: 1, status: 'done', at: '2026-12-19T08:30:11Z', ms: 28, note: 'Notified you.' },
      { card: 'reset', visit: 1, status: 'done', at: '2026-12-19T13:00:00Z', ms: 16190000, note: 'Waited 4 h 30 min: claude reset (the restart at 10:12 did not lose the wait).' },
      { card: 'restore', visit: 1, status: 'done', at: '2026-12-19T13:00:01Z', ms: 410, note: 'Moved 2 agents home. Left alone: #290 (you changed its model).', out: { count: 2, kept: 1 } },
      { card: 'say_restored', visit: 1, status: 'done', at: '2026-12-19T13:00:04Z', ms: 25, note: 'Notified you.' },
    ],
  },
];

const pipelineRuns: Run[] = [
  {
    id: 'r-1044', workflow: 'fix-pipeline', status: 'waiting', startedAt: '2026-12-21T12:40:00Z',
    cause: 'Agent #349 “Fix recovery hold” completed on fix/recovery-hold', where: 'open_pr', agents: [349],
    steps: [
      { card: 'finished', visit: 1, status: 'done', at: '2026-12-21T12:40:00Z', ms: 35, note: 'Matched: fix/recovery-hold starts with fix/.' },
      { card: 'test', visit: 1, status: 'done', at: '2026-12-21T12:40:01Z', ms: 412000, note: 'Passed (exit 0) in 6 min 52 s.', out: { ok: true, exit_code: 0 } },
      { card: 'open_pr', visit: 1, status: 'waiting', at: '2026-12-21T12:46:54Z', note: 'Waiting for your OK in Questions before the PR is opened.' },
      { card: 'tell_failed', visit: 1, status: 'skipped', at: '2026-12-21T12:46:54Z', note: 'Skipped: tests passed.' },
    ],
  },
  {
    id: 'r-1036', workflow: 'fix-pipeline', status: 'succeeded', startedAt: '2026-12-20T09:00:00Z', endedAt: '2026-12-20T09:38:40Z',
    cause: 'Agent #281 “Offload throughput” completed on fix/offload-throughput', agents: [281],
    steps: [
      { card: 'finished', visit: 1, status: 'done', at: '2026-12-20T09:00:00Z', ms: 33, note: 'Matched.' },
      { card: 'test', visit: 1, status: 'done', at: '2026-12-20T09:00:01Z', ms: 388000, note: 'Passed in 6 min 28 s.', out: { ok: true, exit_code: 0 } },
      { card: 'open_pr', visit: 1, status: 'done', at: '2026-12-20T09:08:20Z', ms: 2200, note: 'You said yes at 09:08. Opened PR #21.', out: { number: 21, url: 'github.com/…/pull/21' } },
      { card: 'tell_failed', visit: 1, status: 'skipped', at: '2026-12-20T09:06:30Z', note: 'Skipped: tests passed.' },
      { card: 'ci', visit: 1, status: 'done', at: '2026-12-20T09:38:39Z', ms: 1819000, note: 'Waited 30 min: CI posted “success”.', out: { status: 'success' } },
      { card: 'tell_pr', visit: 1, status: 'done', at: '2026-12-20T09:38:40Z', ms: 60, note: 'Notified you.' },
    ],
  },
  {
    id: 'r-1029', workflow: 'fix-pipeline', status: 'succeeded', startedAt: '2026-12-18T15:10:00Z', endedAt: '2026-12-18T15:21:30Z',
    cause: 'Agent #262 “Autocal one-press” completed on fix/autocal-one-press', agents: [262],
    steps: [
      { card: 'finished', visit: 1, status: 'done', at: '2026-12-18T15:10:00Z', ms: 33, note: 'Matched.' },
      { card: 'test', visit: 1, status: 'failed', at: '2026-12-18T15:10:01Z', ms: 689000, note: 'Failed (exit 1). on_error: continue, so the run went on.', out: { ok: false, exit_code: 1 } },
      { card: 'open_pr', visit: 1, status: 'skipped', at: '2026-12-18T15:21:30Z', note: 'Skipped: tests failed.' },
      { card: 'tell_failed', visit: 1, status: 'done', at: '2026-12-18T15:21:30Z', ms: 45, note: 'Notified you.' },
    ],
  },
];

const hookRuns = (id: string, rows: [string, string, string, string][]): Run[] => rows.map(([run, at, note, cause], i) => ({
  id: run, workflow: id, status: 'succeeded', startedAt: at, endedAt: at, cause, agents: [],
  steps: [{ card: id === 'hook-tell-me-when-done' ? 'tell' : 'clean', visit: 1, status: 'done', at, ms: 20 + i, note }],
}));

import { largeWorkflow } from './large.ts';
export const largeText = largeWorkflow();
export const fixtures: WorkflowFixture[] = [
  { id: 'review-loop', text: reviewLoop, runs: reviewRuns },
  { id: 'limit-failover', text: limitFailover, runs: failoverRuns },
  { id: 'fix-pipeline', text: fixPipeline, runs: pipelineRuns },
  { id: 'hook-clean-old-worktrees', text: hookClean, runs: hookRuns('hook-clean-old-worktrees', [['r-1041', '2026-12-21T10:00:00Z', 'Freed 1.3 GB in 2 worktrees.', 'Agent #188 has rested 24h'], ['r-1033', '2026-12-20T07:30:00Z', 'Freed 220 MB in 1 worktree.', 'Agent #201 has rested 24h']]) },
  { id: 'hook-tell-me-when-done', text: hookNotify, runs: hookRuns('hook-tell-me-when-done', [['r-1046', '2026-12-21T13:50:00Z', 'Notified you.', 'Agent #352 completed'], ['r-1043', '2026-12-21T11:44:00Z', 'Notified you.', 'Agent #347 completed']]) },
  { id: 'cross-review', text: crossProject, runs: [] },
  { id: 'release-train', text: largeText, runs: [] },
];
