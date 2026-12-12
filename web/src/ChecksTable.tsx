import { type Check, GROUPS, OTHER, groupOf, labelOf, toneOf } from './model';

const DOT: Record<string, string> = { healthy: 'dot ok', degraded: 'dot warn', unhealthy: 'dot bad', unknown: 'dot neutral' };

export function ChecksTable({ checks }: { checks: Check[] }) {
  if (checks.length === 0) {
    return (
      <section aria-labelledby="checks-title" className="checks">
        <h2 id="checks-title">Checks</h2>
        <p className="muted">No checks reported.</p>
      </section>
    );
  }

  // The four known groups always show, in order. "Other" only when something has an unknown prefix.
  const groups = [...GROUPS, OTHER]
    .map((name) => ({ name, rows: checks.filter((c) => groupOf(c.name) === name) }))
    .filter((g, i) => i < GROUPS.length || g.rows.length > 0);

  return (
    <section aria-labelledby="checks-title" className="checks">
      <h2 id="checks-title">Checks</h2>
      <table>
        <caption className="sr-only">Health checks grouped by component, with status, criticality, latency and message</caption>
        <thead>
          <tr>
            <th scope="col">Check</th>
            <th scope="col">Status</th>
            <th scope="col" className="num">
              Latency
            </th>
            <th scope="col">Message</th>
          </tr>
        </thead>
        {groups.map(({ name, rows }) => {
          const failing = rows.filter((c) => c.status !== 'healthy').length;
          return (
            <tbody key={name}>
              <tr className="group-row">
                <th scope="rowgroup" colSpan={4}>
                  <span data-testid="group-label">{name}</span>
                  <span className="muted group-count">
                    {failing ? `${failing} of ${rows.length} failing` : `${rows.length} healthy`}
                  </span>
                </th>
              </tr>
              {rows.map((c, i) => (
                <CheckRow key={`${c.name}-${i}`} check={c} />
              ))}
            </tbody>
          );
        })}
      </table>
    </section>
  );
}

function CheckRow({ check }: { check: Check }) {
  const tone = toneOf(check.status);
  const failing = tone !== 'healthy';
  return (
    <tr
      className={`check check-${tone}`}
      data-testid="check"
      data-check-name={check.name}
      data-status={check.status}
    >
      <td data-label="Check">
        <span className="check-name">{check.name}</span>
        {check.critical && <span className="critical-tag">Critical</span>}
      </td>
      <td data-label="Status">
        <span className={`status status-${tone}`}>
          <span className={DOT[tone]} aria-hidden="true" />
          {labelOf(check.status)}
        </span>
      </td>
      <td data-label="Latency" className="num">
        {check.latency_ms} ms
      </td>
      <td data-label="Message" className={failing ? 'message' : 'message muted'}>
        {failing ? (
          check.message
        ) : (
          <>
            <span aria-hidden="true">—</span>
            <span className="sr-only">ok</span>
          </>
        )}
      </td>
    </tr>
  );
}
