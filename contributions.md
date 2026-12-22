# Contributing

How to work on Sandtrap: branching and PR conventions, what CI runs and requires, and how to see the pages and test results for a change. For agents, `AGENTS.md` applies as well. Product/ops procedures (bring-up, backups, telemetry) stay in the [Maintainer Runbook](docs/operations/Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md); this file is everything about getting a change merged.

## Making a change

* Branch from `main`. Start commit messages with the Linear issue key, for example `SB-57: add the status page`.
* Open a pull request and fill in `.github/PULL_REQUEST_TEMPLATE.md`. The owner merges.
* Go code: `./test-local.sh build unit` before you push (add the other jobs your change touches). CI does not run until the pull request is marked ready, so [the local runner](#running-ci-locally) is the check between review rounds.
* Web code (`web/`): see below.

## Branch and PR conventions

Goals: keep `main` always green and linear enough to bisect, keep parallel PRs cheap to rebase and review, and prefer one concern per PR so agents and humans can serialize merges safely.

| Kind | Pattern | Notes |
| --- | --- | --- |
| Cursor agents | `cursor/<short-topic>-xxxx` | One agent task → one branch → one PR |
| Other agents | `codex/<short-topic>` (or similar) | Same rule: no multi-topic dumps |
| Human features | `feature/<short-topic>` | Prefer small vertical slices |
| Chores | `chore/<short-topic>` | Docs, skills, repo hygiene |

* Open as **draft**. A draft runs no CI job. Mark it ready when the reviewer accepts; that starts CI (see [Review loop](#review-loop)).
* Prefer **squash merge** into `main` (repo setting once enabled).
* After merge, delete the head branch (enable "Automatically delete head branches").
* Do not force-push `main`. Rewrite agent feature branches only when updating against `main`.

### Parallel PR rules

1. **Non-overlapping paths first.** Docs/skills can land beside code PRs when they do not touch the same files.
2. **After every merge to `main`,** update remaining open PRs (`Update branch` / rebase) before merging the next one.
3. **Dependent work:** open PR B against PR A's branch (stacked). After A merges, retarget B to `main` and rebase.
4. **One writer per hot path.** Do not start a second agent on `internal/`, `migrations/`, or `infra/` while another PR already owns those paths unless the second is explicitly stacked or narrowly scoped.
5. **Conflict ownership.** Whoever merges first owns telling the other PR to rebase; do not merge a stale PR. Nothing enforces "up to date with main" today.

### Labels

Create these under **Issues → Labels** (once). Use them on every PR:

| Label | Use |
| --- | --- |
| `area:docs` | Docs, README, skills |
| `area:cli` | `cmd/`, CLI UX |
| `area:controller` | Controller / lifecycle / Kubernetes glue |
| `area:infra` | OpenTofu, Helm, deploy manifests |
| `area:db` | Migrations, roles, Postgres contracts |
| `area:ci` | Workflows, repo process |
| `risk:migration` | Schema or privilege changes |
| `risk:host` | Host bootstrap, K3s, backup/restore |
| `blocked` | Waiting on another PR, decision, or environment |
| `ready` | CI green, conflicts resolved, OK to squash-merge |

### Maintainer checklist before merging

1. PR template filled (scope, coordination, tests, risk).
2. Labels set; `blocked` cleared.
3. Every job green on the current head commit, including the ones GitHub does not require (see [Continuous integration](#continuous-integration)).
4. Branch up to date with `main` (not enforced; check by hand).
5. No unresolved review threads.
6. Squash-merge; confirm head branch deleted.

### Stale branch cleanup

Merged PR heads should disappear automatically once "delete head branches" is enabled. Periodically:

```bash
git fetch --prune origin
git branch -r --merged origin/main
```

For squash-merged agent branches that linger, delete by name after confirming the PR is merged:

```bash
git push origin --delete <branch>
```

### GitHub Settings (manual, owner only)

Agents cannot change repository Settings with the usual integration token. Apply these in the GitHub UI on `Sandtrapio/sandtrap`.

**Settings → General → Pull Requests**

| Setting | Value |
| --- | --- |
| Allow merge commits | Off (optional but preferred) |
| Allow squash merging | On — default title: PR title |
| Allow rebase merging | Off (optional but preferred) |
| Always suggest updating pull request branches | On |
| Allow auto-merge | On |
| Automatically delete head branches | On |

**Settings → Branches → Add branch protection rule**, branch name pattern `main`. This is the intended gate and is **not in place** (see [what a green pull request guarantees](#what-a-green-pull-request-does-and-does-not-guarantee)):

* Require a pull request before merging: **On** (required approvals: 0 while solo)
* Require status checks to pass before merging: **On**, require branches up to date, status checks `test` (the one job of `test.yml`, see [CI](#running-ci-locally)), `ci / lint` and `web / unit-test` (open any PR once so the checks appear in the search box, then add them here)
* Require conversation resolution before merging: **On**
* Allow force pushes: **Off**; Allow deletions: **Off**

The repository has a `Main` ruleset (checked via the GitHub API on 2026-12-20, after the org move), but its enforcement is currently **disabled** — the same requirements can be added there and switched on instead of a classic branch protection rule.

Optional later: path-based rules and bypass lists, CODEOWNERS (once a second human reviewer exists), Environments (real deploy workflows needing approval gates), signed commits / linear history.

## Continuous integration

CI runs when a pull request is ready for review: when it is marked ready, and again on every push to it or reopen while it stays ready. Each workflow keeps one active run per pull request, so a newer event cancels the run still going. Every job skips on a draft. Converting a ready pull request back to draft starts a run whose jobs all skip, which cancels the one in progress. Push and manual runs are never cancelled or replaced while pending: each has a concurrency group of its own. So they can run side by side, and of two manual `pipeline` runs on `main` the one that finishes last decides `latest`. Every workflow also runs on push to `main` (the web ones only for matching paths).

### What a green pull request does and does not guarantee

Checked against the GitHub API on 2026-12-19, before the org move to `Sandtrapio`. At that time, the only enforcement was the ruleset **Main protection** on `master`; there was no classic branch protection, and that old ruleset is what the bullets below describe.

As of 2026-12-20, after the move, the repository has a ruleset named `Main` (id `30086288`) whose **enforcement is disabled** — nothing currently stops a direct push or an unreviewed merge to `main`. Even switched on, its configured rules (checked directly against `GET /repos/Sandtrapio/sandtrap/rulesets/30086288`) are only `deletion` and `non_fast_forward` (blocks deleting or force-pushing `main`) and a `pull_request` rule with `required_approving_review_count: 0` and no status-check rule at all — it would require a PR to exist, but not a review or a single green check.

The bullets below are **historical**: what the old, now-deleted `master`'s ruleset actually enforced as of the 2026-12-19 check, before the org move. They are neither the current state (weaker, see above) nor the intended target (the **Settings → Branches** list two sections up, which nothing on the repository implements today, enabled or not):

* A change reached `master` only through a pull request with 1 approving review. Nobody could bypass that, and force pushes and deletion were refused.
* It required `ci / build`, `ci / lint`, `ci / unit-test` and `security / dependencies`, `security / secrets`, `security / iac`. `ci / unit-test` is switched off in `pipeline.yml`, and the dependency scan is off by default in `@v1`, so those two reported as skipped, which satisfied the requirement.
* **No `Test` or web job was required.** A red `unit` or `postgres-integration` check did not block the merge button.
* **An up-to-date branch was not required.** `master` could move after a green run, with the merged combination then never tested.
* **Resolved review threads were not required.**

None of this currently applies: check by hand that every job is green on the current head commit and that the branch is up to date before merging. The run on push to `main` catches what gets through, after the merge; it does not prevent it. Getting back to even this old level of enforcement — let alone the stronger target two sections up — needs the `Main` ruleset (or a classic branch protection rule, if this GitHub plan still offers one post-move; confirm in Settings) actually turned on, with real required checks and a review count configured.

### Review loop

Between rounds the agents run the tests; hosted CI is the clean-checkout run at the end.

1. Open every pull request as a draft.
2. Each round, the implementer runs [the local runner](#running-ci-locally) before handing off, and the reviewer runs it again in its own checkout of the commit under review.
3. When the reviewer accepts, mark the pull request ready. That starts CI.
4. Convert the pull request back to draft before pushing any fix, including a fix for a red CI run.

### Running CI locally

> **Warning: the integration tests destroy data.** They run `DROP SCHEMA public CASCADE` and delete rows in whatever database `SANDTRAP_TEST_POSTGRES` names. Never point it at a database you want to keep, and do not export it in a shell you work in: a plain `go test ./...` would then run them too. Use the runner.

```bash
./test-local.sh                        # every job
./test-local.sh postgres-integration   # only the jobs named
./test-local.sh --list                 # the job names
```

| Job | Mirrors | Commands | Needs |
| --- | --- | --- | --- |
| `build` | `pipeline` `ci` lint, and the `Build` step of `test.yml` | `go build ./...`, `go vet ./...` (extra), `golangci-lint run ./...` | Go, golangci-lint v2.15.0 |
| `unit` | `test.yml` job `test`, the steps that were job `unit` | `go test ./...`; `go test ./internal/loggateway -run Readback -v -count=1`; `go test -race ./internal/ops/... ./cmd/sandtrap-ops/...`; the same packages with `-covermode=atomic -coverprofile=…`, then `go run ./cmd/check-ops-coverage -profile …`; `go test ./...` in both fixture modules | Go, `jq`, `kubectl`, `curl`, `python3` |
| `catalog` | `test.yml` job `test`, the steps that were job `catalog` | `go test ./internal/catalog/...`; fixture module tests; parse both `catalog.json` files with `python3` | Go, `python3` |
| `controller` | `test.yml` job `test`, the steps that were job `controller` | `go test` on the controller, kubernetes, controllerclient and `cmd/sandtrap` packages; `go test -race` on the first two | Go |
| `postgres-integration` | `test.yml` job `test`, the steps that were job `postgres-integration` | `go test -p 1 ./internal/migration/ ./internal/metadata/ -run 'Integration\|PostgresIntegration'` | Go, Docker |
| `log-gateway` | `test.yml` job `test`, the steps that were job `log-gateway` | `SANDTRAP_LOGGATEWAY_DOCKER=1 go test ./internal/loggateway -run Docker -v -count=1` | Go, Docker |
| `image` | `pipeline` `build-image` | `docker buildx build --output type=cacheonly` of `Dockerfile`; nothing is pushed or tagged | Docker with buildx |
| `web` | `web-ci.yml`, one job | in `web/`: `npm ci`, `npm run lint`, `npm run build`, `npm test` | Node 24 |
| `e2e` | `web.yml` | `npm ci` in `web/` and `web/e2e/`, `npx playwright install chromium`, `web/e2e/run.sh` (ports: `E2E_PORT`, `E2E_MOCK_PORT`) | Node 24, Go, `curl`, a Chromium that starts ([`web/README.md`](web/README.md), "Test") |

CI runs the web workflows only for matching paths; the runner runs every job you do not leave out. The script sets `CI=true`, as hosted runners do, and stops at the first failing command.

It ends with a summary and an exit status: **0** every selected check passed; **1** a check failed, or the database container could not be removed; **2** unknown job; **3** nothing failed but something could not be run. A job with a missing prerequisite is listed as `NOT RUN`, or `PARTIAL` if the rest of it ran, never as `PASS`. Trivy, Checkov and the image's SBOM and provenance are not reproduced; only hosted CI runs them.

**What it does not inherit.** These settings are replaced or dropped, because they could point a test at your data or keep it from running:

* `SANDTRAP_*`, `PG*` and `DATABASE_URL` are cleared.
* `GOFLAGS` is set to `-count=1`, which also overrides what `go env -w GOFLAGS=…` saved. None of your flags are kept, so a `-run`, `-skip`, `-tags` or `-exec` cannot turn a skipped test into a pass.
* `GOWORK=off`, and `GOOS`/`GOARCH` are the host's.
* `NODE_OPTIONS` is cleared (`--test-name-pattern` there would empty the web unit tests).
* npm configuration is cleared: `npm_config_*` variables, `~/.npmrc` and the global npmrc (`script-shell` there would skip every script). A private registry or proxy configured only there is not used; a committed `.npmrc` in the project still is.

Other tool settings, shell functions and `BASH_ENV` are inherited.

**The database.** For `postgres-integration` the runner starts its own `postgres:17` container on a random loopback port, with a role and database named for that run. Before any test it connects to the published port and checks that the server answering is that container (`internal/ciconfig/dbidentity`, by PostgreSQL's cluster identifier); otherwise the job fails and no test runs. It needs a local Docker daemon (a `unix://` or `npipe://` endpoint). Without one the job is `NOT RUN`; it never falls back to another database.

It removes the container on success, failure and Ctrl-C. If removal fails and the container cannot be shown to be gone, it retries, names the container with the command to remove it, and exits nonzero. A run killed with `SIGKILL` can leave the container behind, labelled `com.sandtrap.disposable-test=true`: remove it with `go run ./cmd/sandtrap-check cleanup --force <name>`.

After changing how `test-local.sh` handles the database, also run its tests against the real Docker daemon (they use throwaway containers only):

```bash
TEST_LOCAL_REAL_DOCKER=1 go test ./internal/ciconfig -run RealDocker -v -count=1
```

Four workflows run on a pull request once it is ready:

* **`.github/workflows/pipeline.yml`** — a thin caller into the shared `sandtrapio/platform-pipeline` reusable workflows, pinned to `@v1`:
  * `ci` → lint (`golangci-lint`, on) and build, Go `1.27.x`. `enable-unit-test` stays off here — Sandtrap's own `test` job below is the authoritative unit-test run; `enable-build` is off too, because `go build ./...` is the first step of that job, not this shared one.
  * `security` → Trivy secret scan and Checkov IaC scan against `infra/` (the Trivy dependency scan is off by default in `@v1`) (`enable-iac: true`, `fail-on-findings: false` until baselines exist); SAST (CodeQL) stays off — Advanced Security is paid on this private repo.
  * `build-image` → builds the controller image via Buildx; only *pushes* to GHCR on a manual `workflow_dispatch` run (tagged with the commit SHA, plus `latest` on `main`). It never moves the release tag the Helm chart pins, so it runs additively beside the maintainer path, `go run ./cmd/sandtrap-ops image publish` (see the Runbook) — don't delete that path because this job exists.
* **`.github/workflows/test.yml`** — Sandtrap's own domain jobs, run locally rather than through platform-pipeline because they need things the shared `ci.yml` doesn't have (a Postgres service container, multi-module fixture tests, an ops race/coverage gate):

  GitHub bills each job separately and rounds each up to a whole minute, so all of it is one job, `test`, of named steps (SB-413). Every step runs even after an earlier one failed, so one failure neither hides the others nor loses its name. Do not split them back into jobs without weighing that cost.

  | Steps (named as the jobs they were) | Meant to be required? | Covers |
  | --- | --- | --- |
  | `Build` | Yes | `go build ./...` (was `ci / build`) |
  | `unit` | Yes | `go test ./...`; ops race tests and coverage gate (ADR 0003); fixture module tests |
  | `catalog` | Yes | `internal/catalog` package tests; catalog JSON entries present in both fixtures |
  | `controller` | Yes | Controller / Kubernetes / CLI domain tests, plus race tests |
  | `postgres-integration` | Yes | Migration/metadata integration tests against a real `postgres:17` service container; its settings reach that step only |
  | `log-gateway` | Was not a required job | Runs the real collector image against the log ingest gateway's committed config (SB-164). It is now a step of `test`, so a failure fails `test` |

  The check to require is `test`; none is enforced today. Once it is, renaming the job breaks the rule until Settings is updated too.
* **`.github/workflows/web-ci.yml`** — a thin caller into `ci.yml@v1` with `language: node` for `web/`, run only when `web/**` or `web-ci.yml` itself changes (a change to the workflow runs it). Its job id is `web`, and it runs `npm run lint` (the TypeScript check), `npm run build` and `npm test` (Node's test runner) as one job, so the check reads `web / unit-test` (SB-413: three jobs billed three minutes). Each command runs even after an earlier one failed and names itself in a log group. It is not a required check yet. The commands are passed explicitly because the shared workflow's script detection does not work (SB-226).
* **`.github/workflows/web.yml`** — the Playwright `e2e` job. It runs when `web/**` or the Go code the portal serves changes; see [Seeing the test results](#seeing-the-test-results) below.

## Seeing the portal pages

There is no hosted preview per pull request. The portal has a Railway deploy in preparation (SB-59, [runbook](deploy/railway/portal/README.md)); it is one shared mock-mode service behind a shared secret, not a preview of your branch. To see a change, use one of these:

### 0. The portal binary, in mock mode (SB-56)

One Go binary serves the built page and `/api/status`. No Node server and no mock API are needed.

```bash
(cd web && npm ci && npm run build)       # fills web/dist; without it the portal answers 503 "UI not built"
PORTAL_MOCK=1 PORT=8080 go run ./cmd/sandtrap-portal
```

Open <http://localhost:8080>. Mock data is fake: every `/api/status` answer carries `X-Sandtrap-Mock: 1` and the startup log says so. Pick a state per request with `?scenario=healthy|degraded|unhealthy|unreachable`.

To point it at a controller instead: `CONTROLLER_URL=http://<controller> PORTAL_ACTOR_ID=<actor> go run ./cmd/sandtrap-portal`. There is no production network path from Railway to the controller yet (SB-60).

**The shared secret (SB-59).** Locally the portal is open, and the startup log says `shared-secret gate OFF`. Set `PORTAL_SHARED_SECRET=<any value>` and every path except `/healthz` needs HTTP Basic credentials (any username, that value as the password). The container image, `docker build -f Dockerfile.portal -t sandtrap-portal .`, sets `PORTAL_REQUIRE_SHARED_SECRET=1` and refuses to start without the secret. To try the image locally:

```bash
export PORTAL_SHARED_SECRET="$(openssl rand -hex 12)"   # a throwaway; the real secret is only ever on the deployed service
docker run -d --rm --name portal-try -p 8080:8080 -e PORTAL_MOCK=1 -e PORTAL_SHARED_SECRET sandtrap-portal
deploy/railway/portal/smoke.sh http://127.0.0.1:8080
docker stop portal-try
```

Never put a real secret in a command line, a commit, an issue or a pull request. The web e2e suite does not use the portal binary and is unaffected.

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
