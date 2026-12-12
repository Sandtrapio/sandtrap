// Source of the Magic Patterns frame "Status Page" (React + Tailwind v4), copied
// for reference only. Tokens are in theme.css. Do not import this file.
import React from 'react'

type Props = Partial<typeof args>

export default function StatusPage(props: Props) {
  const { state, checkedAt, controllerVersion } = { ...args, ...props }
  const unreachable = state === 'unreachable'
  const checks = unreachable ? [] : buildChecks(state)
  const failing = checks.filter((c) => c.status !== 'healthy')
  const overall: Status = failing.some((c) => c.critical)
    ? 'unhealthy'
    : failing.length
      ? 'degraded'
      : 'healthy'

  return (
    <div className="min-h-full bg-page text-ink">
      <header className="border-b border-line bg-surface">
        <div className="mx-auto flex max-w-5xl items-baseline justify-between gap-4 px-4 py-4 sm:px-6">
          <div className="min-w-0">
            <p className="text-sm font-semibold text-muted">Sandtrap</p>
            <h1 className="text-2xl font-semibold tracking-tight">Platform status</h1>
          </div>
          <a
            href="/status"
            className="shrink-0 rounded text-sm font-medium text-ink underline underline-offset-4 hover:text-muted focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ink"
          >
            Refresh
          </a>
        </div>
      </header>

      <main className="mx-auto max-w-5xl px-4 py-6 sm:px-6 sm:py-8">
        {unreachable ? (
          <section
            role="alert"
            aria-labelledby="error-title"
            className="rounded-lg border border-bad-line border-l-8 border-l-bad bg-surface p-5 sm:p-6"
          >
            <p className="text-sm font-semibold text-bad">Status unknown</p>
            <h2 id="error-title" className="mt-1 text-xl font-semibold sm:text-2xl">
              Controller unreachable
            </h2>
            <p className="mt-3 max-w-prose text-muted">
              The portal could not reach the controller, so no check results are available.
              Nothing below reflects the current state of the platform.
            </p>
            <dl className="mt-4 grid gap-x-8 gap-y-1 text-sm sm:flex">
              <div className="flex gap-2">
                <dt className="text-muted">Response</dt>
                <dd className="font-mono">502 · controller unreachable</dd>
              </div>
              <div className="flex gap-2">
                <dt className="text-muted">Attempted</dt>
                <dd>
                  <time dateTime={checkedAt}>{formatTime(checkedAt)}</time>
                </dd>
              </div>
            </dl>
            <p className="mt-5 text-sm">
              <a href="/status" className="font-medium underline underline-offset-4 hover:text-muted">
                Refresh
              </a>{' '}
              <span className="text-muted">to try again.</span>
            </p>
          </section>
        ) : (
          <>
            <section
              aria-labelledby="overall-title"
              className={`rounded-lg border border-l-8 p-5 sm:p-6 ${BANNER[overall]}`}
            >
              <h2 id="overall-title" className="sr-only">
                Overall status
              </h2>
              <p className="text-2xl font-semibold sm:text-3xl">
                <span className={`mr-3 inline-block size-3 rounded-full align-middle ${DOT[overall]}`} aria-hidden="true" />
                {LABEL[overall]}
              </p>
              <p className="mt-2 text-ink">{summary(overall, failing, checks.length)}</p>
              <dl className="mt-4 grid gap-x-8 gap-y-1 text-sm text-muted sm:flex">
                <div className="flex gap-2">
                  <dt>Checked</dt>
                  <dd className="text-ink">
                    <time dateTime={checkedAt}>{formatTime(checkedAt)}</time>
                  </dd>
                </div>
                <div className="flex gap-2">
                  <dt>Controller</dt>
                  <dd className="font-mono text-ink">{controllerVersion}</dd>
                </div>
              </dl>
            </section>

            <section aria-labelledby="checks-title" className="mt-8">
              <h2 id="checks-title" className="text-lg font-semibold">
                Checks
              </h2>
              <table className="mt-3 block w-full border-collapse text-sm md:table">
                <caption className="sr-only">
                  Health checks grouped by component, with status, criticality, latency and message
                </caption>
                <thead className="hidden md:table-header-group">
                  <tr className="border-b border-line text-left text-muted">
                    <th scope="col" className="py-2 pr-4 font-medium">Check</th>
                    <th scope="col" className="w-32 py-2 pr-4 font-medium">Status</th>
                    <th scope="col" className="w-24 py-2 pr-4 text-right font-medium">Latency</th>
                    <th scope="col" className="py-2 font-medium">Message</th>
                  </tr>
                </thead>
                {GROUPS.map((group) => {
                  const rows = checks.filter((c) => c.name.startsWith(group + '.'))
                  const groupFailing = rows.filter((c) => c.status !== 'healthy').length
                  return (
                    <tbody key={group} className="block md:table-row-group">
                      <tr className="block md:table-row">
                        <th scope="rowgroup" colSpan={4} className="block pt-6 pb-2 text-left md:table-cell">
                          <span className="text-base font-semibold capitalize">{group}</span>
                          <span className="ml-2 font-normal text-muted">
                            {groupFailing ? `${groupFailing} of ${rows.length} failing` : `${rows.length} healthy`}
                          </span>
                        </th>
                      </tr>
                      {rows.map((c) => (
                        <CheckRow key={c.name} check={c} />
                      ))}
                    </tbody>
                  )
                })}
              </table>
            </section>
          </>
        )}
      </main>
    </div>
  )
}

