// The shared cases of the two checkers: a text and what model.ts says about it.
// The Go checker (app/workflow/check.go) must say the same: its test reads
// app/workflow/testdata/cases.json, which `npm run workflows:cases` writes from
// this file, and a test here fails when the committed copy is stale. To check a
// new rule in both, add a case here and run the script.
import { fixtures, fixPipeline, hookNotify, reviewLoop } from './fixtures.ts';
import { parseWorkflow } from './model.ts';

export interface Case { name: string; text: string; problems: { level: string; message: string; card: string; line: number }[] }

const swap = (text: string, from: string, to: string) => {
  if (!text.includes(from)) throw new Error(`case: "${from}" is not in the text`);
  return text.replace(from, to);
};

const texts: [string, string][] = [
  ...fixtures.map(f => [`fixture ${f.id}`, f.text] as [string, string]),
  ['a field that does not exist', swap(fixPipeline, 'if: steps.test.ok', 'if: steps.test.okay')],
  ['an unknown top-level key', `${hookNotify}colour: red\n`],
  ['a bad duration', swap(reviewLoop, 'timeout: 2h', 'timeout: soon')],
  ['an unknown event type', swap(hookNotify, 'type: agent.completed', 'type: agent.finnished')],
  ['a custom event with a bad name', swap(hookNotify, 'type: agent.completed', 'type: custom.Deploy-Done')],
  ['a wait with no timeout', swap(reviewLoop, '    timeout: 2h\n', '')],
  ['a loop with no max_visits', swap(reviewLoop, '    max_visits: 3\n', '')],
  ['an unknown function', swap(fixPipeline, "startsWith(event.git.branch, 'fix/')", "endsWiths(event.git.branch, 'fix/')")],
  ['event. in an action', swap(hookNotify, 'start.agent.title', 'event.agent.title')],
  ['steps that may not have run', swap(fixPipeline, 'message: "Tests failed', 'message: "${steps.tell_pr.url} Tests failed')],
  ['an unknown variable', swap(reviewLoop, '${vars.reviewer_model}', '${vars.reviewer}')],
  ['run.… that does not exist', swap(reviewLoop, 'run.stopped_because', 'run.why')],
  ['an action nothing runs', swap(hookNotify, '    after: finished\n', '')],
  ['an action after itself', swap(hookNotify, 'after: finished', 'after: tell')],
  ['an action after an event', swap(hookNotify, 'after: finished', 'after: finished_event')],
  ['a when card for a missing event', swap(hookNotify, 'event: finished_event', 'event: nothing')],
  ['an unknown action field', swap(hookNotify, 'link: ${start.agent.id}', 'colour: red')],
  ['a missing required field', swap(hookNotify, '      message: "${start.agent.title} finished."\n', '')],
  ['a model that is not provider/model', swap(reviewLoop, 'model: ${vars.reviewer_model}', 'model: gpt-6')],
  ['a limit that is not a number', swap(reviewLoop, 'steps: 40', 'steps: lots')],
  ['an unknown limit', swap(reviewLoop, 'steps: 40', 'weeks: 4')],
  ['on_fail that names no action', swap(reviewLoop, 'on_fail: tell_stuck', 'on_fail: nobody')],
  ['no id', swap(hookNotify, 'workflow: hook-tell-me-when-done', 'workflow: Hook_Tell')],
  ['an aliased value', swap(hookNotify, '\nevents:', '\nvars:\n  a: &x 1\n  b: *x\nevents:')],
  ['a when card that starts every time', swap(hookNotify, '    concurrency: { key: "${event.agent.id}", on_conflict: queue }\n', '')],
  ['a bad concurrency', swap(hookNotify, 'on_conflict: queue', 'on_conflict: maybe')],
  ['an event field that is not there', swap(hookNotify, 'event.agent.id', 'event.colour')],
  ['not a mapping', '- a\n- b\n'],
  ['empty', ''],
];

export function cases(): Case[] {
  return texts.map(([name, text]) => ({
    name, text,
    problems: parseWorkflow(text).problems.map(p => ({ level: p.level, message: p.message, card: p.card ?? '', line: p.line ?? 0 })),
  }));
}

export const casesText = () => `${JSON.stringify(cases(), null, 1)}\n`;
