# Contributing

How to work on Sandtrap and, in particular, how to see the pages and test results for a change. For agents, `AGENTS.md` applies as well.

## Making a change

* Branch from `master`. Start commit messages with the Linear issue key, for example `SB-57: add the status page`.
* Open a pull request and fill in `.github/PULL_REQUEST_TEMPLATE.md`. The owner merges.
* Go code: `go build ./... && go vet ./... && go test ./...` before you push.
* Web code (`web/`): see below.

## Seeing the portal pages

There is no hosted preview yet. A pull request does not get its own deployed site until the portal service (SB-56) and its Railway deploy exist. Until then, use one of these:

### 0. The portal binary, in mock mode (SB-56)

One Go binary serves the built page and `/api/status`. No Node server and no mock API are needed.

```bash
(cd web && npm ci && npm run build)       # fills web/dist; without it the portal answers 503 "UI not built"
PORTAL_MOCK=1 PORT=8080 go run ./cmd/sandtrap-portal
```

Open <http://localhost:8080>. Mock data is fake: every `/api/status` answer carries `X-Sandtrap-Mock: 1` and the startup log says so. Pick a state per request with `?scenario=healthy|degraded|unhealthy|unreachable`.

To point it at a controller instead: `CONTROLLER_URL=http://<controller> PORTAL_ACTOR_ID=<actor> go run ./cmd/sandtrap-portal`. There is no production network path from Railway to the controller yet (SB-60). Container image: `docker build -f Dockerfile.portal .`.

### 1. The development server, with mock data

Fastest loop. Hot reload.

```bash
# terminal 1: the mock API on :8090
cd web/e2e && npm ci && go run ./mockapi            # serves GET /api/status
# terminal 2: the page on :5173, /api proxied to the mock
cd web && npm ci && npm run dev
```

Open <http://localhost:5173>. Switch what the page shows by changing the mock's scenario:

```bash
curl -X PUT localhost:8090/__scenario/healthy       # all checks pass
curl -X PUT localhost:8090/__scenario/degraded      # a non-critical backend is down
curl -X PUT localhost:8090/__scenario/unhealthy     # critical probes failing
curl -X PUT localhost:8090/__scenario/other         # a check with an unknown prefix
curl -X PUT localhost:8090/__scenario/unknown       # a status the page doesn't know
curl -X PUT localhost:8090/__scenario/nullchecks    # "checks": null
curl -X PUT localhost:8090/__scenario/unreachable   # controller down (502)
curl -X PUT localhost:8090/__scenario/invalid       # a 200 that isn't JSON
curl -X PUT localhost:8090/__scenario/hang          # never answers in time
```

Reload the page after each switch. The page fetches once per load and does not poll.

To look at a real controller instead, run the dev server with `STATUS_API_URL=http://<controller>` and skip the mock. You need network access to it.

### 2. The production build, as it will be served

This is what the tests run against, with the same security headers (CSP) the portal will send.

```bash
cd web && npm ci && npm run build
STATUS_API_URL=http://127.0.0.1:8090 npx vite preview --port 3000
```

Open <http://localhost:3000>, with the mock running as above.

### 3. On a remote host

If you work over SSH or in a remote bb session, `localhost` is the host, not your machine. Forward the port (`ssh -L 5173:localhost:5173 <host>`), or in bb run `bb connect expose 5173` from the thread and open the link it returns.

## Seeing the test results

### Locally

```bash
cd web/e2e && npm ci && npx playwright install chromium
cd .. && e2e/run.sh                        # builds the mock and the page, runs every check
npx --prefix e2e playwright show-report e2e/playwright-report   # the HTML report
```

`run.sh` serves the page and the mock for you and stops them afterwards. It fails at once if its ports are busy, so stop any dev mock on 8090 first or pass other ports. The suite runs each state on desktop (1280×900) and mobile (390×844), and also checks accessibility (axe), sideways scrolling, console errors and CSP violations.

For a failed test, the report links a screenshot and a trace. Open a trace with:

```bash
npx --prefix e2e playwright show-trace e2e/test-results/<test-folder>/trace.zip
```

If Chromium says it is missing shared libraries and you cannot install them, see "Test" in `web/README.md`.

### In CI

A pull request that changes `web/**` runs the **Web** workflow (`.github/workflows/web.yml`). Open the PR's **Checks** tab, choose **Web / e2e**, and read the log. Whether it passes or fails, the run uploads a `playwright-report` artifact (kept 14 days) at the bottom of the run's summary page. Download it, unzip it, and open `index.html` to see the HTML report, screenshots and traces.

Go changes run the **Test** workflow instead. It does not need Node: `web/dist` holds only `.gitkeep` on a clean checkout and the Go build still passes.

## Changing the page

* The approved design is in `web/design/`. The data contract, and the markup the tests depend on, are in `web/README.md`.
* Keep dependencies to React, Vite and TypeScript until a second page exists. No router, state library, UI kit, CSS framework or date library.
* When you add a state the page must handle, add a fixture in `web/e2e/mockapi/fixtures/` and a test for it.