function CheckRow({ check }: { check: Check }) {
  const failing = check.status !== 'healthy'
  const rowTone = failing
    ? check.status === 'unhealthy'
      ? 'bg-bad-soft border-l-bad'
      : 'bg-warn-soft border-l-warn'
    : 'bg-surface border-l-transparent'
  return (
    <tr
      className={`mb-2 block rounded-md border border-line border-l-4 px-4 py-3 md:mb-0 md:table-row md:rounded-none md:border-x-0 md:border-t-0 md:border-b md:px-0 md:py-0 ${rowTone}`}
    >
      <td className="block md:table-cell md:py-3 md:pr-4 md:pl-3">
        <span className="font-mono font-medium break-all">{check.name}</span>
        {check.critical && (
          <span className="ml-2 inline-block rounded border border-ink/40 px-1.5 py-px text-xs font-semibold whitespace-nowrap text-ink">
            Critical
          </span>
        )}
      </td>
      <td className="mt-2 flex gap-2 md:mt-0 md:table-cell md:py-3 md:pr-4">
        <span className="w-20 text-muted md:hidden">Status</span>
        <StatusLabel status={check.status} />
      </td>
      <td className="mt-1 flex gap-2 md:mt-0 md:table-cell md:py-3 md:pr-4 md:text-right">
        <span className="w-20 text-muted md:hidden">Latency</span>
        <span className="tabular-nums">{check.latency_ms} ms</span>
      </td>
      <td className={`${failing ? 'mt-1 flex' : 'hidden'} gap-2 md:table-cell md:py-3 md:pr-3`}>
        <span className="w-20 shrink-0 text-muted md:hidden">Message</span>
        {failing ? (
          <span className="min-w-0 font-mono text-xs break-words text-ink sm:text-sm">{check.message}</span>
        ) : (
          <span className="text-muted">
            <span aria-hidden="true">—</span>
            <span className="sr-only">ok</span>
          </span>
        )}
      </td>
    </tr>
  )
}

function StatusLabel({ status }: { status: Status }) {
  const tone =
    status === 'healthy' ? 'text-ok' : status === 'degraded' ? 'text-warn font-semibold' : 'text-bad font-semibold'
  return (
    <span className={`inline-flex items-center gap-2 whitespace-nowrap ${tone}`}>
      <span className={`inline-block size-2 rounded-full ${DOT[status]}`} aria-hidden="true" />
      {LABEL[status]}
    </span>
  )
}

export const args = {
  state: 'healthy',
  checkedAt: '2026-12-07T04:30:00Z',
  controllerVersion: 'v0.14.2',
}

