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
| Post-phase Windows/WSL shared-checkout guardrails | In progress | Guardrail branch created; repository LF/editor rules, local Git settings, portable WSL instructions, and the standard WSL Go 1.24.13 toolchain are implemented. Broad normalization remains. |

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

## Post-Phase Maintainer Task — Harden the Windows/WSL Shared Checkout

**Status:** In progress on `codex/wsl-shared-checkout-guardrails`; broad normalization remains deferred until active changes are checkpointed

**Goal:** retain the checkout at `C:\Users\bulme\Projects\sandtrap` while making Windows editors, Windows Git, WSL Git, and Linux-targeted commands operate against a deterministic repository contract.

**Current finding:** a WSL-native clone is not presently required. The Git index uses LF, but the working tree contains CRLF and mixed-line-ending files because the repository has no `.gitattributes` or `.editorconfig` and Windows Git inherits `core.autocrlf=true`. WSL then reports some of those files as modified. The DrvFS mount currently exposes shell scripts as executable, and repository-local `core.filemode=false` prevents permission-bit churn on the Windows filesystem.

1. Checkpoint the existing Windows checkout:
   - commit or otherwise preserve all intended tracked and untracked work;
   - compare `git status` from Windows and WSL so line-ending-only differences are identified;
   - require a clean `git status` before normalization.
2. **Implemented on the guardrail branch; normalization pending:** Add repository-owned text rules:
   - add `.gitattributes` with LF as the default for text files and explicit CRLF exceptions only for Windows-only scripts;
   - mark binary formats as `-text` when they are introduced;
   - add `.editorconfig` with `end_of_line = lf`, a final newline, and the repository's existing indentation conventions;
   - make the attributes authoritative so correctness does not depend on each maintainer's global Git configuration.
3. **Applied to the current checkout:** Pin safe repository-local Git behavior for the shared checkout:
   - set `core.autocrlf=false`, `core.eol=lf`, and retain `core.filemode=false`;
   - avoid simultaneous Windows and WSL Git operations against the shared `.git` directory;
   - use one Git implementation for routine work where practical, while requiring both implementations to report the same clean state.
4. Normalize line endings as an isolated maintenance change:
   - run `git add --renormalize .` only after functional work is checkpointed;
   - inspect the complete staged diff and exclude unrelated content changes;
   - keep normalization separate from feature commits so it can be reviewed or reverted independently.
5. **Partial:** Standardize the Windows/WSL execution boundary:
   - edit files from Windows or a WSL-aware editor, but always save repository text as LF;
   - run Bash, Go, OpenTofu, Helm, Docker, and Kubernetes validation from the normal non-root WSL user;
   - invoke shell entrypoints consistently with `bash scripts/<name>.sh` when portability matters instead of relying on DrvFS permission presentation;
   - preserve executable bits in the Git index for scripts intended to run directly on a native Linux clone.
6. **Partial:** Remove avoidable path coupling:
   - derive the repository root inside scripts instead of embedding `C:\Users\...` or `/mnt/c/...` checkout paths;
   - allow documented external-tool paths, such as the guarded Docker Desktop fallback, only when native command discovery fails;
   - keep WSL examples parameterized rather than tied to one Windows username.
7. **Partial:** Validate the shared checkout from both environments:
   - inspect line endings with `git ls-files --eol` and require LF for shell, Go, YAML, Terraform, SQL, and Markdown files;
   - run `git diff --check`, shell syntax checks, Go formatting/tests, and the repository's OpenTofu formatting and validation checks;
   - confirm shell scripts remain executable and run without `^M` interpreter errors;
   - require Windows Git and WSL Git to report the same tracked changes after a clean checkout and after validation.

   Windows and WSL Git now report the same state. Shell syntax, Go formatting, OpenTofu formatting, OpenTofu validation, and both Windows and WSL Go tests pass. WSL resolves the checksum-verified standard Go 1.24.13 toolchain from `/usr/local/go`; the older Ubuntu `gccgo` command remains installed but no longer wins `PATH` resolution.
8. Reconsider a WSL-native clone under `~/projects/sandtrap` only if guardrails leave a reproducible problem involving filesystem performance, file watching, symlinks, Unix permissions, or a tool that does not support DrvFS. If needed, create a fresh clone rather than moving the existing `.git` directory across filesystems.

**Gate:** the existing Windows-hosted checkout produces no unexpected line-ending diff, Windows Git and WSL Git agree on repository state, and the validation suite runs from WSL without `^M`, permission, or hard-coded checkout-path failures. Moving the checkout into WSL is optional unless a remaining problem is captured with a reproducible case.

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
Windows/WSL shared-checkout guardrails
```

The database track is intentionally first: it is the prerequisite for reliable ownership, idempotency, lifecycle history, telemetry authorization, and a future CMDB projection.
