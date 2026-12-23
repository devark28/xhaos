// Rewrites docs/workflows.schema.json from the catalog: npm run workflows:schema
import { writeFileSync } from 'node:fs';
import { schemaText } from './schema.ts';

writeFileSync(new URL('../../../docs/workflows.schema.json', import.meta.url), schemaText());
