# Sandbox Platform — Implementation Roadmap

This roadmap supersedes the earlier single-stream implementation plan. It makes the database a prerequisite workstream, builds the platform foundation with Sandtrap-owned OpenTofu/Helm and fixtures, and records the maintainer-owned mock-app image discovery task. InfraBuilder remains a later, consumer-facing scaffolding option—not a dependency for bringing the platform itself up.

**Engineering standard:** first-party maintainer operations are implemented in Go (`cmd/sandtrap-ops`, `internal/ops/...`) with injectable runners and coverage gates. Do not add Bash maintainer logic—see [ADR 0003](../architecture/adr/0003-migrate-ops-scripts-to-go.md). Repository shim retirement is complete; **host contract verification** of bootstrap and Phase 0–3 gates remains open on each Ubuntu + K3s machine.

## Progress Snapshot

**Updated:** 2026-08-23

| Workstream | Status | Evidence / next action |
| --- | --- | --- |
| Maintainer ops in Go (ADR 0003) | Phases 0–6 complete in repo; host contract verification open | `sandtrap-ops` is the only maintainer entrypoint (Bash shims deleted). Still prove bootstrap + checksum/privilege/backup contracts and Phase 2/3 gates on the Ubuntu host — see Ops host contract verification. |
| Phase 0 — Database Foundation | Complete (operator image import in Go) | Roles, checksum migration, least privilege, scheduled backup, restore drill, and backup-freshness probe are in source. On the Ubuntu host run `go run ./cmd/sandtrap-ops image publish` (or `sandtrap-ops bootstrap`) so live `platform status` exposes `kubernetes.postgresql_backup`. |
| Phase 1 — Host and Observability Foundation | Acceptance gate passed | K3s services are deployed and the bounded smoke test located correlated logs, metrics, and traces. Observability Helm releases are now declared through ArgoCD Applications ([ADR 0004](../architecture/adr/0004-gitops-argocd-control-plane.md)). |
| GitOps — ArgoCD control plane | In repository; host gate open | ArgoCD installs through OpenTofu; bootstrap applies the app-of-apps root; controller image publishes to GHCR ([ADR 0005](../architecture/adr/0005-controller-image-ghcr.md)). Prove sync health and observability pods on the Ubuntu host. |
| Phase 2 — Control Plane and Sandbox Lifecycle | Complete in repository; host gate proof remains | Lifecycle API/CLI, scoped logs/traces/metrics, and five-minute idle expiry are wired. On the Ubuntu host, run `go run ./cmd/sandtrap-ops image publish`, then the gate procedure below. |
| Phase 3 — Mock Infrastructure Fixtures | In progress; host gate open | Controller admit/provision is in repo for `http_api_fixture` and drafted `dependency_emulator`. On the Ubuntu host prove the first fixture gate; second fixture host validation follows. |
| Maintainer mock-image discovery | Not started | Can proceed independently, but catalog admission remains gated by Phase 3 checks. |
| Post-phase WSL-native checkout relocation | Nearly complete | WSL-native clone is the active Cursor workspace. LF git config and Go validation passed. Archive or delete the Windows tree when no unique files remain; retarget `origin` afterward. |

### Still required on the Ubuntu + K3s host

1. `sandtrap-ops bootstrap --backup-confirmed` (or staged equivalent)
2. Checksum migration + privilege Jobs
3. Backup freshness + restore drill
4. Phase 2 and Phase 3 fixture gates

