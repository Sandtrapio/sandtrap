# Sandtrap Platform Foundation

This repository contains the first implementation slices of the Sandbox Platform PRD, [ADR 0001](docs/Docs/adr/0001-single-node-infrastructure-and-telemetry.md), and the proposed [ADR 0002 PostgreSQL implementation guide](docs/Docs/adr/0002-postgresql-delivery-access-migrations-and-recovery.md).

The target is a dedicated Ubuntu 24.04 host running a single K3s node. It is intentionally non-HA and uses local persistent storage backed up by the host's established backup process.

## Layout

- `cmd/sandtrap`: CLI entry point.
- `internal`: lifecycle, telemetry-scoping, and identity rules with unit tests.
- `migrations`: PostgreSQL system-of-record schema.
- `infra`: OpenTofu and Helm deployment definitions.
- `deploy`: Kubernetes templates and OpenTelemetry Collector configuration.
- `fixtures`: Sandtrap-owned, bounded mock workloads for lifecycle and telemetry validation.
- `scripts`: host preflight and K3s bootstrap scripts for Ubuntu.

## Development checks

```powershell
go test ./...
go run ./cmd/sandtrap --help
```

## PostgreSQL metadata repository

`internal/metadata.NewStore(pool)` creates the controller's PostgreSQL metadata adapter from a caller-owned `*pgxpool.Pool`. The pool must use the controller role and a database migrated through `0001_platform_metadata`; the store never closes the pool or performs schema changes.

PostgreSQL access is split across four identities:

| Identity | Credential consumer | Database authority |
| --- | --- | --- |
| `sandtrap_migrator` | Checksum-addressed migration Job | Owns `sandtrap_control`, `public`, and application objects; runs checked-in DDL. |
| `sandtrap_controller` | Controller Deployment through `sandtrap-controller-database` | Connect, schema usage, table DML, and sequence usage only. |
| `sandtrap_backup` | Future backup Job through `sandtrap-postgresql-backup` | Connect and read-only table/sequence access. |
| `postgres` emergency identity | CloudNativePG/maintainer cutover only | Superuser; never injected into the controller, migrator, or backup workload. |

CloudNativePG reconciles the three named roles from `infra/main.tf`. Their `kubernetes.io/basic-auth` Secrets are generated directly in the cluster and are not represented in OpenTofu state. `deploy/postgres/role-contract.sql` is the emergency-only, idempotent ownership cutover that establishes current/default controller and backup grants; it is deliberately outside the ordinary migrator-owned `migrations/` stream.

The adapter groups its reusable contracts by platform record:

| Record | Operations |
| --- | --- |
| Actor and sandbox | `UpsertActor`, `CreateSandbox`, `Sandbox`, `SandboxesByOwner` |
| Resource | `CreateResource`, `ResourcesBySandbox` |
| Lifecycle operation | `CreateOperation`, `OperationByIdempotencyKey` |
| Lifecycle event | `AppendEvent`, `EventsBySandbox` |
| Telemetry reference | `AddTelemetryReference`, `TelemetryReferencesBySandbox` |
| Expiry reconciliation | `ExpiredSandboxes`, `ClaimExpiry`, `MarkTornDown` |

Single-record lookups return `metadata.ErrNotFound` when absent. `CreateOperation` returns `false` without an error when its idempotency key already exists. `ClaimExpiry` atomically creates the expiry operation and transitions the sandbox to `tearing_down`; `MarkTornDown` completes the sandbox and operation while recording the lifecycle event.

## Kubernetes sandbox boundary

`internal/kubernetes.NewInCluster()` creates the controller's authenticated Kubernetes adapter from its mounted service-account token and cluster CA. The adapter implements `controller.NamespaceManager`:

| Operation | Contract |
| --- | --- |
| `EnsureSandboxNamespace(ctx, sandbox)` | Idempotently applies the namespace, `sandbox-workload` ServiceAccount, `sandbox-default` ResourceQuota, default-deny ingress/egress, and DNS/OTLP egress policy. Repeated calls repair drift through server-side apply. |
| `DeleteSandboxNamespace(ctx, sandbox)` | Requests deletion of the authoritative sandbox namespace. An absent or already-deleting namespace is treated as success. |

