# Sandbox Platform — Implementation Roadmap

This roadmap supersedes the earlier single-stream implementation plan. It makes the database a prerequisite workstream, builds the platform foundation with Sandtrap-owned OpenTofu/Helm and fixtures, and records the maintainer-owned mock-app image discovery task. InfraBuilder remains a later, consumer-facing scaffolding option—not a dependency for bringing the platform itself up.

## Progress Snapshot

**Updated:** 2026-08-21

| Workstream | Status | Evidence / next action |
| --- | --- | --- |
| Phase 0 — Database Foundation | Live baseline healthy; source/live drift | Verified 2026-08-22: CNPG healthy, 20 GiB PVC, migrator-owned schema, controller DML allowed / DDL denied, `postgres.connection`+`postgres.schema` healthy. Gaps: live Secrets/Job still use pre-ADR names (`…-migration`, no backup role/Secret); migration Job is shell/`psql` without checksum ledger; this clone’s OpenTofu state only tracks the namespace (Helm releases exist in-cluster). |
| Phase 1 — Host and Observability Foundation | Acceptance gate passed | K3s services are deployed and the bounded smoke test located correlated logs, metrics, and traces. Further telemetry ergonomics are checkpointed on `feature/complete-telemetry` and intentionally paused. |
| Phase 2 — Control Plane and Sandbox Lifecycle | In progress | CLI create/inspect/list/destroy and scoped logs query are wired to the controller API. Expiry controller and traces/metrics query adapters remain. |
| Phase 3 — Mock Infrastructure Fixtures | In progress, pre-gate development only | The first Sandtrap-owned HTTP/API fixture is implemented with OTLP telemetry and bounded manifests; controller provisioning, isolation validation, digest admission, and teardown remain gated by Phase 2. |
| Maintainer mock-image discovery | Not started | Can proceed independently, but catalog admission remains gated by Phase 3 checks. |
| Post-phase WSL-native checkout relocation | Nearly complete | WSL-native clone is the active Cursor workspace. LF git config and Go/shell validation passed. Archive or delete the Windows tree when no unique files remain; retarget `origin` afterward. |

## Phase 0 — Database Foundation (blocker)

**Status:** Operational baseline deployed; live verification run 2026-08-22 (source/live drift remains)

**Goal:** establish PostgreSQL as the platform metadata system of record (roles, migrations, persistence) before treating the control plane as database-backed.

1. **Complete:** Create ADR 0002 for PostgreSQL delivery, access, backup/restore, migrations, and retention. Early design consulted InfraBuilder's PostgreSQL scaffold as a non-binding reference only; Sandtrap's CloudNativePG release and secret-outside-state boundary are owned in this repository.
2. **Complete in source; deployment verification pending:** Define the platform database boundary:
   - database name: `sandtrap_control`;
   - migration role: schema creation and migration execution only;
   - controller role: least-privilege read/write access to platform tables, with no schema changes;
   - no raw logs, traces, or metrics in PostgreSQL.
3. **Complete in source; deployment verification pending:** Replace the administrator/application-owner deployment with independent migrator, controller, and backup Kubernetes Secrets created outside OpenTofu state. CloudNativePG retains a separate generated emergency credential that is not injected into application workloads.
4. **Complete in source; deployment verification pending:** Run append-only migrations through a checksum-addressed, non-root Kubernetes Job with an advisory lock and atomic `schema_migrations` ledger updates. Bootstrap waits for that exact Job before rolling the controller and no longer executes application SQL with `kubectl exec`.
5. **Deferred / not for platform bootstrap:** Do not integrate InfraBuilder's PostgreSQL scaffold into Sandtrap's control-plane delivery. That project is Terraform- and Go-script oriented and better suited later as consumer scaffolding. Platform PostgreSQL already conflicts with its disabled persistence and plaintext password inputs; keep delivery on Sandtrap's OpenTofu + CloudNativePG path.
6. **Complete for Phase 0:** PostgreSQL uses a 20 GiB local persistent volume and bootstrap requires `--backup-confirmed` for `/var/lib/rancher/k3s`.
7. **Deferred to later (after durable metadata exists):** Logical backup automation and a disposable restore drill with verified schema plus controller-role connection. Host-volume backup confirmation is enough until the control plane writes inventory worth recovering; a near-empty schema does not justify a Phase 0 restore gate.

