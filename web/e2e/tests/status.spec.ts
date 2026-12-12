import { test as base, expect, Page, TestInfo } from '@playwright/test';
import AxeBuilder from '@axe-core/playwright';
import healthy from '../mockapi/fixtures/healthy.json';
import degraded from '../mockapi/fixtures/degraded.json';
import unhealthy from '../mockapi/fixtures/unhealthy.json';
import other from '../mockapi/fixtures/other.json';
import unknown from '../mockapi/fixtures/unknown.json';
import nullchecks from '../mockapi/fixtures/nullchecks.json';
import duplicates from '../mockapi/fixtures/duplicates.json';

const MOCK_URL = process.env.MOCK_URL ?? 'http://127.0.0.1:8090';
type Report = { status: string; checks: { name: string; status: string; critical: boolean; latency_ms: number; message: string }[] | null; checked_at: string; controller_version: string };
const LABELS: Record<string, string> = { healthy: 'Healthy', degraded: 'Degraded', unhealthy: 'Unhealthy' };
const labelOf = (s: string) => LABELS[s] ?? 'Unknown';
const KNOWN_GROUPS = ['Controller', 'Postgres', 'Kubernetes', 'Backend'];
const DOT_CLASS: Record<string, string> = { healthy: 'dot ok', degraded: 'dot warn', unhealthy: 'dot bad' };

// Fails a test on any CSP violation or browser error. The only allowed error is the
// "Failed to load resource" that a non-200 /api/status logs, and only where a test opts in.
type Options = { allowStatusLoadError: boolean };
const test = base.extend<Options & { guard: void }>({
  allowStatusLoadError: [false, { option: true }],
  guard: [
    async ({ page, allowStatusLoadError }, use) => {
      const problems: string[] = [];
      await page.exposeBinding('reportCspViolation', (_src, v: { directive: string; uri: string }) => {
        problems.push(`securitypolicyviolation: ${v.directive} ${v.uri}`);
      });
      await page.addInitScript(() => {
        document.addEventListener('securitypolicyviolation', (e) => {
          (window as unknown as { reportCspViolation: (v: object) => void }).reportCspViolation({
            directive: e.violatedDirective,
            uri: e.blockedURI,
          });
        });
      });
      page.on('console', (msg) => {
        if (msg.type() !== 'error') return;
        const text = msg.text();
        const url = msg.location().url;
        if (allowStatusLoadError && text.includes('Failed to load resource') && (url === '' || url.endsWith('/api/status'))) return;
        problems.push(`console error: ${text}`);
      });
      page.on('pageerror', (err) => problems.push(`page error: ${err.message}`));
      await use();
      expect(problems, 'browser errors and CSP violations').toEqual([]);
    },
    { auto: true },
  ],
});

async function open(page: Page, scenario: string) {
  const res = await page.request.put(`${MOCK_URL}/__scenario/${scenario}`);
  expect(res.ok(), `mock scenario ${scenario}`).toBeTruthy();
  await page.goto('/');
  await expect(page.getByRole('heading', { level: 1 })).toContainText('Platform status');
}

async function noSeriousA11yViolations(page: Page) {
  const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze();
  const bad = violations.filter((v) => v.impact === 'serious' || v.impact === 'critical');
  expect(bad.map((v) => `${v.id}: ${v.help}`)).toEqual([]);
}

async function noHorizontalScroll(page: Page) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(overflow, 'page must not scroll sideways').toBeLessThanOrEqual(0);
}

