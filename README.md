# Sandtrap

Sandtrap is the first implementation of the Sandbox Platform: a single-node K3s control plane that creates short-lived, network-bounded sandbox namespaces, records lifecycle metadata in PostgreSQL, and routes sandbox telemetry through a local observability stack.

**Target runtime:** dedicated Ubuntu 24.04 host, one K3s node, local persistent volumes, host-level backups. Intentionally non-HA.

**Local development:** Ubuntu WSL with a checkout on the Linux filesystem (for example `~/projects/sandtrap`), not `/mnt/c/...`. Docker Desktop WSL integration is the usual Docker path.

Primary design sources: [PRD](docs/Docs/Sandbox%20Platform%20%E2%80%94%20Product%20Requirements%20Document.md), [ADR 0001](docs/Docs/adr/0001-single-node-infrastructure-and-telemetry.md), [ADR 0002](docs/Docs/adr/0002-postgresql-delivery-access-migrations-and-recovery.md), [ADR 0003](docs/Docs/adr/0003-migrate-ops-scripts-to-go.md) (Go maintainer ops standard).

---

## Start here

Pick the path that matches what you are doing:

| Goal | Start with |
| --- | --- |
| Validate Go code and CLIs on a laptop | [Local development](#local-development) |
| Install tools and bring up the control plane on the Ubuntu host | [Bring up the platform](#bring-up-the-platform) |
| Create, inspect, or destroy sandboxes | [Use the control plane](#use-the-control-plane) |
| Exercise telemetry with the mock HTTP workload | [Fixtures](#fixtures) |
| Diagnose Docker, WSL, or Kubernetes locally | [Environment diagnostics](#environment-diagnostics) |
| Look up roles, adapters, or command contracts | [Reference](#reference) |
| Coordinate parallel PRs / branch protection | [PR and branch coordination](docs/Docs/Pull%20Request%20and%20Branch%20Coordination.md) |

Day-to-day maintainers: after the host is installed, use the [Maintainer Runbook](docs/Docs/Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md). Phased status lives in the [Implementation Roadmap](docs/Docs/Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md). Parallel PR and GitHub Settings guidance: [PR and branch coordination](docs/Docs/Pull%20Request%20and%20Branch%20Coordination.md).

---

## Repository layout

| Path | Role |
| --- | --- |
| `cmd/sandtrap` | Main CLI (`migrate`, `platform status`, sandbox commands) |
| `cmd/sandtrap-check` | Bounded local Docker / WSL / Kubernetes / file diagnostics |
| `cmd/sandtrap-ops` | Maintainer CLI for host setup, credentials, images, PostgreSQL jobs, and bootstrap |
| `internal` | Lifecycle, metadata, Kubernetes, migration, identity, and agent memory logic |
| `migrations` | Append-only PostgreSQL schema for `sandtrap_control` |
| `infra` | OpenTofu + Helm platform deployment |
| `deploy` | Controller, PostgreSQL role-contract, and OTel Collector manifests |
| `fixtures` | Bounded mock workloads for lifecycle and telemetry checks |
| `docs/Docs` | PRD, ADRs, toolchain guide, runbook, roadmap |

---

## Local development

Work from a WSL-native clone. Install Go 1.27.4 or newer inside Ubuntu (see the [toolchain guide](docs/Docs/Ubuntu%20Host%20Toolchain%20Installation%20Guide.md)).

```bash
go test ./...
go run ./cmd/sandtrap --help
```

HTTP/API fixture unit checks:

```bash
(cd fixtures/http-api && go test ./...)
(cd fixtures/dependency-emulator && go test ./...)
```

These checks do not require K3s. Platform bring-up and sandbox API calls do.

---

## Bring up the platform

Do this on the **dedicated Ubuntu 24.04 host** (or a disposable Ubuntu environment that matches that contract). Do not apply `infra/` against an unrelated or production cluster.

1. **Install host tools** — OpenTofu, Helm, Docker (or Docker Desktop WSL integration), PostgreSQL client: [Ubuntu Host Toolchain Installation Guide](docs/Docs/Ubuntu%20Host%20Toolchain%20Installation%20Guide.md).
2. **Preflight and K3s** — from the repository root:

   ```bash
   sudo go run ./cmd/sandtrap-ops host preflight
   sudo go run ./cmd/sandtrap-ops host install-k3s
   ```

   Add operators to the `k3s` group and open a new shell so `kubectl` can read `/etc/rancher/k3s/k3s.yaml`.

   On WSL with Docker Desktop, if K3s crash-loops with `wrong number of fields (expected 6, got 7)`, the `/Docker/host` mount has an unescaped space in `/proc/mounts`. Fix with:

   ```bash
   sudo go run ./cmd/sandtrap-ops host ensure-wsl-docker-mount
   ```

3. **Bootstrap the control plane** — from the repository root, with an existing
   host backup covering `/var/lib/rancher/k3s`, [GHCR credentials](#ghcr-credentials)
   available in the environment, and explicit confirmation:

   ```bash
   go run ./cmd/sandtrap-ops bootstrap --backup-confirmed
   ```

   Bootstrap validates Ubuntu 24.04 and required tools, installs K3s when
   needed, applies the OpenTofu foundation, creates or validates database role
   Secrets, runs the role contract, migrations, privilege verification, and a
   proof backup, publishes the controller image to GHCR, applies ArgoCD
   Applications, and waits for the control plane to become healthy. Declining
   the interactive prompt prints `Cancelled.` and exits successfully without
   applying changes.

   This step assumes the checkout on disk is the revision you intend to run.
   Update the working tree separately before bootstrap when you need a newer
   release (for example `git fetch origin` and `git checkout <ref>`).

   If `docker build` fails with `docker-credential-desktop.exe` not found, your
   `~/.docker/config.json` still references Docker Desktop credential helpers
   from an earlier WSL setup. Remove `credsStore` / `credHelpers` entries that
   point at Desktop, or rerun bootstrap from a revision that isolates Docker
   config during image publish.

| Flag | Effect |
| --- | --- |
| `--backup-confirmed` | Required confirmation that host backups cover `/var/lib/rancher/k3s` |
| `--yes` | Reviewed non-interactive apply |
| `--skip-controller` | Skip the final ArgoCD controller sync (use with `--skip-argocd-apps` for database-only prep) |
| `--skip-argocd-apps` | Skip applying ArgoCD control-plane Applications |
| `--ghcr-token-file` | Path to GHCR token file (default: `~/.config/sandtrap/ghcr.token` when present) |

Existing role Secrets are reused after username validation, so reruns do not rotate credentials.

### Phase Zero database verification

The bootstrap runs the first two commands automatically. Run them directly
when validating a database change without a controller rollout:

```bash
go run ./cmd/sandtrap-ops postgres verify-privileges
go run ./cmd/sandtrap-ops postgres backup
go run ./cmd/sandtrap-ops postgres restore-drill
```

`sandtrap-ops postgres verify-privileges [--namespace <name>] [--image <reference>]
[--timeout <duration>]` creates a fresh, non-mutating Kubernetes Job using the
controller Secret. It exits nonzero unless required table/sequence access is
present and database creation, schema DDL, role administration, ledger writes,
and ownership remain prohibited.

`sandtrap-ops postgres backup [--namespace <name>] [--timeout <duration>]` applies
the dedicated 5 GiB backup PVC and daily CronJob, starts one manual backup Job,
and exits only after `pg_dump --format=custom` plus `pg_restore --list`
succeed. Its output is limited to the artifact name and SHA-256 checksum. The
PVC is separate from the live PostgreSQL volume but still requires host backup
coverage for `/var/lib/rancher/k3s`.

`sandtrap-ops postgres restore-drill [--namespace <name>] [--timeout <duration>]
[--evidence-dir <path>]` mounts the newest backup read-only, restores it into a
same-major disposable PostgreSQL process backed by `emptyDir`, verifies schema
objects, ledger checksums, foreign keys/indexes, and the controller privilege
contract, then records sanitized Markdown evidence. Evidence defaults to
`docs/operations/postgres-restore-drills/`; no live database data is changed.

### GHCR credentials

Bootstrap and `image publish` need permission to push the controller image to
GHCR and to create the in-cluster `ghcr-pull` imagePullSecret. Credentials are
**never** committed to the repository and are **not** hard-coded into manifests
or Helm values.

**Recommended: host token file.** Store a fine-grained PAT (scoped to
`read:packages` and `write:packages`) in a private file on the Ubuntu host:

```bash
mkdir -p ~/.config/sandtrap
chmod 700 ~/.config/sandtrap
printf '%s' 'ghp_your_token_here' > ~/.config/sandtrap/ghcr.token
chmod 600 ~/.config/sandtrap/ghcr.token
```

`sandtrap-ops` reads that file automatically when you run bootstrap or
`image publish`. The file must be owner-readable only (`chmod 600`); bootstrap
refuses looser permissions. Override the path with `--ghcr-token-file` or
`SANDTRAP_GHCR_TOKEN_FILE`.

Fallbacks when the default file is absent:

| Approach | Notes |
| --- | --- |
| `GHCR_TOKEN` env var | Session-scoped export for automation |
| `gh auth token` | `export GHCR_TOKEN="$(gh auth token)"` when GitHub CLI is already authenticated |

The token is used only by the running `sandtrap-ops` process. Bootstrap stores
it in the Kubernetes `ghcr-pull` Secret so nodes can pull the controller image;
`sandtrap-ops` does not copy it into the repository checkout.

Optional username override: `GITHUB_USER` or `GITHUB_ACTOR` (defaults to
`stbulmer`).

### Publish the controller image to GHCR

After controller or status-probe changes, with [GHCR credentials](#ghcr-credentials)
in place, build, push, and sync through ArgoCD:

```bash
go run ./cmd/sandtrap-ops image publish
```

`sandtrap-ops image publish [--tag <tag>] [--repository <name>] [--namespace <name>]
[--timeout <duration>] [--ghcr-token-file <path>] [--skip-build] [--skip-push] [--skip-bump] [--skip-sync]` builds
the controller image, pushes it to GHCR, updates
`deploy/charts/sandtrap-controller/values.yaml`, and refreshes the ArgoCD
`sandtrap-controller` Application. Commit and push the values change so git
remains the long-term source of truth. Confirm `kubernetes.postgresql_backup`
with `go run ./cmd/sandtrap platform status` after a successful labeled backup Job.

### ArgoCD dashboard

After bootstrap, the ArgoCD UI is available at `http://<host-ip>:30080`. Retrieve
the initial admin password with:

```bash
kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d; echo
```

Inspect sync health with `kubectl -n argocd get applications`.

### Phase 3 fixture host gate

On the Ubuntu host (requires Docker + K3s), prepare the catalog fixture image and
import it. The published `fixtures/http-api/catalog.json` records an immutable
OCI manifest digest so admission uses `sandtrap/http-api-fixture@sha256:…`
(never a mutable tag). `fixture prepare` still imports into K3s and can set
`SANDTRAP_CATALOG_DIGEST_http_api_fixture` when you rebuild the fixture before
republishing the controller image:

```bash
go run ./cmd/sandtrap-ops image publish
go run ./cmd/sandtrap-ops fixture prepare
```

`sandtrap-ops fixture prepare` builds `sandtrap/http-api-fixture:0.1.0`, records
the OCI manifest digest from the `docker save` archive (the digest containerd
indexes after import—not Docker's local image ID), imports into K3s, and runs
`kubectl set env` on the controller Deployment. Then prove
provision → telemetry → teardown:

```bash
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
go run ./cmd/sandtrap sandbox create --id sbx-fixture-gate --idempotency-key create-fixture-gate-1
go run ./cmd/sandtrap resource create --sandbox sbx-fixture-gate --kind http_api_fixture --idempotency-key resource-fixture-gate-1
go run ./cmd/sandtrap telemetry query --sandbox sbx-fixture-gate --signal traces --query 'name="fixture.work"'
go run ./cmd/sandtrap sandbox destroy --id sbx-fixture-gate --idempotency-key destroy-fixture-gate-1
```

OpenTofu-only and tear-down sequences: [infra/README.md](infra/README.md). Ongoing operations, backups, and telemetry access: [Maintainer Runbook](docs/Docs/Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md).

---

## Use the control plane

The controller exposes owner-scoped lifecycle HTTP endpoints after both `DATABASE_URL` and its in-cluster Kubernetes service account initialize. If either dependency is unavailable, these routes return `503`; diagnostic endpoints remain available.

CLI sandbox and telemetry commands call this API. Keep a port-forward (or in-cluster DNS) available, then use `go run ./cmd/sandtrap …`.

### Port-forward

```bash
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
```

### CLI sandbox lifecycle

Shared flags: `--controller-url` / `SANDTRAP_CONTROLLER_URL` (default `http://127.0.0.1:8080`), `--owner` (overrides the local OS user sent as `X-Sandtrap-Actor-ID`). Create and destroy also accept `--idempotency-key` (a random key is generated when omitted).

```bash
go run ./cmd/sandtrap sandbox create --id sbx-example --idempotency-key create-sbx-example-1
go run ./cmd/sandtrap sandbox list
go run ./cmd/sandtrap sandbox inspect --id sbx-example
go run ./cmd/sandtrap sandbox destroy --id sbx-example --idempotency-key destroy-sbx-example-1
```

Create/inspect/destroy print JSON `SandboxView` payloads. List prints a table by default, or JSON with `--output json`.

### CLI catalog resource provision

Admits a finite catalog kind into a running sandbox. Requires an immutable image digest on the catalog entry (`image.digest` in `fixtures/*/catalog.json` is the OCI manifest digest; optional override `SANDTRAP_CATALOG_DIGEST_<kind>=sha256:…` on the controller). Admission applies `repository@sha256:…` only—never a mutable tag. Teardown is sandbox destroy / idle expiry (namespace delete).

```bash
# After importing the digest-tagged fixture image into K3s (see fixture prepare):
go run ./cmd/sandtrap resource create \
  --sandbox sbx-example \
  --kind http_api_fixture \
  --idempotency-key resource-http-api-1
```

HTTP: `POST /api/v1/sandboxes/{id}/resources` with `{"kind":"http_api_fixture"}` and `Idempotency-Key`.

### Idle expiry

When the controller process has PostgreSQL and in-cluster Kubernetes configured, it runs `ExpiryScheduler` once at start and then every five minutes. Each tick claims expired sandboxes (`expire:<id>`), deletes the namespace-owned compute, and marks the sandbox `torn_down` while retaining metadata and telemetry references (backends keep signals for seven days). Override the interval with `SANDTRAP_EXPIRY_INTERVAL` (Go duration) only for disposable diagnostics.

### CLI telemetry query

```bash
go run ./cmd/sandtrap telemetry query \
  --sandbox sbx-example \
  --signal logs \
  --query '{app="demo"}'
go run ./cmd/sandtrap telemetry query \
  --sandbox sbx-example --signal traces --query '{ status=error }'
go run ./cmd/sandtrap telemetry query \
  --sandbox sbx-example --signal metrics --query 'up'
```

The controller authorizes ownership, injects the platform filter (`telemetry.origin="sandbox", sandbox.id="<id>"`), and queries the matching backend over the last 15 minutes:

| `--signal` | Backend | Scoped query form | Default URL |
| --- | --- | --- | --- |
| `logs` | Loki `query_range` | LogQL with `telemetry_origin` / `sandbox_id` labels | `LOKI_URL` → `http://loki-gateway` |
| `traces` | Tempo `/api/search` | TraceQL with `resource.telemetry.origin` / `resource.sandbox.id` | `TEMPO_URL` → `http://tempo:3200` |
| `metrics` | Prometheus `query_range` | PromQL with `telemetry_origin` / `sandbox_id` labels | `PROMETHEUS_URL` → `http://prometheus-server` |

Sandbox OTLP metrics promote resource attributes to Prometheus labels via the collector `resource_to_telemetry_conversion` setting.

### Sandbox API

All routes require `X-Sandtrap-Actor-ID`. Mutating routes also require a 1–128 character `Idempotency-Key`; reuse the same key only when retrying the same request. Actor headers are a provisional maintainer-only identity boundary, not authentication for delegated or public access.

| Endpoint | Behavior |
| --- | --- |
| `POST /api/v1/sandboxes` | Create or idempotently reconcile a sandbox. JSON accepts `id` and optional `namespace`; `201` when created, `200` for an existing successful request. |
| `GET /api/v1/sandboxes` | List sandboxes owned by the requesting actor. |
| `GET /api/v1/sandboxes/{id}` | Inspect owned sandbox metadata, resources, lifecycle events, and telemetry references. |
| `DELETE /api/v1/sandboxes/{id}` | Idempotently delete namespace-owned compute while retaining the torn-down metadata record. |
| `POST /api/v1/sandboxes/{id}/telemetry/query` | Ownership-checked telemetry query. JSON body: `signal` (`logs`\|`traces`\|`metrics`) and `query`. Returns applied filter, scoped query, and backend result. |

```bash
curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes \
  -H 'Content-Type: application/json' \
  -H 'X-Sandtrap-Actor-ID: maintainer-example' \
  -H 'Idempotency-Key: create-sbx-example-1' \
  -d '{"id":"sbx-example"}'

curl -fsS http://127.0.0.1:8080/api/v1/sandboxes/sbx-example \
  -H 'X-Sandtrap-Actor-ID: maintainer-example'

curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes/sbx-example/telemetry/query \
  -H 'Content-Type: application/json' \
  -H 'X-Sandtrap-Actor-ID: maintainer-example' \
  -d '{"signal":"logs","query":"{app=\"demo\"}"}'

curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes/sbx-example/telemetry/query \
  -H 'Content-Type: application/json' \
  -H 'X-Sandtrap-Actor-ID: maintainer-example' \
  -d '{"signal":"traces","query":"{ status=error }"}'

curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes/sbx-example/telemetry/query \
  -H 'Content-Type: application/json' \
  -H 'X-Sandtrap-Actor-ID: maintainer-example' \
  -d '{"signal":"metrics","query":"up"}'

curl -fsS -X DELETE http://127.0.0.1:8080/api/v1/sandboxes/sbx-example \
  -H 'X-Sandtrap-Actor-ID: maintainer-example' \
  -H 'Idempotency-Key: destroy-sbx-example-1'
```

### Agent Memory API

The agent memory system provides a two-tier storage model for agent context and learned knowledge:

| Scope | Lifecycle | Use Case |
| --- | --- | --- |
| `sandbox` | Deleted on sandbox teardown | Session context, implementation details, debugging artifacts |
| `platform` | Persists across sandboxes | Cross-cutting patterns, known issues, reusable knowledge |

Memory is classified by domain (`implementation`, `triage`, `telemetry`, `cli`, `infrastructure`) and type (`episodic`, `semantic`, `procedural`).

**Session endpoints** manage agent working context:

| Endpoint | Behavior |
| --- | --- |
| `POST /api/v1/sandboxes/{id}/agent/sessions` | Start or resume an agent session |
| `GET /api/v1/sandboxes/{id}/agent/sessions` | List all sessions for this sandbox |
| `GET /api/v1/sandboxes/{id}/agent/sessions/active` | Get the current active session |
| `PUT /api/v1/sandboxes/{id}/agent/sessions/{sessionId}/memory` | Update working memory |
| `POST /api/v1/sandboxes/{id}/agent/sessions/{sessionId}/end` | End a session |

**Memory endpoints** store and retrieve memories:

| Endpoint | Behavior |
| --- | --- |
| `POST /api/v1/sandboxes/{id}/agent/memories` | Store a sandbox-scoped memory |
| `GET /api/v1/sandboxes/{id}/agent/memories` | Query memories (filter by domain, type, tags) |
| `GET /api/v1/sandboxes/{id}/agent/memories/{memoryId}` | Retrieve a specific memory |
| `POST /api/v1/sandboxes/{id}/agent/memories/{memoryId}/promote` | Promote to platform scope |
| `DELETE /api/v1/sandboxes/{id}/agent/memories/{memoryId}` | Archive a memory |
| `POST /api/v1/sandboxes/{id}/agent/memories/search` | Semantic similarity search |

**Platform memory endpoints** (not sandbox-specific):

| Endpoint | Behavior |
| --- | --- |
| `POST /api/v1/agent/memories` | Store a platform-scoped memory |
| `GET /api/v1/agent/memories` | Query platform memories |

```bash
# Start an agent session
curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes/sbx-example/agent/sessions \
  -H 'Content-Type: application/json' \
  -H 'X-Sandtrap-Actor-ID: builder-agent' \
  -d '{"trigger_context":{"source":"cli","command":"debug"}}'

# Store a triage memory
curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes/sbx-example/agent/memories \
  -H 'Content-Type: application/json' \
  -H 'X-Sandtrap-Actor-ID: builder-agent' \
  -d '{
    "domain": "triage",
    "memory_type": "episodic",
    "title": "OOM in controller pod",
    "content": "Controller pod restarted due to OOM. Root cause: unbounded query results. Fix: add LIMIT to QueryMemories.",
    "tags": ["oom", "controller", "postgres"],
    "importance_score": 0.9
  }'

# Query triage memories including platform-scoped patterns
curl -fsS "http://127.0.0.1:8080/api/v1/sandboxes/sbx-example/agent/memories?domain=triage&include_platform=true" \
  -H 'X-Sandtrap-Actor-ID: builder-agent'

# Promote a valuable pattern to platform scope
curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes/sbx-example/agent/memories/{memoryId}/promote \
  -H 'X-Sandtrap-Actor-ID: builder-agent'
```

Semantic similarity search requires an embedding service configured on the controller. When available, agents can find relevant memories by meaning rather than exact keyword match:

```bash
curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes/sbx-example/agent/memories/search \
  -H 'Content-Type: application/json' \
  -H 'X-Sandtrap-Actor-ID: builder-agent' \
  -d '{"query": "memory leak in database connections", "include_platform": true}'
```

The `internal/agentmemory` SDK provides programmatic access with enforced sandbox boundaries. See package documentation for Go usage.

### CLI agent memory commands

```bash
# Start or resume an agent session
go run ./cmd/sandtrap agent session start --sandbox sbx-example

# List sessions for a sandbox
go run ./cmd/sandtrap agent session list --sandbox sbx-example

# End a session
go run ./cmd/sandtrap agent session end --sandbox sbx-example --session <session-id> --state completed

# Store a memory
go run ./cmd/sandtrap agent memory store --sandbox sbx-example \
  --domain triage --type episodic \
  --title "OOM in controller" \
  --content "Controller pod restarted due to OOM. Root cause: unbounded results." \
  --tags "oom,controller"

# Query memories by domain
go run ./cmd/sandtrap agent memory query --sandbox sbx-example --domain triage --include-platform

# Semantic search (requires embedding service)
go run ./cmd/sandtrap agent memory search --sandbox sbx-example --query "memory leak" --include-platform
```

Memory domains: `implementation`, `triage`, `telemetry`, `cli`, `infrastructure`
Memory types: `episodic`, `semantic`, `procedural`

### Platform health

The non-critical `kubernetes.postgresql_backup` check degrades when no successful
labeled backup Job (`succeeded >= 1`) is recorded or the latest completion is
older than 26 hours. On an existing host, run `go run ./cmd/sandtrap-ops image publish`
after pulling Phase 0 probe changes, and ensure backup Jobs carry
`app.kubernetes.io/name=sandtrap-postgresql-backup` (re-apply
`deploy/postgres/backup.yaml` if needed).
```bash
go run ./cmd/sandtrap platform status
go run ./cmd/sandtrap platform status --output json
```

Connects to `http://127.0.0.1:8080` by default (keep the port-forward above running). Override with `--controller-url` or `SANDTRAP_CONTROLLER_URL`. Supported formats: `table`, `json`. Exits nonzero when the platform is degraded or unhealthy.

### Rerun migrations only

Maintainers normally materialize and wait for the migration Job with the immutable local image identifier:

```bash
runner_id=$(docker image inspect --format '{{.Id}}' sandtrap-controller:0.1.0)
go run ./cmd/sandtrap-ops postgres migrate --runner-id "$runner_id"
```

`sandtrap-ops postgres migrate` accepts `--image`, `--namespace`, and `--timeout`. It creates an immutable ConfigMap and Job named from the migration-content and runner-image checksum, reuses an already successful Job, retains a failed Job for diagnosis, prints bounded sanitized runner logs, and exits nonzero unless the exact bundle completes.

---

## Fixtures

`fixtures/http-api` (`http_api_fixture`) is the Phase 3 HTTP/API mock: `/healthz`, `/readyz`, successful or failing `/api/work`, optional synthetic traffic, and correlated OTLP logs, metrics, and traces.

`fixtures/dependency-emulator` (`dependency_emulator`) is the second fixture draft: `/v1/dependency/call` with optional latency/failure inputs for dependency-style observability exercises.

Finite resource-type contracts live in each fixture’s `catalog.json`; `internal/catalog` loads and validates entries (`LoadFile`, `LoadRegistry`, `ReadyForAdmission`, `AdmittedImageRef`).

```bash
docker build -t sandtrap/http-api-fixture:0.1.0 fixtures/http-api
docker build -t sandtrap/dependency-emulator:0.1.0 fixtures/dependency-emulator
go test ./internal/catalog/...
(cd fixtures/http-api && go test ./...)
(cd fixtures/dependency-emulator && go test ./...)
```

HTTP/environment contracts and maintainer K3s import procedures: [fixtures/http-api/README.md](fixtures/http-api/README.md), [fixtures/dependency-emulator/README.md](fixtures/dependency-emulator/README.md).

```bash
go run ./cmd/sandtrap-ops fixture prepare --kind http_api_fixture
go run ./cmd/sandtrap-ops fixture prepare --kind dependency_emulator
go run ./cmd/sandtrap resource create --sandbox sbx-example --kind dependency_emulator --idempotency-key resource-dep-1
```


---

## Environment diagnostics

`sandtrap-check` runs bounded local diagnostics through fixed Docker, WSL2, Kubernetes, and repository-file operations. Read-only commands return `0` when every check passes, `1` when a check or read fails, and `2` for invalid arguments. Run it from the repository (or a nested directory) so `file` can locate `go.mod` and enforce repository containment.

```bash
go run ./cmd/sandtrap-check docker --compose
go run ./cmd/sandtrap-check wsl
go run ./cmd/sandtrap-check kubernetes --events
go run ./cmd/sandtrap-check file README.md
```

`docker` accepts optional `--container <name-or-id>` and `--logs` (logs require a container; capped at 200 lines). `file` accepts exactly one repository-relative regular file, rejects traversal and symlinks, and caps output at 1 MiB.

`sandtrap-check cleanup [--force] <container>` is the only mutating subcommand. It removes a container only when Docker inspection returns exactly one container labeled `com.sandtrap.disposable-test=true`, and only by immutable ID — no images, networks, or volumes.

---

## Reference

### `sandtrap-ops`

`go run ./cmd/sandtrap-ops --help` lists all maintainer operations. Commands
return `0` on success, `1` when an operation fails, and `2` for invalid
arguments. Run host commands on the dedicated Ubuntu 24.04 machine; image and
PostgreSQL commands additionally require the local K3s cluster and their
documented tools.

```bash
go run ./cmd/sandtrap-ops host preflight
go run ./cmd/sandtrap-ops host install-k3s
go run ./cmd/sandtrap-ops host ensure-wsl-docker-mount
go run ./cmd/sandtrap-ops secrets gen-password 32
go run ./cmd/sandtrap-ops image publish
go run ./cmd/sandtrap-ops fixture prepare
go run ./cmd/sandtrap-ops postgres migrate --runner-id sha256:<64-hex-digits>
go run ./cmd/sandtrap-ops postgres verify-privileges
go run ./cmd/sandtrap-ops postgres backup
go run ./cmd/sandtrap-ops postgres restore-drill
go run ./cmd/sandtrap-ops bootstrap --backup-confirmed
```

Image, migration, privilege, backup, and restore commands preserve
`--namespace` and `--timeout`; image and relevant PostgreSQL commands accept
`--image`. Migration requires `--runner-id`. Image import also accepts
`--skip-build` and `--skip-sync`; restore accepts `--evidence-dir`; bootstrap
accepts `--backup-confirmed`, `--yes`, `--skip-controller`, `--skip-argocd-apps`, and
`--ghcr-token-file`. Image publish also accepts `--ghcr-token-file`. Prefer
`go run ./cmd/sandtrap-ops …` everywhere (ADR 0003 Phase 6 retired the Bash
shims). Do not add new Bash maintainer logic. Host **contract verification**
(bootstrap drill, checksum/privilege/backup Jobs, Phase 2/3 gates) is still
required on the Ubuntu + K3s host — see the Implementation Roadmap.

### Maintainer operation packages

The reusable Go operations below accept an injected `opexec.Runner`; callers
should pass the repository root and forward stdout/stderr when operator output
is required. Empty namespace, image, and timeout fields use the script-compatible
defaults.

| Function | Contract |
| --- | --- |
| `postgres.Migrate(ctx, MigrateOptions)` | Requires `RunnerID`; creates or verifies the immutable checksum-addressed migration ConfigMap and Job, reuses only an exact completed Job, and waits up to 3 minutes by default. |
| `postgres.VerifyPrivileges(ctx, VerifyPrivilegesOptions)` | Creates a fresh timestamped controller privilege-check Job from an immutable SQL ConfigMap and waits up to 3 minutes. Set `Now` for deterministic orchestration. |
| `postgres.Backup(ctx, BackupOptions)` | Applies `deploy/postgres/backup.yaml`, creates one manual Job from the CronJob, and waits up to 10 minutes. |
| `postgres.RestoreDrill(ctx, RestoreDrillOptions)` | Runs an isolated restore Job, validates `RESTORE_EVIDENCE`, and writes sanitized Markdown evidence under `docs/operations/postgres-restore-drills` by default. |
| `image.Publish(ctx, PublishOptions)` | Builds the controller image, pushes to GHCR, updates Helm values, and refreshes the ArgoCD `sandtrap-controller` Application; supports `SkipBuild`, `SkipPush`, `SkipBump`, and `SkipSync`. |
| `image.Import(ctx, ImportOptions)` | Deprecated alias for `Publish` with `SkipSync` mapped from `SkipDeploy`. |
| `fixture.Prepare(ctx, PrepareOptions)` | Builds a known catalog fixture (`http_api_fixture` or `dependency_emulator`), records the OCI manifest digest from `docker save` (containerd-compatible), imports into K3s, sets `SANDTRAP_CATALOG_DIGEST_<kind>` on the controller, and prints host-gate next steps. |
| `bootstrap.Run(ctx, Options)` | Performs the full Ubuntu 24.04 control-plane bootstrap; requires `BackupConfirmed`, returns `bootstrap.ErrCancelled` when the prompt is declined, publishes the controller image to GHCR, and applies ArgoCD Applications unless `SkipArgoCDApps` is set. |
| `image.SelectDocker(ctx, runner, desktopPath)` | Selects a reachable native Docker CLI, falling back to the supplied Docker Desktop path. |
| `argocd.EnsureRepositorySecret(ctx, ApplyRootOptions)` | Creates or updates the Argo CD git repository Secret (`sandtrap-repository`) for `https://github.com/stbulmer/sandtrap.git` using `gh auth token`, `GITHUB_TOKEN`/`GHCR_TOKEN`, or `--ghcr-token-file`. |
| `argocd.ApplyRoot(ctx, ApplyRootOptions)` | Ensures repository credentials, waits for the ArgoCD server, applies `deploy/argocd/root-application.yaml`, syncs `sandtrap-root`, and waits for control-plane Applications to become Synced and Healthy. Accepts optional `Token` and `TokenFile` for private repo access. |

These package functions invoke external tools and return an error on validation,
tool, apply, Job, evidence, or rollout failure. Unit tests use
`opexec.FakeRunner`; no live cluster is required.

### `sandtrap migrate`

Runs every ordered `NNNN_name.sql` file from `--dir` (default `/migrations`) using `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGPASSWORD`, and `PGSSLMODE`. Waits up to `--lock-timeout` (default `60s`) for the Sandtrap advisory lock, verifies SHA-256 checksums against `schema_migrations`, and commits each migration and ledger insertion atomically. Applied matching migrations are skipped; missing, altered, transaction-wrapped, or malformed migrations fail without exposing SQL or credentials.

This is the non-interactive Job entrypoint. Prefer `sandtrap-ops postgres migrate` on the host (see [Rerun migrations only](#rerun-migrations-only)).

`internal/migration.Run(ctx, connectionConfig, config)` is the reusable runner behind the command. It copies the caller-provided `*pgx.ConnConfig`, requires a migration directory, defaults a non-positive programmatic lock timeout to 60 seconds, opens and closes its own connection, and returns sanitized errors without mutating caller-owned configuration.

### PostgreSQL metadata repository

`internal/metadata.NewStore(pool)` creates the controller's PostgreSQL metadata adapter from a caller-owned `*pgxpool.Pool`. The pool must use the controller role and a database migrated through `0001_platform_metadata`; the store never closes the pool or performs schema changes.

| Identity | Credential consumer | Database authority |
| --- | --- | --- |
| `sandtrap_migrator` | Checksum-addressed migration Job | Owns `sandtrap_control`, `public`, and application objects; runs checked-in DDL. |
| `sandtrap_controller` | Controller Deployment through `sandtrap-controller-database` | Connect, schema usage, table DML, and sequence usage only. |
| `sandtrap_backup` | Daily and proof backup Jobs through `sandtrap-postgresql-backup` | Connect and read-only table/sequence access. |
| `postgres` emergency identity | CloudNativePG / maintainer cutover only | Superuser; never injected into the controller, migrator, or backup workload. |

CloudNativePG reconciles the three named roles from `infra/main.tf`. Their `kubernetes.io/basic-auth` Secrets are generated in the cluster and are not represented in OpenTofu state. `deploy/postgres/role-contract.sql` is the emergency-only, idempotent ownership cutover; it is outside the ordinary migrator-owned `migrations/` stream.

| Record | Operations |
| --- | --- |
| Actor and sandbox | `UpsertActor`, `CreateSandbox`, `Sandbox`, `SandboxesByOwner` |
| Resource | `CreateResource`, `ResourcesBySandbox` |
| Lifecycle operation | `CreateOperation`, `OperationByIdempotencyKey` |
| Lifecycle event | `AppendEvent`, `EventsBySandbox` |
| Telemetry reference | `AddTelemetryReference`, `TelemetryReferencesBySandbox` |
| Expiry reconciliation | `ExpiredSandboxes`, `ClaimExpiry`, `MarkTornDown` |

`controller.ExpiryScheduler` (default interval `5m`, overridable via `SANDTRAP_EXPIRY_INTERVAL`) calls `Reconciler.ExpireIdle` from the controller process. Claim happens before namespace deletion; `MarkTornDown` updates state and appends `sandbox_torn_down` without deleting the sandbox row.

Single-record lookups return `metadata.ErrNotFound` when absent. `CreateOperation` returns `false` without an error when its idempotency key already exists. `ClaimExpiry` atomically creates the expiry operation and transitions the sandbox to `tearing_down`; `MarkTornDown` completes the sandbox and operation while recording the lifecycle event.

### Kubernetes sandbox boundary

`internal/kubernetes.NewInCluster()` creates the controller's authenticated Kubernetes adapter from its mounted service-account token and cluster CA. It implements `controller.NamespaceManager`:

| Operation | Contract |
| --- | --- |
| `EnsureSandboxNamespace(ctx, sandbox)` | Idempotently applies the namespace, `sandbox-workload` ServiceAccount, `sandbox-default` ResourceQuota, default-deny ingress/egress, and DNS/OTLP egress policy. Repeated calls repair drift through server-side apply. |
| `DeleteSandboxNamespace(ctx, sandbox)` | Requests deletion of the authoritative sandbox namespace. An absent or already-deleting namespace is treated as success. |

Default quota: 500m requested / 1 CPU limited, 512 MiB requested / 1 GiB limited memory, ten pods, five Services, two PVCs, and 5 GiB requested storage. Egress is restricted to K3s DNS on TCP/UDP 53 and the sandbox OTel receiver in `sandtrap-system` on TCP 4317/4318. No general internet or Kubernetes API egress is granted.

The controller ServiceAccount needs namespace, ServiceAccount, ResourceQuota, and NetworkPolicy create/update/patch/delete permissions. `lifecycle.Sandbox.Namespace` is authoritative; it must be DNS-label-compatible and defaults to the sandbox ID for newly created domain objects.

---

## Further reading

| Document | When to use it |
| --- | --- |
| [Ubuntu Host Toolchain Installation Guide](docs/Docs/Ubuntu%20Host%20Toolchain%20Installation%20Guide.md) | First-time tool install on Ubuntu / WSL |
| [infra/README.md](infra/README.md) | OpenTofu init, PostgreSQL-only spin-up, destroy |
| [Maintainer Runbook](docs/Docs/Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md) | Host ops, secrets, backups, telemetry queries |
| [PR and branch coordination](docs/Docs/Pull%20Request%20and%20Branch%20Coordination.md) | Parallel PRs, labels, branch protection Settings |
| [Implementation Roadmap](docs/Docs/Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md) | Phase status and remaining gates |
| [ADR 0001](docs/Docs/adr/0001-single-node-infrastructure-and-telemetry.md) | Single-node infra and telemetry decisions |
| [ADR 0002](docs/Docs/adr/0002-postgresql-delivery-access-migrations-and-recovery.md) | PostgreSQL delivery, roles, migrations, recovery |
| [ADR 0003](docs/Docs/adr/0003-migrate-ops-scripts-to-go.md) | Go maintainer ops standard (`sandtrap-ops`) |
| [ADR 0004](docs/Docs/adr/0004-gitops-argocd-control-plane.md) | GitOps control plane with Argo CD |
| [ADR 0005](docs/Docs/adr/0005-controller-image-ghcr.md) | Controller image on GHCR |
| [ADR 0006](docs/Docs/adr/0006-private-railway-health-probes.md) | Private Railway health probes through Tailscale |
| [ADR 0007](docs/Docs/adr/0007-central-log-store-and-apps-outside-the-cluster.md) | Central log store and apps outside the cluster |