**Phase 0 verification (2026-08-22):**
- **Pass:** Cluster/CNPG healthy; `sandtrap-postgresql-1` Ready; PVC `sandtrap-postgresql-1` Bound 20 Gi; DB `sandtrap_control` owned by `sandtrap_migrator`; platform tables present with FKs/indexes; ledger row `0001_platform_metadata`.
- **Pass:** Controller Secret identity is `sandtrap_controller`; DML probe succeeded (rolled back); `CREATE TABLE` / `ALTER TABLE` / `DROP TABLE` / `CREATE ROLE` denied; controller Deployment uses only `sandtrap-controller-database` (not migrator/emergency); `/readyz` reports `postgres.connection` and `postgres.schema` healthy.
- **Pass:** Local OpenTofu state in this clone contains no database passwords/URIs (also contains almost no managed resources—see gap).
- **Gap:** Live Secrets are `sandtrap-postgresql-migration` + `sandtrap-postgresql-controller`; source expects `…-migrator` + `…-backup`. No `sandtrap_backup` role or `sandtrap-postgresql-backup` Secret on the cluster.
- **Gap:** Completed Job `sandtrap-migration-0001` is the older shell/`psql` runner (CNPG image, no bundle checksum annotations, no `checksum` column). Source expects the checksum-addressed controller `migrate` Job.
- **Gap:** Bootstrap still uses `kubectl exec` for emergency `role-contract.sql` only; application SQL on the live host was applied by the old Job, not the current runner.
- **Gap:** Re-bootstrap from this WSL clone failed to adopt existing Helm releases (`cannot re-use a name that is still in use`); `tofu state` currently lists only `kubernetes_namespace_v1.platform`.

**Phase 0 remaining:** reconcile live cluster to current Secret names / backup role / checksum migration runner, or import existing Helm releases into OpenTofu state and re-run the current bootstrap path. Restore drill remains deferred.

**Gate:** do not describe the control plane as matching the current ADR/source boundary until the Secret/Job drift above is closed. Functional DB-backed controller use is already possible on the live baseline. Restore-drill evidence is not required to exit Phase 0.

## Phase 1 — Host and Observability Foundation

**Status:** Acceptance gate passed; optional telemetry hardening paused

**Goal:** create the single-node K3s baseline without coupling it to unfinished control-plane code.

1. Complete the Ubuntu toolchain installation and run the host preflight.
2. Use OpenTofu to install K3s-local PostgreSQL, Loki, Tempo, Prometheus, and the OTel Collector.
3. Validate local persistent volumes, seven-day telemetry retention, backup coverage of `/var/lib/rancher/k3s`, and direct maintainer-only backend access.
4. Verify OTel gateway enrichment: platform signals receive `telemetry.origin=platform`; workload signals receive `telemetry.origin=sandbox` plus trusted Kubernetes-derived sandbox identifiers.

**Gate:** an instrumented fixture must produce a log, metric, and trace that can be located through bounded maintainer queries.

## Phase 2 — Control Plane and Sandbox Lifecycle

**Status:** In progress

**Goal:** convert the current Go contracts into an operable platform service.

1. **Complete:** Implement PostgreSQL repository adapters for sandbox, resource, lifecycle-operation, event, and telemetry-reference records.
2. **Complete:** Implement Kubernetes adapters that create and delete a namespace, service account, resource quota, default-deny policy, and required telemetry/DNS egress rules per sandbox.
3. **Complete:** Wire CLI commands to the controller API: create, inspect, list, destroy, and scoped telemetry query (logs via Loki; traces/metrics adapters still pending under item 5).
4. Run the expiry controller every five minutes. It must claim an idempotent expiry operation, delete namespace-owned resources, record the lifecycle event, and preserve metadata/telemetry for seven days.
5. Restrict direct Loki, Tempo, and Prometheus access to maintainers; finish traces/metrics query adapters so only metadata-authorized, sandbox-scoped queries go through the CLI.

**Gate:** two owners can create isolated sandboxes, cannot retrieve each other’s telemetry, and one idle sandbox tears down without deleting its retained record.

## Phase 3 — Mock Infrastructure Fixtures

**Status:** In progress; fixture development only until the Phase 2 gate passes

**Goal:** make repeatable, telemetry-rich mock environments easy to launch without admitting arbitrary infrastructure.

Own fixtures in-tree under `fixtures/`. Do not wire InfraBuilder (Terraform + Go local-service CLI) into platform bootstrap or Phase 0–2 delivery. Revisit InfraBuilder later only as an optional consumer scaffold once the platform contract is stable.