async function rendersReport(page: Page, report: Report, project: TestInfo['project']) {
  const overall = page.getByTestId('overall-status');
  await expect(overall).toHaveAttribute('data-status', report.status);
  await expect(overall).toContainText(labelOf(report.status));
  await expect(page.getByText(report.controller_version)).toBeVisible();
  await expect(page.locator(`time[datetime="${report.checked_at}"]`).first()).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(0);

  const checks = report.checks ?? [];
  if (checks.length === 0) {
    await expect(page.getByTestId('check')).toHaveCount(0);
    await expect(page.getByTestId('group-label')).toHaveCount(0);
    await expect(page.getByText('No checks reported.')).toBeVisible();
    return;
  }

  const groups = [...KNOWN_GROUPS];
  if (checks.some((c) => !KNOWN_GROUPS.some((g) => c.name.toLowerCase().startsWith(g.toLowerCase() + '.')))) groups.push('Other');
  await expect(page.getByTestId('group-label')).toHaveText(groups);

  await expect(page.getByTestId('check')).toHaveCount(checks.length);
  for (const c of checks) {
    const row = page.locator(`[data-testid="check"][data-check-name="${c.name}"]`);
    await expect(row).toHaveAttribute('data-status', c.status);
    await expect(row).toContainText(c.name);
    await expect(row).toContainText(labelOf(c.status));
    await expect(row).toContainText(`${c.latency_ms} ms`);
    if (c.critical) await expect(row).toContainText('Critical');
    else await expect(row).not.toContainText('Critical');
    if (c.message !== 'ok') await expect(row).toContainText(c.message);

    // Narrow screens drop the message row for healthy checks; desktop keeps it.
    const message = row.locator('td[data-label="Message"]');
    if (project.name === 'mobile' && c.status === 'healthy') await expect(message).toBeHidden();
    else await expect(message).toBeVisible();
  }

  if (project.name === 'desktop') {
    // On desktop the Critical tag sits on the same line as the check name.
    for (const c of checks.filter((c) => c.critical)) {
      const row = page.locator(`[data-testid="check"][data-check-name="${c.name}"]`);
      const name = await row.locator('.check-name').boundingBox();
      const tag = await row.locator('.critical-tag').boundingBox();
      expect(name && tag, `boxes for ${c.name}`).toBeTruthy();
      expect(Math.abs(tag!.y - name!.y), `Critical tag on the name line for ${c.name}`).toBeLessThan(name!.height);
    }
  }
}

test.describe('report states', () => {
  for (const [scenario, report] of [
    ['healthy', healthy],
    ['degraded', degraded],
    ['unhealthy', unhealthy],
  ] as const) {
    test(`${scenario}: renders the report`, async ({ page }, testInfo) => {
      await open(page, scenario);
      await rendersReport(page, report, testInfo.project);
      await noHorizontalScroll(page);
      await noSeriousA11yViolations(page);
    });
  }

  test('other: unknown prefixes go under Other, last', async ({ page }, testInfo) => {
    await open(page, 'other');
    await rendersReport(page, other, testInfo.project);
    await expect(page.getByTestId('group-label').last()).toHaveText('Other');
    const otherGroup = page.locator('tbody', { has: page.getByTestId('group-label').filter({ hasText: 'Other' }) });
    await expect(otherGroup.locator('[data-check-name="telemetry.exporter"]')).toHaveCount(1);
    await noHorizontalScroll(page);
    await noSeriousA11yViolations(page);
  });

  test('unknown: a status this page does not know is labelled Unknown', async ({ page }, testInfo) => {
    await open(page, 'unknown');
    await rendersReport(page, unknown, testInfo.project);
    const row = page.locator('[data-testid="check"][data-check-name="backend.loki"]');
    await expect(row).toHaveAttribute('data-status', 'stale');
    await expect(row.locator('.status')).toHaveText('Unknown');
    await noHorizontalScroll(page);
    await noSeriousA11yViolations(page);
  });

  test('nullchecks: null checks render as zero checks, with no alert', async ({ page }, testInfo) => {
    await open(page, 'nullchecks');
    await rendersReport(page, nullchecks as Report, testInfo.project);
    await expect(page.getByTestId('overall-status')).toHaveAttribute('data-status', 'healthy');
    await noHorizontalScroll(page);
    await noSeriousA11yViolations(page);
  });
});

test.describe('error states', () => {
  test.use({ allowStatusLoadError: true });

  test('unreachable: shows the cause and no stale checks', async ({ page }) => {
    await open(page, 'healthy');
    await open(page, 'unreachable');
    const alert = page.getByRole('alert');
    await expect(alert).toContainText('Controller unreachable');
    await expect(alert).toContainText('502 · controller unreachable');
    await expect(alert).not.toContainText('Response Response');
    await expect(alert).toContainText('controller unreachable');
    await expect(page.getByTestId('check')).toHaveCount(0);
    await expect(page.locator('[data-testid="overall-status"][data-status]')).toHaveCount(0);
    await noHorizontalScroll(page);
    await noSeriousA11yViolations(page);
  });

  test('invalid: a 200 with a body that is not JSON is an error, not a report', async ({ page }) => {
    await open(page, 'invalid');
    const alert = page.getByRole('alert');
    await expect(alert).toContainText('Controller unreachable');
    await expect(alert).toContainText('200 · body is not a status report');
    await expect(alert).not.toContainText('Response Response');
    await expect(page.getByTestId('check')).toHaveCount(0);
    await expect(page.locator('[data-testid="overall-status"][data-status]')).toHaveCount(0);
    await noHorizontalScroll(page);
    await noSeriousA11yViolations(page);
  });

  test('hang: a request that takes too long times out with the cause', async ({ page }, testInfo) => {
    test.skip(testInfo.project.name !== 'desktop', 'the timeout is covered once, on desktop');
    await open(page, 'hang');
    const alert = page.getByRole('alert');
    await expect(alert).toContainText('Controller unreachable');
    await expect(alert).toContainText('Timed out');
    await expect(page.getByTestId('check')).toHaveCount(0);
    await noHorizontalScroll(page);
  });
});

