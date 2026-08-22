# Sandbox Platform — Implementation Roadmap

This roadmap supersedes the earlier single-stream implementation plan. It makes the database a prerequisite workstream, treats InfraBuilder as a source of reusable scaffolds and disposable fixtures, and records the maintainer-owned mock-app image discovery task.

## Progress Snapshot

**Updated:** 2026-08-21

| Workstream | Status | Evidence / next action |
| --- | --- | --- |
| Phase 0 — Database Foundation | Migration boundary implemented; recovery hardening incomplete | Declarative roles and independent Secrets are implemented. The checksum-addressed migration Job, advisory lock, atomic ledger, and rollout gate are implemented in source; deployment verification, privilege integration checks, backup automation, and restore-drill evidence remain. |
| Phase 1 — Host and Observability Foundation | Acceptance gate passed | K3s services are deployed and the bounded smoke test located correlated logs, metrics, and traces. Further telemetry ergonomics are checkpointed on `feature/complete-telemetry` and intentionally paused. |
| Phase 2 — Control Plane and Sandbox Lifecycle | In progress | PostgreSQL and Kubernetes adapters are wired into owner-scoped controller create/inspect/list/destroy endpoints. CLI and scoped telemetry-query wiring remain. |
| Phase 3 — Mock Infrastructure Fixtures | In progress, pre-gate development only | The first Sandtrap-owned HTTP/API fixture is implemented with OTLP telemetry and bounded manifests; controller provisioning, isolation validation, digest admission, and teardown remain gated by Phase 2. |
| Maintainer mock-image discovery | Not started | Can proceed independently, but catalog admission remains gated by Phase 3 checks. |
| Post-phase WSL-native checkout relocation | In progress | Fresh clone exists at `/home/bulme/projects/sandtrap` on ext4. LF git config and Go/shell validation passed from WSL. Open Cursor against the WSL path next; keep the Windows tree until that switch is confirmed, then archive/delete it. |

## Phase 0 — Database Foundation (blocker)

**Status:** Operational baseline deployed; planned hardening incomplete

**Goal:** establish PostgreSQL as a reliable platform metadata system of record before the control plane is connected to it.

1. **Complete:** Create ADR 0002 for PostgreSQL delivery, access, backup/restore, migrations, and retention. Use `C:\Users\bulme\infrabuilder\scaffolds\postgres` as a design input for the Helm release and database variables.
2. **Complete in source; deployment verification pending:** Define the platform database boundary:
   - database name: `sandtrap_control`;
   - migration role: schema creation and migration execution only;
   - controller role: least-privilege read/write access to platform tables, with no schema changes;
   - no raw logs, traces, or metrics in PostgreSQL.
3. **Complete in source; deployment verification pending:** Replace the administrator/application-owner deployment with independent migrator, controller, and backup Kubernetes Secrets created outside OpenTofu state. CloudNativePG retains a separate generated emergency credential that is not injected into application workloads.
4. **Complete in source; deployment verification pending:** Run append-only migrations through a checksum-addressed, non-root Kubernetes Job with an advisory lock and atomic `schema_migrations` ledger updates. Bootstrap waits for that exact Job before rolling the controller and no longer executes application SQL with `kubectl exec`.
5. Adapt—not copy—the InfraBuilder PostgreSQL scaffold: its current `values.yaml.tpl` disables persistence and accepts plaintext Terraform password values, both of which conflict with Sandtrap's local-volume and secret-outside-state requirements.
6. **Partial:** PostgreSQL uses a 20 GiB local persistent volume and bootstrap requires backup confirmation. Record a completed restore drill with a verified schema and controller-role connection.

**Gate:** do not describe the control plane as operational or deploy a controller with database credentials until the migration job, roles, and restore drill succeed.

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

