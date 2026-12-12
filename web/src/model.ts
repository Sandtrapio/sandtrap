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

const LABELS: Record<string, string> = {
  healthy: 'Healthy',
  degraded: 'Degraded',
  unhealthy: 'Unhealthy',
};

export function labelOf(status: Status): string {
  return LABELS[status] ?? 'Unknown';
}

// The CSS modifier for a status. Unknown values share one neutral style.
export type Tone = 'healthy' | 'degraded' | 'unhealthy' | 'unknown';
const TONES: readonly Tone[] = ['healthy', 'degraded', 'unhealthy'];

export function toneOf(status: Status): Tone {
  return (TONES as readonly string[]).includes(status) ? (status as Tone) : 'unknown';
}

export function groupOf(name: string): string {
  const prefix = name.split('.')[0].toLowerCase();
  return GROUPS.find((g) => g.toLowerCase() === prefix) ?? OTHER;
}

export function summary(report: Report): string {
  const checks = report.checks ?? [];
  if (checks.length === 0) return 'The controller reported no checks.';
  const failing = checks.filter((c) => c.status !== 'healthy');
  if (failing.length === 0) return `All ${checks.length} checks are passing.`;
  const n = failing.length;
  const lead = `${n} of ${checks.length} checks ${n === 1 ? 'is' : 'are'} failing: ${failing.map((c) => c.name).join(', ')}.`;
  const critical = failing.some((c) => c.critical);
  return `${lead} ${critical ? 'A critical check is failing.' : 'No critical checks are affected.'}`;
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

// Parses a 200 body. Returns null when it is not JSON or not an object; anything else is rendered.
export function parseReport(text: string): Report | null {
  let body: unknown;
  try {
    body = JSON.parse(text);
  } catch {
    return null;
  }
  if (!isObject(body)) return null;
  return {
    status: typeof body.status === 'string' ? body.status : '',
    checked_at: typeof body.checked_at === 'string' ? body.checked_at : '',
    controller_version: typeof body.controller_version === 'string' ? body.controller_version : '',
    checks: Array.isArray(body.checks) ? body.checks.filter(isObject).map(toCheck) : null,
  };
}

function toCheck(c: Record<string, unknown>): Check {
  return {
    name: typeof c.name === 'string' ? c.name : '',
    status: typeof c.status === 'string' ? c.status : '',
    critical: c.critical === true,
    latency_ms: typeof c.latency_ms === 'number' ? c.latency_ms : 0,
    message: typeof c.message === 'string' ? c.message : '',
  };
}
