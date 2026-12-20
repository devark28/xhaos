// Agents switching their own model: what a project's list of allowed models says.
import type { Project } from './types.ts';

// switchSummary says what a project's list lets agents switch themselves to:
// null is the default (every configured model), an empty list is none.
export function switchSummary(list: Project['switchModels'], total: number): string {
  if (!list) return 'every configured model';
  if (!list.length) return 'none';
  return `${list.length} of ${total}`;
}
