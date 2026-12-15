// Unit tests of the rules that turn the /api/status answer into the page (web/README.md, "Data contract").
// Run by `npm test` with Node's own test runner, which strips the types itself.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { groupOf, labelOf, parseReport, shownTone, summary } from '../src/model.ts';

const answer = (body: object) => parseReport(JSON.stringify({ checked_at: '2026-12-07T04:30:00Z', ...body }));

test('a failing critical check outranks a report that says healthy', () => {
  const report = answer({
    status: 'healthy',
    checks: [{ name: 'postgres.connection', status: 'unhealthy', critical: true }],
  });
  assert.ok(report);
  assert.equal(shownTone(report), 'unhealthy');
});

test('a status or check prefix the page does not know still has a place on it', () => {
  assert.equal(labelOf('rebooting'), 'Unknown');
  assert.equal(groupOf('redis.ping'), 'Other');
  assert.equal(groupOf('postgres.connection'), 'Postgres');
});

test('checks: null is a report with zero checks', () => {
  const report = answer({ status: 'healthy', checks: null });
  assert.ok(report);
  assert.equal(summary(report), 'The controller reported no checks.');
});

test('a 200 body that is not a report is rejected', () => {
  assert.equal(parseReport('<html>Bad gateway</html>'), null);
  assert.equal(parseReport('{"error":"controller unreachable"}'), null);
  assert.equal(answer({ status: 'healthy', checks: [{ status: 'healthy' }] }), null);
});

test('a report that says unhealthy stays unhealthy when its checks all pass', () => {
  const report = answer({
    status: 'unhealthy',
    checks: [{ name: 'postgres.connection', status: 'healthy', critical: true }],
  });
  assert.ok(report);
  assert.equal(shownTone(report), 'unhealthy');
});
