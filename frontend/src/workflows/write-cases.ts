// Rewrites app/workflow/testdata/cases.json from cases.ts: npm run workflows:cases
import { mkdirSync, writeFileSync } from 'node:fs';
import { casesText } from './cases.ts';

mkdirSync(new URL('../../../app/workflow/testdata/', import.meta.url), { recursive: true });
writeFileSync(new URL('../../../app/workflow/testdata/cases.json', import.meta.url), casesText());