type Status = 'healthy' | 'degraded' | 'unhealthy'

type Check = {
  name: string
  status: Status
  critical: boolean
  latency_ms: number
  message: string
}

const GROUPS = ['controller', 'postgres', 'kubernetes', 'backend']

const LABEL: Record<Status, string> = { healthy: 'Healthy', degraded: 'Degraded', unhealthy: 'Unhealthy' }
const DOT: Record<Status, string> = { healthy: 'bg-ok', degraded: 'bg-warn', unhealthy: 'bg-bad' }
const BANNER: Record<Status, string> = {
  healthy: 'bg-ok-soft border-ok/30 border-l-ok',
  degraded: 'bg-warn-soft border-warn-line border-l-warn',
  unhealthy: 'bg-bad-soft border-bad-line border-l-bad',
}

// The prototype's hard-coded sample data. POCs render /api/status instead.
const BASE_CHECKS: Check[] = [
  { name: 'controller.process', status: 'healthy', critical: true, latency_ms: 1, message: 'ok' },
  { name: 'postgres.connection', status: 'healthy', critical: true, latency_ms: 12, message: 'ok' },
  { name: 'postgres.schema', status: 'healthy', critical: true, latency_ms: 18, message: 'ok' },
  { name: 'kubernetes.api', status: 'healthy', critical: true, latency_ms: 34, message: 'ok' },
  { name: 'kubernetes.postgresql', status: 'healthy', critical: true, latency_ms: 41, message: 'ok' },
  { name: 'kubernetes.loki', status: 'healthy', critical: false, latency_ms: 38, message: 'ok' },
  { name: 'kubernetes.tempo', status: 'healthy', critical: false, latency_ms: 36, message: 'ok' },
  { name: 'kubernetes.prometheus', status: 'healthy', critical: false, latency_ms: 39, message: 'ok' },
  { name: 'kubernetes.otel_collector', status: 'healthy', critical: false, latency_ms: 35, message: 'ok' },
  { name: 'kubernetes.postgresql_backup', status: 'healthy', critical: false, latency_ms: 44, message: 'ok' },
  { name: 'backend.loki', status: 'healthy', critical: false, latency_ms: 58, message: 'ok' },
  { name: 'backend.tempo', status: 'healthy', critical: false, latency_ms: 64, message: 'ok' },
  { name: 'backend.prometheus', status: 'healthy', critical: false, latency_ms: 52, message: 'ok' },
  { name: 'backend.otel_collector', status: 'healthy', critical: false, latency_ms: 23, message: 'ok' },
]

const OVERRIDES: Record<string, Record<string, Partial<Check>>> = {
  degraded: {
    'backend.loki': { status: 'degraded', latency_ms: 87, message: 'GET http://loki-gateway/... returned 503' },
  },
  unhealthy: {
    'postgres.connection': { status: 'unhealthy', latency_ms: 5003, message: 'database connection failed' },
    'postgres.schema': { status: 'unhealthy', latency_ms: 2, message: 'schema migration state unavailable' },
  },
}

function buildChecks(state: string): Check[] {
  const o = OVERRIDES[state] ?? {}
  return BASE_CHECKS.map((c) => ({ ...c, ...o[c.name] }))
}

function summary(overall: Status, failing: Check[], total: number) {
  if (overall === 'healthy') return `All ${total} checks are passing.`
  const names = failing.map((c) => c.name).join(', ')
  const n = failing.length
  const lead = `${n} of ${total} checks ${n === 1 ? 'is' : 'are'} failing: ${names}.`
  return overall === 'unhealthy' ? `${lead} A critical check is failing.` : `${lead} No critical checks are affected.`
}

function formatTime(iso: string) {
  const d = new Date(iso)
  if (isNaN(d.getTime())) return iso
  const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']
  const p = (n: number) => String(n).padStart(2, '0')
  return `${p(d.getUTCDate())} ${months[d.getUTCMonth()]} ${d.getUTCFullYear()}, ${p(d.getUTCHours())}:${p(d.getUTCMinutes())} UTC`
}
