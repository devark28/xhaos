// A big workflow for trying the canvas: `stages` rounds, each three checks
// side by side and a join that waits for all three, so 4 cards per round
// (16 rounds: 66 cards with the event and the trigger). Generated, so the text
// is checked like any other; real workflows are far smaller, but a canvas that
// copes with this will not stutter on the ones people write.
export function largeWorkflow(stages = 16): string {
  const lines = [
    'workflow: release-train',
    'name: Release train (large, for the canvas)',
    'description: |-',
    `  ${stages} rounds of three checks and a join, one after the other. Only here to see how the canvas copes with ${stages * 4 + 2} cards.`,
    'enabled: false',
    'limits:',
    `  steps: ${stages * 8}`,
    'events:',
    '  merged:',
    '    type: agent.completed',
    'triggers:',
    '  start:',
    '    event: merged',
    "    where: startsWith(event.git.branch, 'release/')",
    '    concurrency: { key: "${event.git.branch}", on_conflict: skip }',
    'actions:',
  ];
  let prev = 'start';
  for (let n = 1; n <= stages; n++) {
    const names = ['lint', 'test', 'build'].map(k => `${k}_${n}`);
    for (const id of names) lines.push(`  ${id}:`, '    type: command', `    after: ${prev}`, '    approval: saved', '    timeout: 20m', '    with:', `      run: make ${id.split('_')[0]} ROUND=${n}`);
    lines.push(`  join_${n}:`, '    type: notify', `    after: [${names.join(', ')}]`, '    with:', `      message: "Round ${n} is green."`);
    prev = `join_${n}`;
  }
  return `${lines.join('\n')}\n`;
}