test.describe('summary and tone', () => {
  test('healthy: the summary says every check passes', async ({ page }) => {
    await open(page, 'healthy');
    await expect(page.locator('.summary')).toHaveText('All 14 checks are passing.');
  });

  test('degraded: the summary names the failing check and says no critical check is affected', async ({ page }) => {
    await open(page, 'degraded');
    await expect(page.locator('.summary')).toHaveText(
      '1 of 14 checks is failing: backend.loki. No critical checks are affected.',
    );
  });

  test('unhealthy: the summary names the failing checks and says a critical check is failing', async ({ page }) => {
    await open(page, 'unhealthy');
    await expect(page.locator('.summary')).toHaveText(
      '2 of 14 checks are failing: postgres.connection, postgres.schema. A critical check is failing.',
    );
  });

  for (const tone of ['healthy', 'degraded', 'unhealthy'] as const) {
    test(`${tone}: the banner, its dot and the failing rows carry the ${tone} tone`, async ({ page }) => {
      await open(page, tone);
      const banner = page.getByTestId('overall-status');
      await expect(banner).toHaveClass(`card banner banner-${tone}`);
      await expect(banner.locator('.dot')).toHaveClass(DOT_CLASS[tone]);
      const failing = page.locator('[data-testid="check"]:not([data-status="healthy"])');
      const count = await failing.count();
      for (let i = 0; i < count; i++) {
        await expect(failing.nth(i)).toHaveClass(new RegExp(`\\bcheck-${tone}\\b`));
        await expect(failing.nth(i).locator(`.status-${tone}`)).toHaveCount(1);
      }
    });
  }

  test('a consistent report shows no mismatch line', async ({ page }) => {
    await open(page, 'healthy');
    await expect(page.getByTestId('status-mismatch')).toHaveCount(0);
  });
});

test.describe('groups', () => {
  test('degraded: the Backend group counts its failing checks', async ({ page }) => {
    await open(page, 'degraded');
    const backend = page.locator('tbody', { has: page.getByTestId('group-label').filter({ hasText: /^Backend$/ }) });
    await expect(backend.locator('.group-count')).toHaveText('1 of 4 failing');
  });

  test('healthy: the Controller group counts its healthy checks', async ({ page }) => {
    await open(page, 'healthy');
    const controller = page.locator('tbody', { has: page.getByTestId('group-label').filter({ hasText: /^Controller$/ }) });
    await expect(controller.locator('.group-count')).toHaveText('1 healthy');
  });

  test('the group header reads as one name, "Controller 1 healthy"', async ({ page }) => {
    await open(page, 'healthy');
    await expect(page.getByRole('rowheader', { name: 'Controller 1 healthy' })).toBeVisible();
  });
});

test.describe('refresh', () => {
  test('Refresh reloads the same URL and shows the new scenario', async ({ page }) => {
    await open(page, 'healthy');
    await page.goto('/?probe=refresh');
    const banner = page.getByTestId('overall-status');
    await expect(banner).toHaveAttribute('data-status', 'healthy');

    const res = await page.request.put(`${MOCK_URL}/__scenario/unhealthy`);
    expect(res.ok()).toBeTruthy();
    await page.getByRole('link', { name: 'Refresh' }).first().click();

    await expect(banner).toHaveAttribute('data-status', 'unhealthy');
    await expect(banner).toContainText('Unhealthy');
    await expect(page.locator('[data-testid="overall-status"][data-status="healthy"]')).toHaveCount(0);
    expect(new URL(page.url()).pathname).toBe('/');
    expect(new URL(page.url()).searchParams.get('probe')).toBe('refresh');
  });

  test.describe('when the controller is then unreachable', () => {
    test.use({ allowStatusLoadError: true });

    test('Refresh shows the alert and no checks', async ({ page }) => {
      await open(page, 'healthy');
      const res = await page.request.put(`${MOCK_URL}/__scenario/unreachable`);
      expect(res.ok()).toBeTruthy();
      await page.getByRole('link', { name: 'Refresh' }).first().click();
      await expect(page.getByRole('alert')).toContainText('Controller unreachable');
      await expect(page.getByTestId('check')).toHaveCount(0);
      await expect(page.locator('[data-testid="overall-status"]')).toHaveCount(0);
    });
  });
});