1. **Implemented locally; wiring pending:** Implement PostgreSQL repository adapters for sandbox, resource, lifecycle-operation, event, and telemetry-reference records.
2. **Implemented locally; wiring pending:** Implement Kubernetes adapters that create and delete a namespace, service account, resource quota, default-deny policy, and required telemetry/DNS egress rules per sandbox.
3. **Controller API complete; CLI pending:** Wire CLI commands to the controller API: create, inspect, list, destroy, and scoped telemetry query.
4. Run the expiry controller every five minutes. It must claim an idempotent expiry operation, delete namespace-owned resources, record the lifecycle event, and preserve metadata/telemetry for seven days.
5. Restrict direct Loki, Tempo, and Prometheus access to maintainers; expose only metadata-authorized, sandbox-scoped queries through the CLI.

**Gate:** two owners can create isolated sandboxes, cannot retrieve each other’s telemetry, and one idle sandbox tears down without deleting its retained record.

## Phase 3 — Mock Infrastructure Fixtures

**Status:** In progress; fixture development only until the Phase 2 gate passes

**Goal:** make repeatable, telemetry-rich mock environments easy to launch without admitting arbitrary infrastructure.

Use `C:\Users\bulme\infrabuilder` as the scaffolding solution. Its `sample-app`, `scaffolds\k3`, and local-service CLI provide the source material for fixture generation; its PostgreSQL scaffold supports the separate database track.

1. **Complete:** Adapt the InfraBuilder sample-app constraints into the Sandtrap-owned `fixtures/http-api` directory without reusing Terraform state, k3d context, ingress, ArgoCD configuration, `.env.local`, or generated state. InfraBuilder contained manifests but no application source, so the runnable fixture source is Sandtrap-owned.
2. **Complete:** Add OTel SDK/exporter configuration and a synthetic request mode to the fixture.
3. **Partial:** Adapt InfraBuilder's K3 templates from k3d-specific deployment assumptions to a namespace-neutral, resource-bounded Sandtrap manifest and versioned local image. Immutable digest admission, platform-created quota/NetworkPolicy integration, and deployment through the Sandtrap resource contract remain blocked on Phase 2.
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

**Status:** In progress — clone and validation complete; Cursor workspace switch and Windows-tree retirement remain

**Goal:** make `~/projects/sandtrap` on the Ubuntu WSL filesystem the canonical development checkout so Linux-targeted commands no longer cross DrvFS (`/mnt/c/...`).

**Current finding:** shared Windows/WSL checkout guardrails reduced line-ending and Git-state churn, but WSL still warns against running Linux tooling across filesystems. A WSL-native clone is now the standard layout. Keep `.gitattributes` and `.editorconfig` for LF hygiene when Windows editors open the tree through `\\wsl$\...`. Do not move or copy an existing `.git` directory from DrvFS onto ext4; create a fresh clone instead.

1. **Complete:** Checkpointed the Windows checkout at `C:\Users\bulme\Projects\sandtrap` on `master` (`e695a6f`) with a clean working tree. No network `origin` was configured; the recoverable source for the clone was the Windows tree itself. Local branch `feature/complete-telemetry` remains available via the clone's `origin`.
2. **Complete:** Created a fresh WSL-native clone at `/home/bulme/projects/sandtrap` on ext4 with `git clone --no-hardlinks` (not a DrvFS move of `.git`). Active branch: `master`.
3. **Complete:** Inventoried ignored local-only state. Copied `.obsidian/` into the WSL clone. Skipped regenerable caches (`.gocache`, `.gomodcache`, `.tmp`). No secrets or kube/tofu notes required migration.
4. **Remaining:** Retire the Windows path as the active workspace:
   - stop running Bash, Go, OpenTofu, Helm, Docker, and Kubernetes validation from `/mnt/c/.../sandtrap`;
   - open Cursor against the WSL tree via Remote-WSL or `\\wsl$\Ubuntu\home\bulme\projects\sandtrap`.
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
Mock infrastructure fixtures
        ↓
Curated mock-app image catalog
        ↓
WSL-native checkout relocation
```

The database track is intentionally first: it is the prerequisite for reliable ownership, idempotency, lifecycle history, telemetry authorization, and a future CMDB projection.
