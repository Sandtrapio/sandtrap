// Not part of the app bundle. tsc checks that the e2e fixtures still satisfy the Report type,
// so the fixtures and the page's data contract cannot drift apart without `npm run build` failing.
import type { Report } from './model';
import degraded from '../e2e/mockapi/fixtures/degraded.json';
import healthy from '../e2e/mockapi/fixtures/healthy.json';
import nullchecks from '../e2e/mockapi/fixtures/nullchecks.json';
import other from '../e2e/mockapi/fixtures/other.json';
import unhealthy from '../e2e/mockapi/fixtures/unhealthy.json';
import unknown from '../e2e/mockapi/fixtures/unknown.json';

export const fixtures = [healthy, degraded, unhealthy, other, unknown, nullchecks] satisfies Report[];
