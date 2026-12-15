# Platform status page (SB-57)

The status page for the Sandtrap platform: React + Vite + TypeScript. It reads
`GET /api/status` once per page load and renders the controller's report, or the
cause when the controller cannot be reached. The design is in
`design/`; the data contract is below.

## Data contract

`GET /api/status`, same origin. A 200 response is the controller's report
(`internal/platformstatus/status.go`):

```json
{ "status": "healthy|degraded|unhealthy", "checked_at": "RFC 3339", "controller_version": "v0.14.2",
  "checks": [ { "name": "postgres.connection", "status": "healthy", "critical": true, "latency_ms": 12, "message": "ok" } ] }
```

Anything else is the unreachable state: a non-200 response (the portal sends
`502 {"error":"controller unreachable"}`), a network error, a timeout, or a 200 whose body
is not a report. An unknown `status` value shows as "Unknown"; `checks: null` is zero checks;
a check with an unknown name prefix goes in an "Other" group, last.

The Playwright suite relies on this DOM, so keep it when changing the markup:

* `h1` "Platform status".
* `data-testid="overall-status"` with `data-status="<status>"`, and the label as text.
* `<time datetime="<checked_at exactly as received>">`, and the controller version.
* Groups in the order Controller, Postgres, Kubernetes, Backend, (Other), each label an element
  with `data-testid="group-label"`.
* One `data-testid="check"` element per check with `data-check-name` and `data-status`, showing
  the name, the label, `<latency_ms> ms`, `Critical` only when critical, and the message unless it is `ok`.
* Unreachable: a `role="alert"` containing "Controller unreachable", and no checks.

## Layout

| Path | What it is |
| --- | --- |
| `src/` | The app: `App.tsx` (one fetch per load), `api.ts` (request, timeout, failure causes), `model.ts` (contract, grouping, labels), `StatusPage.tsx`, `ChecksTable.tsx` |
| `test/` | Unit tests (`npm test`) |
| `src/fixtures.check.ts` | Not bundled. `tsc` checks that the e2e fixtures still satisfy the `Report` type |
| `e2e/` | Playwright suite (`tests/`), the Go mock API (`mockapi/`) and its fixtures, and `run.sh` |
| `design/` | The approved design: screenshots of each state, the prototype source (reference only), tokens, notes |
| `embed.go`, `dist/` | `web.Dist`, the built app embedded into the Go binary. Only `dist/.gitkeep` is committed |

## Develop

```bash
cd web
npm ci
npm run dev        # http://localhost:5173, /api proxied to STATUS_API_URL (default http://127.0.0.1:8090)
```

## Lint

```bash
npm run lint       # tsc --noEmit
```

## Build

```bash
npm run build      # tsc --noEmit && vite build, output in dist/
```

`dist/` is git-ignored except `dist/.gitkeep`. The build keeps `.gitkeep` so the
Go embed still compiles on a fresh checkout.

## Test

Unit tests of the status rules in `src/model.ts` run with Node's own test runner, with no extra dependency:

```bash
cd web && npm test        # node --test "test/**/*.test.ts"
```

They need Node 22.18 or newer (CI uses 24). They live in `test/`. `tsc` does not check that folder (it has no Node types); Node strips the types when it runs them.

The browser suite:

```bash
cd web/e2e && npm ci && npx playwright install chromium && cd ..   # prerequisite: once per checkout
e2e/run.sh [port] [mock_port]     # defaults 3000 8090
```

`run.sh` builds the mock and the app (with a 2 s request timeout), serves the app
with `vite preview` (which sends the production CSP headers), runs the Playwright
suite on desktop (1280x900) and mobile (390x844), and stops both processes on exit.
It fails at once if either port is already in use, so stop a dev mock on 8090 first or pass other ports.
CI runs the same script (`.github/workflows/web.yml`). Chromium only.

If Chromium reports missing shared libraries, install them with `npx playwright install-deps chromium`, or point `LD_LIBRARY_PATH` at a local extraction of them.

The mock serves fixtures from `e2e/mockapi/fixtures/` and switches scenario with
`PUT /__scenario/{name}`: `healthy`, `degraded`, `unhealthy`, `other`, `unknown`,
`nullchecks`, `duplicates` (two checks with one name), `mismatch-healthy` and `mismatch-degraded`
(the overall status disagrees with the checks), and the mock-only `unreachable`, `invalid`, `hang`,
`drop` (closes the connection), `huge` (large input), `emptyobject`, `errorbody` and `badchecks`
(200 bodies that are not reports).

## Serving from the portal (SB-56)

The Go portal imports `github.com/sandtrap/platform/web` and serves `web.Dist` at `/`
(`index.html`, `assets/`). It must also serve `/api/status` from the same origin,
because the page's `connect-src 'self'` policy only allows same-origin requests. The
portal should send the same headers that `vite.config.ts` sets for preview:
`Content-Security-Policy: default-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'`,
`X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`.

The binary needs `npm run build` to have run before `go build`, or it serves only
`dist/.gitkeep`, which is an empty page.