1. **Complete:** Land the Sandtrap-owned `fixtures/http-api` workload (early constraint ideas drawn from InfraBuilder's sample-app manifests, without copying Terraform state, k3d context, ingress, ArgoCD configuration, `.env.local`, or generated state). Runnable application source is Sandtrap-owned.
2. **Complete:** Add OTel SDK/exporter configuration and a synthetic request mode to the fixture.
3. **Partial:** Finish a namespace-neutral, resource-bounded Sandtrap manifest and versioned local image for the first fixture. Immutable digest admission, platform-created quota/NetworkPolicy integration, and deployment through the Sandtrap resource contract remain blocked on Phase 2.
4. Add a second fixture only after the first validates the contract: a dependency emulator or synthetic worker that exercises logs, metrics, traces, and bounded failure behavior.
5. Record each fixture as a supported catalog resource with inputs, limits, telemetry attributes, lifecycle behavior, and teardown ownership.

**Gate:** the fixture can be provisioned, emit correlated telemetry, be destroyed idempotently, and be recreated from its declared specification.

## Maintainer Task — Discover Mock Application Base Images

**Owner:** maintainer

Find and evaluate candidates for three deliberately small base-image categories:

- HTTP/API mock with health and readiness endpoints;
- dependency/service emulator suitable for controlled failure scenarios;
- synthetic workload emitter.

For each candidate, record image name and immutable digest, license, supported CPU architecture, compressed size, default user, health endpoint, configurable ports/environment, telemetry support, maintenance activity, known credentials/defaults, and local-import compatibility with K3s.

Select only images that run without privileged mode, do not require production credentials, have bounded resource needs, and can be instrumented or wrapped with OTel. Do not add a candidate to the catalog until it passes the Phase 3 isolation and teardown checks.

## Post-Phase Maintainer Task — Move Development Checkout to WSL-Native Filesystem

**Status:** Nearly complete — Cursor is on the WSL tree; Windows-tree archive/delete remains

**Goal:** make `~/projects/sandtrap` on the Ubuntu WSL filesystem the canonical development checkout so Linux-targeted commands no longer cross DrvFS (`/mnt/c/...`).

**Current finding:** shared Windows/WSL checkout guardrails reduced line-ending and Git-state churn, but WSL still warns against running Linux tooling across filesystems. A WSL-native clone is now the standard layout. Keep `.gitattributes` and `.editorconfig` for LF hygiene when Windows editors open the tree through `\\wsl$\...`. Do not move or copy an existing `.git` directory from DrvFS onto ext4; create a fresh clone instead.

1. **Complete:** Checkpointed the Windows checkout at `C:\Users\bulme\Projects\sandtrap` on `master` (`e695a6f`) with a clean working tree. No network `origin` was configured; the recoverable source for the clone was the Windows tree itself. Local branch `feature/complete-telemetry` remains available via the clone's `origin`.
2. **Complete:** Created a fresh WSL-native clone at `/home/bulme/projects/sandtrap` on ext4 with `git clone --no-hardlinks` (not a DrvFS move of `.git`). Active branch: `master`.
3. **Complete:** Inventoried ignored local-only state. Copied `.obsidian/` into the WSL clone. Skipped regenerable caches (`.gocache`, `.gomodcache`, `.tmp`). No secrets or kube/tofu notes required migration.
4. **Complete:** Retired the Windows path as the active workspace. Maintainer tooling runs from `/home/bulme/projects/sandtrap`; Cursor is open against the WSL tree.
5. **Complete:** LF contract on the WSL clone: `core.autocrlf=false`, `core.eol=lf`, `core.filemode=true`.
6. **Complete (partial OpenTofu):** From `/home/bulme/projects/sandtrap`: clean `git status`, LF working tree, `git diff --check`, shell syntax, `gofmt`, and `go test ./...` passed with Go 1.24.13. OpenTofu `fmt -check` is available; `tofu validate` still needs a provider init in this clone (`tofu init` under `infra/`).
7. **Deferred:** Archive or delete `C:\Users\bulme\Projects\sandtrap` only after Cursor is opened on the WSL path and no unique Windows-only files remain.

**Note:** The WSL clone's `origin` currently points at `/mnt/c/Users/bulme/Projects/sandtrap`. After the Windows tree is retired, retarget `origin` to the real hosting remote (or leave it unset until one exists).

**Gate:** Linux-targeted maintainer commands run from a WSL-native path with no DrvFS cross-filesystem warnings. Windows remains optional for editing only through the WSL path.

## Sequencing Summary

```text
Database foundation
        ↓
Host + observability baseline
        ↓
Control-plane adapters + lifecycle
        ↓
Mock infrastructure fixtures (Sandtrap-owned)
        ↓
Curated mock-app image catalog
        ↓
WSL-native checkout relocation
        ↓
(optional later) InfraBuilder as consumer scaffolding
```

The database track is intentionally first: it is the prerequisite for reliable ownership, idempotency, lifecycle history, telemetry authorization, and a future CMDB projection. InfraBuilder is intentionally last and consumer-scoped so foundation work does not depend on its Terraform/Go tooling.
