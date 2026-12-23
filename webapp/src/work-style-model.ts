import type { WorkStyleView } from './types';

/** The settings a way of working fills in, by the part of the key after `settings.`. */
export const workKeys = {
  paused: 'settings.review.paused',
  mode: 'settings.review.mode',
  restack: 'settings.review.auto_restack',
  integration: 'settings.review.integration_branch',
  watched: 'settings.ci.watched_branches',
  hosted: 'settings.review.automatic_hosted',
  cli: 'settings.review.automatic_cli',
  required: 'settings.review.required_channels',
  files: 'settings.review.max_files',
  rounds: 'settings.review.round_defaults',
  tiers: 'settings.review.round_size_tiers',
};

export type Values = Record<string, string>;
export type Style = WorkStyleView['current']['style'];
export type Amount = WorkStyleView['current']['amount'];
export type WorkDraft = { style: Style; amount: Amount; edits: Values };
export type Rounds = Record<'cli' | 'hosted', { minimum: number; maximum: number }>;
type Tier = { cli_minimum: number; cli_maximum: number; hosted_minimum: number; hosted_maximum: number };

/** Compares two values of one setting: lists in any order, JSON by content. */
export function sameValue(key: string, a: string, b: string): boolean {
  if (a === b) return true;
  if (key === workKeys.watched || key === workKeys.required) return names(a) === names(b);
  if (!a || !b || (key !== workKeys.rounds && key !== workKeys.tiers)) return false;
  try {
    return canonical(JSON.parse(a)) === canonical(JSON.parse(b));
  } catch {
    return false;
  }
}
function names(value: string) {
  return [...new Set(value.split(',').map((part) => part.trim()))].filter(Boolean).sort().join(',');
}
function canonical(value: unknown): string {
  return JSON.stringify(value, (_, item: unknown) =>
    item && typeof item === 'object' && !Array.isArray(item)
      ? Object.fromEntries(Object.entries(item).sort(([a], [b]) => (a < b ? -1 : 1)))
      : item,
  );
}

export function presetValues(view: WorkStyleView, style: Style, amount: Amount): Values {
  const chosen = view.styles.find(({ id }) => id === style)?.values ?? {};
  return style === 'jobs' ? chosen : { ...chosen, ...view.amounts.find(({ id }) => id === amount)?.values };
}

/** Where the page starts: what the project has now, or the suggestion while it is new. */
export function startingDraft(view: WorkStyleView): WorkDraft {
  const { style, amount, values } = view.current;
  if (view.reviews === 'available') return { style: view.suggested?.style ?? 'simple', amount: 'standard', edits: {} };
  const preset = presetValues(view, style, amount);
  const edits = Object.fromEntries(
    Object.keys(preset)
      .filter((key) => !sameValue(key, preset[key], values[key] ?? ''))
      .map((key) => [key, values[key] ?? '']),
  );
  return { style, amount, edits: { ...edits, ...roundsTogether(edits, values) } };
}
// The two round settings replace each other, so an edit always holds both.
function roundsTogether(edits: Values, values: Values): Values {
  return workKeys.rounds in edits || workKeys.tiers in edits
    ? { [workKeys.rounds]: values[workKeys.rounds] ?? '', [workKeys.tiers]: values[workKeys.tiers] ?? '' }
    : {};
}

export function changedKeys(view: WorkStyleView, wanted: Values): string[] {
  return Object.keys(wanted).filter((key) => !sameValue(key, wanted[key], view.current.values[key] ?? ''));
}

/** The lowest and highest rounds for any PR size. */
export function roundRange(view: WorkStyleView, values: Values): { rounds: Rounds; bySize: boolean } | undefined {
  try {
    if (values[workKeys.rounds]) return { rounds: JSON.parse(values[workKeys.rounds]) as Rounds, bySize: false };
    const tiers = JSON.parse(values[workKeys.tiers] || view.default_rounds) as Tier[];
    const span = (channel: 'cli' | 'hosted') => ({
      minimum: Math.min(...tiers.map((tier) => tier[`${channel}_minimum`])),
      maximum: Math.max(...tiers.map((tier) => tier[`${channel}_maximum`])),
    });
    return { rounds: { cli: span('cli'), hosted: span('hosted') }, bySize: true };
  } catch {
    return undefined;
  }
}
export function roundsText(view: WorkStyleView, values: Values): string {
  const range = roundRange(view, values);
  if (!range) return 'Custom';
  const span = ({ minimum, maximum }: Rounds['cli']) =>
    minimum === maximum ? `${maximum}` : `${minimum} to ${maximum}`;
  return `CLI ${span(range.rounds.cli)}, Hosted ${span(range.rounds.hosted)}${range.bySize ? ', by PR size' : ''}`;
}
export function validRounds({ cli, hosted }: Rounds): boolean {
  return [cli, hosted].every(
    ({ minimum, maximum }) =>
      Number.isInteger(minimum) &&
      Number.isInteger(maximum) &&
      minimum >= 0 &&
      minimum <= maximum &&
      maximum >= 1 &&
      maximum <= 1000,
  );
}
/** Fixed rounds for every PR size, as the two round settings hold them. */
export function roundEdits({ cli, hosted }: Rounds): Values {
  return { [workKeys.rounds]: JSON.stringify({ hosted, cli }), [workKeys.tiers]: '' };
}