Detail and status tracking: [Ops host contract verification](#ops-host-contract-verification-still-required).

## Phase 0 — Database Foundation (blocker)

**Status:** Complete in repository. Local database/recovery gates passed 2026-08-22; backup Job labels and `go run ./cmd/sandtrap-ops image publish` close the live freshness rollout path. On each host, run the import command (or bootstrap) after pulling this revision so the running controller includes the probe.

**Goal:** establish PostgreSQL as the platform metadata system of record before treating the control plane as database-backed.

1. **Complete:** ADR 0002 defines PostgreSQL delivery, access, migrations, backup/recovery, and retention.
2. **Complete and deployed:** `sandtrap_migrator`, `sandtrap_controller`, and `sandtrap_backup` are distinct declarative roles backed by independent Secrets outside OpenTofu state. The emergency credential is not injected into workloads.
3. **Complete and deployed:** append-only migrations run through a checksum-addressed, non-root Job with advisory locking and atomic ledger updates. The deployed legacy ledger was adopted and now records the checked-in SHA-256 checksum.
4. **Complete and deployed:** a fresh controller-credential Job verifies required DML while prohibiting database/schema creation, role administration, object ownership, dangerous table privileges, and migration-ledger writes.
5. **Complete and deployed:** a daily custom-format logical backup CronJob writes validated artifacts and checksums to a separate 5 GiB PVC, retaining seven days. Bootstrap proves an initial backup before controller rollout. Job and pod templates both label `app.kubernetes.io/name=sandtrap-postgresql-backup` so status can select successful Jobs.
6. **Complete and evidenced:** the restore drill mounts the latest artifact read-only, restores into a same-major disposable PostgreSQL process, verifies the ledger/schema/index/foreign-key and controller-role contracts, and writes sanitized evidence under `docs/operations/postgres-restore-drills/`.
7. **Complete:** platform status degrades on a missing or older-than-26-hours successful backup Job (`succeeded >= 1`). Unit coverage and read-only batch RBAC are present. `go run ./cmd/sandtrap-ops image publish` builds, imports into K3s with sudo/root, applies manifests, and restarts the Deployment so `IfNotPresent` picks up the new layers. Bootstrap calls the same operation.

**Phase 0 acceptance evidence (2026-08-22):**

- OpenTofu imported the two existing Helm releases and applied `0 added, 2 changed, 0 destroyed`; all three managed roles report reconciled.
- Migration Job `sandtrap-migrate-f114c92e3798e3ea` completed and reported `0001_platform_metadata already applied` after checksum-ledger adoption.
- Privilege Job `sandtrap-db-privileges-c891a8907b9df8c6-20260822044747` passed using only the controller Secret.
- Backup `sandtrap_control-20260822T044803Z.dump` passed format validation with SHA-256 `a914ed1adf312fa34d321a469b79f9d09118c462e3b77d11a29ac9fae9d14400`.
- Restore evidence: `docs/operations/postgres-restore-drills/20260822T044818Z.md`.
- Focused Go tests (including `internal/ops` / `sandtrap-ops` coverage), Kubernetes client dry-run, OpenTofu formatting/validation, and repository whitespace checks pass.

Host backup coverage for `/var/lib/rancher/k3s` remains an operator precondition asserted with `--backup-confirmed`; repository automation cannot prove an external backup system is configured.

**Gate:** passed for database use in the local acceptance environment. Live backup freshness requires running `go run ./cmd/sandtrap-ops image publish` (or bootstrap) on the host and at least one successful labeled backup Job. Do not claim host-level recoverability on another machine until that host's backup coverage is confirmed and its own restore drill succeeds.
## Phase 1 — Host and Observability Foundation

**Status:** Acceptance gate passed; optional telemetry hardening paused

**Goal:** create the single-node K3s baseline without coupling it to unfinished control-plane code.

1. Complete the Ubuntu toolchain installation and run the host preflight.
2. Use OpenTofu to install K3s-local PostgreSQL, Loki, Tempo, Prometheus, and the OTel Collector.
3. Validate local persistent volumes, seven-day telemetry retention, backup coverage of `/var/lib/rancher/k3s`, and direct maintainer-only backend access.
4. Verify OTel gateway enrichment: platform signals receive `telemetry.origin=platform`; workload signals receive `telemetry.origin=sandbox` plus trusted Kubernetes-derived sandbox identifiers.

**Gate:** an instrumented fixture must produce a log, metric, and trace that can be located through bounded maintainer queries.

## Phase 2 — Control Plane and Sandbox Lifecycle

**Status:** Complete in repository. Host gate proof remains after controller image import.

**Goal:** turn the Go contracts into an operable single-node control plane: owners create and destroy isolated sandboxes through the CLI, query only their own telemetry, and idle sandboxes tear down automatically while retaining metadata and telemetry.

### Approach

Execute Phase 2 as four sequenced tracks. Do not start a later track until the previous track’s contracts are callable from the controller process. InfraBuilder and fixture catalog admission stay out of this phase; they consume the stable lifecycle and telemetry contracts afterward.

```text
Track A  Metadata + Kubernetes isolation adapters
    ↓
Track B  HTTP API + CLI operator surface (create/inspect/list/destroy)
    ↓
Track C  Ownership-scoped telemetry (logs → traces → metrics)
    ↓
Track D  Idle expiry loop (claim → delete namespace → retain metadata)
    ↓
Gate     Two-owner isolation + idle teardown retention proof on the host
```

**Execution rules:**

1. **Metadata first.** Every mutating lifecycle path writes PostgreSQL before or atomically with Kubernetes side effects; idempotency keys prevent double-create/double-destroy.
2. **Namespace is the isolation boundary.** Quotas, default-deny NetworkPolicy, and DNS/OTLP egress are applied by the controller, not by callers.
3. **Telemetry is never a raw backend hop for owners.** The CLI calls the controller; the controller checks ownership, injects sandbox filters, then queries Loki/Tempo/Prometheus.
4. **Expiry is claim-then-delete.** Only one worker may claim `expire:<sandbox-id>`; namespace deletion is idempotent; `torn_down` retains the sandbox row and related history.
5. **Prove on the dedicated host.** Unit tests cover adapters and the scheduler; the Phase 2 gate is a maintainer procedure against the live K3s control plane after `go run ./cmd/sandtrap-ops image publish`.

### Tracks and checklist

#### Track A — Persistence and isolation

1. **Complete:** PostgreSQL repository adapters for sandbox, resource, lifecycle-operation, event, and telemetry-reference records.
2. **Complete:** Kubernetes adapters that create and delete a namespace, service account, resource quota, default-deny policy, and required telemetry/DNS egress rules per sandbox.

#### Track B — Operator surface

3. **Complete:** Wire CLI commands to the controller API: create, inspect, list, destroy. Actor identity is provisional via `X-Sandtrap-Actor-ID` / `--owner` (maintainer-only, not delegated auth).

#### Track C — Authorized telemetry

4. **Complete:** Scoped telemetry query for logs (Loki), traces (Tempo TraceQL search), and metrics (Prometheus `query_range`). Required filter: `telemetry.origin="sandbox"` and `sandbox.id=<id>` (backend-specific label/attribute forms). Direct backend port-forwards remain maintainer debugging only.

#### Track D — Idle expiry

5. **Complete:** `ExpireIdle` claims an idempotent expiry, deletes the namespace-owned compute, records `sandbox_torn_down`, and leaves the metadata row in `torn_down` (telemetry backends retain seven days independently).
6. **Complete:** Controller process runs `ExpiryScheduler` immediately on start and every five minutes (`SANDTRAP_EXPIRY_INTERVAL` overrides for diagnostics). Failures are logged; the HTTP server continues serving.

### Gate procedure (host)

After importing the rebuilt controller image:

1. As owner A: `sandbox create`, emit fixture or sample telemetry, `telemetry query` for logs/traces/metrics — succeed.
2. As owner B: create a second sandbox; attempt `telemetry query` and `inspect` against A’s sandbox ID — expect forbidden / not listed.
3. Force or wait for idle expiry on one sandbox (`expires_at` in the past, or shortened `SANDTRAP_EXPIRY_INTERVAL` in a disposable test deployment): namespace gone; `inspect` still returns `torn_down` metadata; telemetry references remain queryable within retention.

**Gate:** two owners can create isolated sandboxes, cannot retrieve each other’s telemetry, and one idle sandbox tears down without deleting its retained record.

## Phase 3 — Mock Infrastructure Fixtures

**Status:** In progress. `http_api_fixture` controller admit/provision is in repo (host gate open). Second fixture `dependency_emulator` is drafted in-repo (workload + OTel + catalog + provisioner); host validation after the first fixture gate.

**Goal:** make repeatable, telemetry-rich mock environments easy to launch without admitting arbitrary infrastructure.

Own fixtures in-tree under `fixtures/`. Do not wire InfraBuilder (Terraform + Go local-service CLI) into platform bootstrap or Phase 0–2 delivery. Revisit InfraBuilder later only as an optional consumer scaffold once the platform contract is stable.

1. **Complete:** Land the Sandtrap-owned `fixtures/http-api` workload (early constraint ideas drawn from InfraBuilder's sample-app manifests, without copying Terraform state, k3d context, ingress, ArgoCD configuration, `.env.local`, or generated state). Runnable application source is Sandtrap-owned.
2. **Complete:** Add OTel SDK/exporter configuration and a synthetic request mode to the fixture (same component as the workload).
3. **Complete (fixture domain):** Namespace-neutral, resource-bounded manifests under `fixtures/http-api/k8s` and versioned local image tag `sandtrap/http-api-fixture:0.1.0`, with machine-readable contract in `fixtures/http-api/catalog.json` (`internal/catalog`).
4. **Complete (controller domain):** Immutable digest admission, apply Deployment/Service into the platform-created namespace (quota/NetworkPolicy from sandbox create), `metadata.CreateResource`, and CLI/API `resource create` / `POST …/resources`. Failures use `FailOperation` so sandbox state stays running.
5. **Complete in repository (draft; host gate pending):** Second fixture `fixtures/dependency-emulator` (`dependency_emulator`): dependency/service emulator with bounded latency/failure, OTel, `catalog.json`, and controller provisioner. Validate on the host after the `http_api_fixture` gate.
6. Record each additional fixture as a supported catalog resource with inputs, limits, telemetry attributes, lifecycle behavior, and teardown ownership (`catalog.json` per fixture).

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
6. **Complete (partial OpenTofu):** From `/home/bulme/projects/sandtrap`: clean `git status`, LF working tree, `git diff --check`, `gofmt`, and `go test ./...` passed with Go 1.24.13. OpenTofu `fmt -check` is available; `tofu validate` still needs a provider init in this clone (`tofu init` under `infra/`).
7. **Deferred:** Archive or delete `C:\Users\bulme\Projects\sandtrap` only after Cursor is opened on the WSL path and no unique Windows-only files remain.

**Note:** The WSL clone's `origin` currently points at `/mnt/c/Users/bulme/Projects/sandtrap`. After the Windows tree is retired, retarget `origin` to the real hosting remote (or leave it unset until one exists).

**Gate:** Linux-targeted maintainer commands run from a WSL-native path with no DrvFS cross-filesystem warnings. Windows remains optional for editing only through the WSL path.

## Engineering standard — Go maintainer operations

**Status:** Accepted practice ([ADR 0003](../architecture/adr/0003-migrate-ops-scripts-to-go.md)). Migration Phases 0–6 are landed in the repository (Bash shims retired). **Host contract verification remains open.**

**Why:** Bash maintainer scripts are historically hard to unit-test (heavy shell-outs, host/cluster mutation, inline checksum/templating contracts). Product surfaces were already Go with injectable runners. Ops now matches that model so CI can enforce coverage and race checks on bring-up logic.

**How to execute new work:**

1. Put new maintainer behavior in `internal/ops/<area>/` with a `commandRunner` (and narrow host readers) so unit tests assert argv sequences and payloads without a live cluster.
2. Expose it from `cmd/sandtrap-ops` with stable flags/exit codes; document the command in README in the same change (`document-new-interfaces`).
3. Prefer `go run ./cmd/sandtrap-ops …` in runbooks and agent instructions. Do not reintroduce `scripts/*.sh` maintainer entrypoints.
4. Meet ADR 0003 coverage thresholds (`internal/ops` ≥ 80%, `cmd/sandtrap-ops` ≥ 70%) and keep `go test -race` green for those packages.
5. Keep third-party installers under `infra/` and skill scaffolding scripts out of scope; they are not Sandtrap maintainer logic.

**Operator map (authoritative):**

| Operation | Command |
| --- | --- |
| Host preflight / K3s / WSL mount fix | `sandtrap-ops host preflight` · `install-k3s` · `ensure-wsl-docker-mount` |
| Password generation | `sandtrap-ops secrets gen-password` |
| Controller image publish + ArgoCD sync | `sandtrap-ops image publish` |
| Fixture image prepare / digest env | `sandtrap-ops fixture prepare [--kind …]` |
| Migrations / privileges / backup / restore drill | `sandtrap-ops postgres …` |
| Full foundation bring-up | `sandtrap-ops bootstrap --backup-confirmed` |

### Ops host contract verification (still required)

Deleting Bash shims does **not** close operator acceptance. CI unit/coverage tests fake runners; the following must still be proven on a dedicated Ubuntu + K3s host:

**Still required on the Ubuntu + K3s host**

1. `sandtrap-ops bootstrap --backup-confirmed` (or staged equivalent)
2. Checksum migration + privilege Jobs
3. Backup freshness + restore drill
4. Phase 2 and Phase 3 fixture gates

Expanded tracking:

| # | Contract | Command / procedure | Status |
| --- | --- | --- | --- |
| 1 | Disposable-host bootstrap post-conditions (namespace, CNPG, ArgoCD, migrate, privileges, backup proof, GHCR publish, ArgoCD apps healthy) | `go run ./cmd/sandtrap-ops bootstrap --backup-confirmed` | Open |
| 2 | Checksum migration + controller privilege Jobs | `sandtrap-ops postgres migrate` / `verify-privileges` | Open on each new host |
| 3 | Backup freshness + restore drill evidence | Labeled backup Job; `sandtrap-ops postgres restore-drill` | Open per host (evidence under `docs/operations/postgres-restore-drills/`) |
| 4 | Controller image publish + ArgoCD sync + live `platform status` backup probe | `sandtrap-ops image publish`; `kubectl -n argocd get applications` | Open after each controller or GitOps change |
| 5 | Phase 2 lifecycle gate (two owners, telemetry isolation, idle expiry) | Roadmap Phase 2 gate procedure | Open |
| 6 | Phase 3 fixture gates (`http_api_fixture`, then `dependency_emulator`) | Runbook §9 / `fixture prepare` | Open |

Track progress by updating this table when a host drill succeeds; do not mark ADR 0003 acceptance criterion 5 met until row 1 is evidenced.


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
Retire Bash ops shims (ADR 0003 Phase 6) — complete in repo
        ↓
Ops host contract verification (bootstrap + Phase 0–3 gates)
        ↓
(optional later) InfraBuilder as consumer scaffolding
```

Cross-cutting: all new maintainer automation lands in Go (`sandtrap-ops`) with tests—not Bash. The database track remains first for ownership, idempotency, lifecycle history, and telemetry authorization. InfraBuilder stays last and consumer-scoped. Host contract verification (see table above) stays open until proven on the Ubuntu + K3s machine even after shim deletion.

**Deferred (not sequenced):** agent-accessible external k3s lab for Cloud Agent testing — see [Agent-Accessible K3s Test Environment — Plan](Agent-Accessible%20K3s%20Test%20Environment%20%E2%80%94%20Plan.md). Host gates stay on the dedicated Ubuntu + K3s machine until that plan is un-tabled.