The default quota permits 500m requested/1 CPU limited, 512 MiB requested/1 GiB limited memory, ten pods, five Services, two PVCs, and 5 GiB requested storage. Egress is restricted to K3s DNS on TCP/UDP 53 and the sandbox OTel receiver in `sandtrap-system` on TCP 4317/4318. No general internet or Kubernetes API egress is granted.

The controller ServiceAccount requires namespace, ServiceAccount, ResourceQuota, and NetworkPolicy create/update/patch/delete permissions. `lifecycle.Sandbox.Namespace` is authoritative; it must be a DNS-label-compatible name and defaults to the sandbox ID for newly created domain objects.

## Controller sandbox API

The controller exposes owner-scoped lifecycle endpoints after both `DATABASE_URL` and its in-cluster Kubernetes service account initialize. If either dependency is unavailable, these routes return `503` while the diagnostic endpoints remain available.

| Endpoint | Behavior |
| --- | --- |
| `POST /api/v1/sandboxes` | Create or idempotently reconcile a sandbox. JSON accepts `id` and optional `namespace`; returns `201` when created or `200` for an existing successful request. |
| `GET /api/v1/sandboxes` | List sandboxes owned by the requesting actor. |
| `GET /api/v1/sandboxes/{id}` | Inspect owned sandbox metadata, resources, lifecycle events, and telemetry references. |
| `DELETE /api/v1/sandboxes/{id}` | Idempotently delete namespace-owned compute while retaining the torn-down metadata record. |

All routes require `X-Sandtrap-Actor-ID`. Mutating routes also require a 1–128 character `Idempotency-Key`; reuse the same key only when retrying the same request. Actor headers are a provisional maintainer-only identity boundary, not authentication suitable for delegated or public access.

With the controller port-forward active:

```bash
curl -fsS -X POST http://127.0.0.1:8080/api/v1/sandboxes \
  -H 'Content-Type: application/json' \
  -H 'X-Sandtrap-Actor-ID: maintainer-example' \
  -H 'Idempotency-Key: create-sbx-example-1' \
  -d '{"id":"sbx-example"}'

curl -fsS http://127.0.0.1:8080/api/v1/sandboxes/sbx-example \
  -H 'X-Sandtrap-Actor-ID: maintainer-example'

curl -fsS -X DELETE http://127.0.0.1:8080/api/v1/sandboxes/sbx-example \
  -H 'X-Sandtrap-Actor-ID: maintainer-example' \
  -H 'Idempotency-Key: destroy-sbx-example-1'
```

## HTTP/API fixture

`fixtures/http-api` is the first Phase 3 mock workload. It provides `/healthz`, `/readyz`, successful or deliberately failing `/api/work` requests, optional periodic synthetic traffic, and correlated OTLP logs, metrics, and traces.

Run its standalone checks with:

```powershell
Push-Location fixtures/http-api
go test ./...
Pop-Location
```

Build the pinned local-development tag with `docker build -t sandtrap/http-api-fixture:0.1.0 fixtures/http-api`. See [fixtures/http-api/README.md](fixtures/http-api/README.md) for its HTTP/environment contracts and the maintainer-only K3s import procedure. Controller-owned deployment and immutable digest admission remain pending.

## Command reference

### `sandtrap-check`

Runs bounded local diagnostics through fixed Docker, WSL2, Kubernetes, and repository-file operations. The read-only commands return `0` when every check passes, `1` when a check or read fails, and `2` for invalid arguments. Run it from the repository or a nested directory so the `file` command can locate `go.mod` and enforce repository containment.

```powershell
go run ./cmd/sandtrap-check docker --compose
go run ./cmd/sandtrap-check wsl
go run ./cmd/sandtrap-check kubernetes --events
go run ./cmd/sandtrap-check file README.md
```

`docker` accepts optional `--container <name-or-id>` and `--logs`; logs require a container and are limited to 200 lines. `file` accepts exactly one repository-relative regular file, rejects traversal and symlinks, and caps output at 1 MiB.

