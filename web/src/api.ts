import { type Report, parseReport } from './model';

// Timeout for the status request, in milliseconds. The e2e build sets it to 2000.
// Anything that is not a finite number above zero falls back to 15 s.
export function parseTimeout(raw: string | undefined): number {
  const ms = Number(raw ?? 15000);
  return Number.isFinite(ms) && ms > 0 ? ms : 15000;
}
export const TIMEOUT_MS = parseTimeout(import.meta.env.VITE_STATUS_TIMEOUT_MS);

export type Cause =
  | { type: 'http'; status: number; detail?: string }
  | { type: 'network' }
  | { type: 'timeout' }
  | { type: 'invalid'; status: number };

export type Result =
  | { kind: 'report'; report: Report }
  | { kind: 'unreachable'; attemptedAt: string; cause: Cause };

// Fetches once per page load. Any failure to get a usable report is "unreachable", with its cause.
export async function fetchStatus(): Promise<Result> {
  const attemptedAt = new Date().toISOString();
  const unreachable = (cause: Cause): Result => ({ kind: 'unreachable', attemptedAt, cause });
  try {
    const res = await fetch('/api/status', { cache: 'no-store', signal: AbortSignal.timeout(TIMEOUT_MS) });
    const text = await res.text();
    if (!res.ok) return unreachable({ type: 'http', status: res.status, detail: errorDetail(text) });
    const report = parseReport(text);
    if (!report) return unreachable({ type: 'invalid', status: res.status });
    return { kind: 'report', report };
  } catch (err) {
    if ((err as { name?: string } | null)?.name === 'TimeoutError') return unreachable({ type: 'timeout' });
    return unreachable({ type: 'network' });
  }
}

// The controller's error text, if the error body has one (for example {"error":"controller unreachable"}).
function errorDetail(text: string): string | undefined {
  try {
    const body: unknown = JSON.parse(text);
    if (typeof body === 'object' && body !== null && typeof (body as { error?: unknown }).error === 'string') {
      return (body as { error: string }).error.slice(0, 200);
    }
  } catch {
    /* not JSON: no detail */
  }
  return undefined;
}

// The one-line cause shown in the unreachable state.
export function describeCause(cause: Cause): string {
  switch (cause.type) {
    case 'http':
      return `${cause.status}${cause.detail ? ` · ${cause.detail}` : ''}`;
    case 'invalid':
      return `${cause.status} · body is not a status report`;
    case 'network':
      return 'No response';
    case 'timeout':
      return `Timed out after ${TIMEOUT_MS / 1000} s`;
  }
}
