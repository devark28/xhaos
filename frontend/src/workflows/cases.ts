// The shared cases of the two checkers: a text and what model.ts says about it.
// The Go checker (app/workflow/check.go) must say the same: its test reads
// app/workflow/testdata/cases.json, which `npm run workflows:cases` writes from
// this file, and a test here fails when the committed copy is stale. To check a
// new rule in both, add a case here and run the script.
import { announceFixReady, fixtures, fixPipeline, hookClean, hookNotify, limitFailover, reviewLoop } from './fixtures.ts';
import { parseWorkflow } from './model.ts';

export interface Case { name: string; text: string; problems: { level: string; message: string; part: string; line: number }[] }

const swap = (text: string, from: string, to: string) => {
  if (!text.includes(from)) throw new Error(`case: "${from}" is not in the text`);
  return text.replace(from, to);
};

const texts: [string, string][] = [
  ...fixtures.map(f => [`fixture ${f.id}`, f.text] as [string, string]),
  ['a field that does not exist', swap(fixPipeline, 'if: actions.run_tests.ok\n', 'if: actions.run_tests.okay\n')],
  ['an unknown top-level key', `${hookNotify}colour: red\n`],
  ['the old when: key', `${hookNotify}when: {}\n`],
  ['a bad duration', swap(reviewLoop, 'timeout: 2h', 'timeout: soon')],
  ['an unknown event type', swap(hookNotify, 'type: agent.completed', 'type: agent.finnished')],
  ['a custom event with a bad name', swap(hookNotify, 'type: agent.completed', 'type: custom.Deploy-Done')],
  ['a wait with no timeout', swap(reviewLoop, '      timeout: 2h\n', '')],
  ['a wait with an event and a delay', swap(reviewLoop, '      timeout: 2h\n', '      timeout: 2h\n      delay: 5m\n')],
  ['a wait that is only a delay', swap(reviewLoop, '      event: agent.completed\n      where: incoming.agent.id == event.agent.id\n      timeout: 24h', '      delay: 24h')],
  ['a timeout on a wait action', swap(reviewLoop, '  wait_for_fix:\n    type: wait\n', '  wait_for_fix:\n    type: wait\n    timeout: 1h\n')],
  ['a wait with a bad on_timeout', swap(fixPipeline, 'on_timeout: continue', 'on_timeout: later')],
  ['a wait with another kind’s setting', swap(reviewLoop, '      timeout: 24h', '      timeout: 24h\n      provider: claude')],
  ['a webhook with no name', swap(fixPipeline, '      name: ci\n', '')],
  ['a broken then: reports only the root cause', swap(reviewLoop, '    then: actions.wait_for_review\n', '    then: actions.wait_for_reviw\n')],
  ['a loop with no max_visits', swap(reviewLoop, '    max_visits: 3\n', '')],
  ['a max_visits of zero', swap(reviewLoop, 'max_visits: 3', 'max_visits: 0')],
  ['a bad join', swap(reviewLoop, 'join: any', 'join: some')],
  ['an unknown function', swap(fixPipeline, "startsWith(event.git.branch, 'fix/')", "endsWiths(event.git.branch, 'fix/')")],
  ['start. is now event.', swap(hookNotify, '${event.agent.title}', '${start.agent.title}')],
  ['steps. is now actions.', swap(fixPipeline, 'if: actions.run_tests.ok\n', 'if: steps.run_tests.ok\n')],
  ['incoming. outside a wait', swap(hookNotify, '${event.agent.title}', '${incoming.agent.title}')],
  ['an action that may not have run', swap(fixPipeline, 'message: "Tests failed', 'message: "${actions.notify_owner_pr.url} Tests failed')],
  ['an unknown variable', swap(reviewLoop, 'model: ${vars.reviewer_model}', 'model: ${vars.reviewer}')],
  ['run.… that does not exist', swap(reviewLoop, 'run.stopped_because', 'run.why')],
  ['an action nothing can reach', swap(limitFailover, '  move_agents_to_fallback:\n    type: model.switch\n', '  move_agents_to_fallback:\n    type: model.switch\n    after: actions.notify_owner_restored\n')],
  ['an action after itself', swap(hookNotify, '  notify_owner:\n    type: notify\n', '  notify_owner:\n    type: notify\n    after: actions.notify_owner\n')],
  ['a bare id in after', swap(reviewLoop, 'after: [events.agent_finished,', 'after: [agent_finished,')],
  ['then points at an event', swap(reviewLoop, '    then: actions.wait_for_review\n', '    then: events.agent_finished\n')],
  ['then points at nothing', swap(reviewLoop, '    then: actions.wait_for_review\n', '    then: actions.wait_for_reviewer\n')],
  ['an unknown action field', swap(hookNotify, 'link: ${event.agent.id}', 'colour: red')],
  ['a missing required field', swap(hookNotify, '      message: "${event.agent.title} finished."\n', '')],
  ['a model that is not provider/model', swap(reviewLoop, 'model: ${vars.reviewer_model}', 'model: gpt-6')],
  ['a limit that is not a number', swap(reviewLoop, 'steps: 40', 'steps: lots')],
  ['an unknown limit', swap(reviewLoop, 'steps: 40', 'weeks: 4')],
  ['on_fail that names no action', swap(reviewLoop, 'on_fail: actions.notify_owner_stopped', 'on_fail: actions.nobody')],
  ['on_fail with a bare id', swap(reviewLoop, 'on_fail: actions.notify_owner_stopped', 'on_fail: notify_owner_stopped')],
  ['no id', swap(hookNotify, 'workflow: notify-when-agent-finishes', 'workflow: Hook_Tell')],
  ['an aliased value', swap(hookNotify, '\nevents:', '\nvars:\n  a: &x 1\n  b: *x\nevents:')],
  ['an event that starts every time', swap(hookNotify, '    concurrency: { key: "${event.agent.id}", on_conflict: queue }\n', '')],
  ['a bad concurrency', swap(hookNotify, 'on_conflict: queue', 'on_conflict: maybe')],
  ['an event field that is not there', swap(hookNotify, 'event.agent.id', 'event.colour')],
  ['a one-word action id', swap(hookNotify, '  notify_owner:', '  tell:')],
  ['an event named like an action', swap(hookNotify, '  agent_finished:', '  start_agent:')],
  ['an id used twice', swap(hookNotify, '  notify_owner:', '  agent_finished:')],
  ['a command with ${…} in its text', swap(fixPipeline, 'run: go build ./...', 'run: go build ${event.git.branch}')],
  ['an agent.idle with no idle_for', swap(hookClean, '    idle_for: 24h\n', '')],
  ['an emit with a bad name', swap(announceFixReady, 'name: custom.fix_ready', 'name: fix_ready')],
  ['no actions', 'workflow: a-b\nname: A\nevents:\n  agent_finished:\n    type: agent.completed\n'],
  ['not a mapping', '- a\n- b\n'],
  ['empty', ''],
];

export function cases(): Case[] {
  return texts.map(([name, text]) => ({
    name, text,
    problems: parseWorkflow(text).problems.map(p => ({ level: p.level, message: p.message, part: p.part ?? '', line: p.line ?? 0 })),
  }));
}

export const casesText = () => `${JSON.stringify(cases(), null, 1)}\n`;