`sandtrap-check cleanup [--force] <container>` is the only mutating subcommand. It refuses removal unless Docker inspection returns exactly one container labeled `com.sandtrap.disposable-test=true`, and it removes that container by immutable ID without deleting images, networks, or volumes.

### `sandtrap migrate`

Runs every ordered `NNNN_name.sql` file from `--dir` (default `/migrations`) using the standard `PGHOST`, `PGPORT`, `PGDATABASE`, `PGUSER`, `PGPASSWORD`, and `PGSSLMODE` environment variables. It waits up to `--lock-timeout` (default `60s`) for the Sandtrap advisory lock, verifies SHA-256 checksums against `schema_migrations`, and commits each migration and ledger insertion atomically. Applied matching migrations are skipped; missing, altered, transaction-wrapped, or malformed migrations fail without exposing SQL or credentials.

The command is the non-interactive Job entrypoint. Maintainers normally materialize and wait for that Job with the immutable local image identifier:

```bash
runner_id=$(docker image inspect --format '{{.Id}}' sandtrap-controller:0.1.0)
scripts/run-postgres-migrations.sh --runner-id "$runner_id"
```

`scripts/run-postgres-migrations.sh` accepts `--image`, `--namespace`, and `--timeout`. It creates an immutable ConfigMap and Job named from the migration-content and runner-image checksum, reuses an already successful Job, retains a failed Job for diagnosis, prints bounded sanitized runner logs, and exits nonzero unless the exact bundle completes.

`internal/migration.Run(ctx, connectionConfig, config)` is the reusable runner contract behind the command. It copies the caller-provided `*pgx.ConnConfig`, requires a migration directory, defaults a non-positive programmatic lock timeout to 60 seconds, opens and closes its own connection, and returns sanitized errors without mutating caller-owned configuration.

### `sandtrap platform status`

Reports controller, Kubernetes, PostgreSQL migration, platform workload, and observability-backend health. It prints a table by default and exits nonzero when the platform is degraded or unhealthy.

The command connects to `http://127.0.0.1:8080` by default. On the K3s host, keep this port-forward running in a separate terminal:

```bash
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
```

Then run:

```bash
go run ./cmd/sandtrap platform status
go run ./cmd/sandtrap platform status --output json
```

Use `--controller-url <url>` or `SANDTRAP_CONTROLLER_URL` when the maintainer-only controller endpoint is available at a different address. Supported output formats are `table` and `json`.

Infrastructure is applied from the dedicated Linux host after K3s bootstrap. See `infra/README.md` for the required sequence. Do not run it against a production cluster.

For host setup, service operations, backups, and direct maintainer telemetry access, read `docs/Docs/Maintainer Runbook — Control Plane and Telemetry.md`.

Before running any setup steps, install OpenTofu, Helm, and Docker inside the target Ubuntu environment with `docs/Docs/Ubuntu Host Toolchain Installation Guide.md`.

The phased implementation sequence, including the dedicated database workstream and mock-fixture strategy, is in `docs/Docs/Sandbox Platform — Implementation Roadmap.md`.

On the target host, `scripts/bootstrap-control-plane.sh --backup-confirmed` stages the namespace/operator, creates independent migrator/controller/backup Secrets directly in Kubernetes, applies the reviewed OpenTofu plan, establishes database ownership/grants, runs the checksum-addressed migration Job, and only then deploys the controller. It refuses to run without Ubuntu 24.04, required tools, K3s access, and explicit backup confirmation; it exits nonzero on any failed infrastructure, role, migration, or rollout step.

```bash
scripts/bootstrap-control-plane.sh --backup-confirmed
```

Use `--yes` for a reviewed non-interactive apply or `--skip-controller` to stop after infrastructure and metadata initialization. Existing role Secrets are reused after their usernames are validated, so reruns do not rotate credentials.

The controller initializes its PostgreSQL and Kubernetes lifecycle adapters in-cluster. CLI sandbox commands are not wired to these HTTP endpoints yet; use the maintainer-only API examples above until that next roadmap step is complete.
