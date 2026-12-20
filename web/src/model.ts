// The /api/status contract (web/README.md) and the rules that turn it into the page.

// Known values, plus any other string: the controller may report values this page does not know.
export type Status = 'healthy' | 'degraded' | 'unhealthy' | (string & {});

export interface Check {
  name: string;
  status: Status;
  critical: boolean;
  latency_ms: number;
  message: string;
}

// `checks` is null when the controller has none to report; render it as zero checks.
export interface Report {
  status: Status;
  checked_at: string;
  controller_version: string;
  checks: Check[] | null;
}

export const GROUPS = ['Controller', 'Postgres', 'Kubernetes', 'Backend'] as const;
export const OTHER = 'Other';

// The CSS modifier for a status. Unknown values share one neutral style.
export type Tone = 'healthy' | 'degraded' | 'unhealthy' | 'unknown';
const TONES: readonly Tone[] = ['healthy', 'degraded', 'unhealthy'];

export function toneOf(status: Status): Tone {
  return (TONES as readonly string[]).includes(status) ? (status as Tone) : 'unknown';
}

const TONE_LABEL: Record<Tone, string> = { healthy: 'Healthy', degraded: 'Degraded', unhealthy: 'Unhealthy', unknown: 'Unknown' };

export function toneLabel(tone: Tone): string {
  return TONE_LABEL[tone];
}

export function labelOf(status: Status): string {
  return toneLabel(toneOf(status));
}

// The dot's class for each tone. Shared by the banner and the check rows.
export const DOT: Record<Tone, string> = { healthy: 'dot ok', degraded: 'dot warn', unhealthy: 'dot bad', unknown: 'dot neutral' };

// Severity order for picking the worse of two tones.
const RANK: Record<Tone, number> = { healthy: 0, unknown: 1, degraded: 2, unhealthy: 3 };

export function worse(a: Tone, b: Tone): Tone {
  return RANK[a] >= RANK[b] ? a : b;
}

// The tone the checks themselves imply: a failing critical check is unhealthy, any other failing check degraded.
export function derivedTone(checks: Check[]): Tone {
  const failing = checks.filter((c) => c.status !== 'healthy');
  if (failing.some((c) => c.critical)) return 'unhealthy';
  return failing.length > 0 ? 'degraded' : 'healthy';
}

// The banner shows the worse of what the controller reported and what its checks imply.
export function shownTone(report: Report): Tone {
  return worse(toneOf(report.status), derivedTone(report.checks ?? []));
}

export function groupOf(name: string): string {
  const prefix = name.split('.')[0].toLowerCase();
  return GROUPS.find((g) => g.toLowerCase() === prefix) ?? OTHER;
}

const MAX_NAMES = 5;

export function summary(report: Report): string {
  const checks = report.checks ?? [];
  if (checks.length === 0) return 'The controller reported no checks.';
  const failing = checks.filter((c) => c.status !== 'healthy');
  if (failing.length === 0) return `All ${checks.length} checks are passing.`;
  const n = failing.length;
  const names = failing.slice(0, MAX_NAMES).map((c) => c.name);
  const more = n - names.length;
  const list = `${names.join(', ')}${more > 0 ? `, …and ${more} more` : ''}`;
  const lead = `${n} of ${checks.length} checks ${n === 1 ? 'is' : 'are'} failing: ${list}.`;
  const critical = failing.some((c) => c.critical);
  return `${lead} ${critical ? 'A critical check is failing.' : 'No critical checks are affected.'}`;
}

const MESSAGE_MAX = 500;

// Shortens text to MESSAGE_MAX characters (code points), with an ellipsis when it was cut.
export function clip(text: string): string {
  const chars = [...text];
  return chars.length > MESSAGE_MAX ? `${chars.slice(0, MESSAGE_MAX).join('')}…` : text;
}

// Renders as "07 Dec 2026, 04:30 UTC". Falls back to the raw string if unparseable.
export function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  const p = (n: number) => String(n).padStart(2, '0');
  return `${p(d.getUTCDate())} ${months[d.getUTCMonth()]} ${d.getUTCFullYear()}, ${p(d.getUTCHours())}:${p(d.getUTCMinutes())} UTC`;
}

function isObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

// Parses a 200 body. Returns null unless the body is a status report: see web/README.md.
// controller_version stays lenient; everything the page renders from is checked here.
export function parseReport(text: string): Report | null {
  let body: unknown;
  try {
    body = JSON.parse(text);
  } catch {
    return null;
  }
  if (!isObject(body)) return null;
  if (typeof body.status !== 'string') return null;
  if (typeof body.checked_at !== 'string' || Number.isNaN(Date.parse(body.checked_at))) return null;
  if (!('checks' in body)) return null;
  const raw = body.checks;
  if (raw !== null && !Array.isArray(raw)) return null;
  if (raw !== null && !raw.every((c) => isObject(c) && typeof c.name === 'string')) return null;
  return {
    status: body.status,
    checked_at: body.checked_at,
    controller_version: typeof body.controller_version === 'string' ? body.controller_version : '',
    checks: raw === null ? null : (raw as Record<string, unknown>[]).map(toCheck),
  };
}

function toCheck(c: Record<string, unknown>): Check {
  return {
    name: c.name as string,
    status: typeof c.status === 'string' ? c.status : '',
    critical: c.critical === true,
    latency_ms: typeof c.latency_ms === 'number' ? c.latency_ms : 0,
    message: typeof c.message === 'string' ? c.message : '',
  };
}
