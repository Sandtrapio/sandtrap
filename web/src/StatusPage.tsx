import { type Cause, describeCause, type Result } from './api';
import { ChecksTable } from './ChecksTable';
import { type Report, formatTime, labelOf, summary, toneOf } from './model';

const DOT: Record<string, string> = { healthy: 'dot ok', degraded: 'dot warn', unhealthy: 'dot bad', unknown: 'dot neutral' };

export default function StatusPage({ result }: { result: Result | null }) {
  return (
    <div className="page">
      <header className="site-header">
        <div className="wrap header-inner">
          <div>
            <p className="brand">Sandtrap</p>
            <h1>Platform status</h1>
          </div>
          <a className="refresh" href="/">
            Refresh
          </a>
        </div>
      </header>

      <main className="wrap main">
        {result === null && <p className="muted">Loading status…</p>}
        {result?.kind === 'unreachable' && <Unreachable attemptedAt={result.attemptedAt} cause={result.cause} />}
        {result?.kind === 'report' && <ReportView report={result.report} />}
      </main>
    </div>
  );
}

function Unreachable({ attemptedAt, cause }: { attemptedAt: string; cause: Cause }) {
  const isHttp = cause.type === 'http' || cause.type === 'invalid';
  return (
    <section role="alert" aria-labelledby="error-title" className="card error-card">
      <p className="eyebrow bad-text">Status unknown</p>
      <h2 id="error-title">Controller unreachable</h2>
      <p className="muted prose">
        The portal could not reach the controller, so no check results are available. Nothing below reflects the
        current state of the platform.
      </p>
      <dl className="meta">
        <div>
          <dt>{isHttp ? 'Response' : 'Error'}</dt>
          <dd className="mono">{describeCause(cause)}</dd>
        </div>
        <div>
          <dt>Attempted</dt>
          <dd>
            <time dateTime={attemptedAt}>{formatTime(attemptedAt)}</time>
          </dd>
        </div>
      </dl>
      <p className="retry">
        <a href="/">Refresh</a> <span className="muted">to try again.</span>
      </p>
    </section>
  );
}

function ReportView({ report }: { report: Report }) {
  const tone = toneOf(report.status);
  return (
    <>
      <section
        aria-labelledby="overall-title"
        className={`card banner banner-${tone}`}
        data-testid="overall-status"
        data-status={report.status}
      >
        <h2 id="overall-title" className="sr-only">
          Overall status
        </h2>
        <p className="overall">
          <span className={DOT[tone]} aria-hidden="true" />
          {labelOf(report.status)}
        </p>
        <p className="summary">{summary(report)}</p>
        <dl className="meta muted">
          <div>
            <dt>Checked</dt>
            <dd className="ink">
              <time dateTime={report.checked_at}>{formatTime(report.checked_at)}</time>
            </dd>
          </div>
          <div>
            <dt>Controller</dt>
            <dd className="ink mono">{report.controller_version}</dd>
          </div>
        </dl>
      </section>

      <ChecksTable checks={report.checks ?? []} />
    </>
  );
}
