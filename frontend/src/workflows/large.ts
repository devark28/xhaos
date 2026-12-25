// A big workflow for trying the canvas: `stages` rounds, each three checks
// side by side and a join that waits for all three, so 4 cards per round
// (16 rounds: 65 cards with the event). Generated, so the text
// is checked like any other; real workflows are far smaller, but a canvas that
// copes with this will not stutter on the ones people write.
export function largeWorkflow(stages = 16): string {
  const lines = [
    'workflow: release-train',
    'name: Release train (large, for the canvas)',
    'description: |-',
    `  ${stages} rounds of three checks and a join, one after the other. Only here to see how the canvas copes with ${stages * 4 + 1} cards.`,
    'enabled: false',
    'limits:',
    `  steps: ${stages * 8}`,
    'events:',
    '  release_branch_finished:',
    '    type: agent.completed',
    "    where: startsWith(event.git.branch, 'release/')",
    '    concurrency: { key: "${event.git.branch}", on_conflict: skip }',
    'actions:',
  ];
  let prev = 'events.release_branch_finished';
  for (let n = 1; n <= stages; n++) {
    const names = ['lint', 'test', 'build'].map(k => `run_${k}_${n}`);
    for (const id of names) lines.push(`  ${id}:`, '    type: run_command', `    after: ${prev}`, '    approval: saved', '    timeout: 20m', '    with:', `      run: make ${id.split('_')[1]} ROUND=${n}`);
    lines.push(`  notify_round_${n}:`, '    type: notify', `    after: [${names.map(x => `actions.${x}`).join(', ')}]`, '    with:', `      message: "Round ${n} is green."`);
    prev = `actions.notify_round_${n}`;
  }
  return `${lines.join('\n')}\n`;
}