test.describe('duplicate names and mismatched statuses', () => {
  test('duplicates: two checks with one name both render', async ({ page }, testInfo) => {
    await open(page, 'duplicates');
    const rows = page.locator('[data-testid="check"][data-check-name="backend.loki"]');
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0).locator('.status')).toHaveText('Healthy');
    await expect(rows.nth(1).locator('.status')).toHaveText('Degraded');
    await expect(page.getByTestId('check')).toHaveCount(duplicates.checks.length);
    await expect(page.locator('.summary')).toHaveText(
      `1 of ${duplicates.checks.length} checks is failing: backend.loki. No critical checks are affected.`,
    );
    await noHorizontalScroll(page);
    await noSeriousA11yViolations(page);
  });

  test('mismatch-healthy: the controller said healthy but a critical check fails, so the banner shows Unhealthy', async ({ page }) => {
    await open(page, 'mismatch-healthy');
    const banner = page.getByTestId('overall-status');
    await expect(banner).toHaveAttribute('data-status', 'healthy');
    await expect(banner).toHaveClass('card banner banner-unhealthy');
    await expect(banner.locator('.dot')).toHaveClass('dot bad');
    await expect(banner.locator('.overall')).toHaveText('Unhealthy');
    await expect(page.getByTestId('status-mismatch')).toHaveText('The controller reported Healthy, but its checks show Unhealthy.');
    await expect(page.locator('.summary')).toHaveText(
      '1 of 14 checks is failing: postgres.connection. A critical check is failing.',
    );
    await noHorizontalScroll(page);
    await noSeriousA11yViolations(page);
  });

  test('mismatch-degraded: the controller said degraded but every check passes, so the banner shows Degraded', async ({ page }) => {
    await open(page, 'mismatch-degraded');
    const banner = page.getByTestId('overall-status');
    await expect(banner).toHaveAttribute('data-status', 'degraded');
    await expect(banner).toHaveClass('card banner banner-degraded');
    await expect(banner.locator('.overall')).toHaveText('Degraded');
    await expect(page.locator('.summary')).toHaveText('All 14 checks are passing.');
    // The banner keeps the reported tone, but the page says its checks disagree.
    await expect(page.getByTestId('status-mismatch')).toHaveText('The controller reported Degraded, but its checks show Healthy.');
    await noHorizontalScroll(page);
    await noSeriousA11yViolations(page);
  });
});

test.describe('malformed 200 bodies', () => {
  for (const scenario of ['emptyobject', 'errorbody', 'badchecks']) {
    test(`${scenario}: a 200 that is not a status report is unreachable, with no checks`, async ({ page }) => {
      await open(page, scenario);
      const alert = page.getByRole('alert');
      await expect(alert).toContainText('Controller unreachable');
      await expect(alert).toContainText('200 · body is not a status report');
      await expect(page.getByTestId('check')).toHaveCount(0);
      await expect(page.locator('[data-testid="overall-status"]')).toHaveCount(0);
      await noHorizontalScroll(page);
      await noSeriousA11yViolations(page);
    });
  }
});

test.describe('network error', () => {
  test.use({ allowStatusLoadError: true });

  test('a request that fails at the network level shows No response', async ({ page }) => {
    await page.route('**/api/status', (route) => route.abort('connectionreset'));
    await page.goto('/');
    const alert = page.getByRole('alert');
    await expect(alert).toContainText('Controller unreachable');
    await expect(alert).toContainText('No response');
    await expect(page.getByTestId('check')).toHaveCount(0);
    await noHorizontalScroll(page);
  });

  // The preview server proxies /api, so a controller that drops the connection reaches the
  // browser as the proxy's 502 with no body, not as a network error.
  test('drop: a connection closed by the controller reaches the page as the proxy 502', async ({ page }) => {
    await open(page, 'drop');
    const alert = page.getByRole('alert');
    await expect(alert).toContainText('Controller unreachable');
    await expect(alert).toContainText('502');
    await expect(page.getByTestId('check')).toHaveCount(0);
    await noHorizontalScroll(page);
  });
});

test.describe('large input', () => {
  test('huge: a 100,000-character message, a 300-character name and 700 failing checks stay inside the page', async ({ page }) => {
    await open(page, 'huge');
    await expect(page.getByTestId('check')).toHaveCount(702);
    const summary = page.locator('.summary');
    await expect(summary).toContainText('702 of 702 checks are failing');
    await expect(summary).toContainText('…and');
    await expect(summary).toContainText('more');
    const message = page.locator('[data-check-name="backend.long-message"] td[data-label="Message"]');
    const text = (await message.textContent()) ?? '';
    expect(text.length, 'message is cut to 500 characters and an ellipsis').toBeLessThanOrEqual(501);
    await noHorizontalScroll(page);
  });
});
