# ADR 0003: Migrate Maintainer Ops Scripts from Bash to Go

- Status: Accepted (Phases 0–6 complete in repository; host contract verification still open)
- Date: 2026-08-23
- Related: [Implementation Roadmap](../../product/Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md) engineering standard

## Context

Maintainer bring-up and Phase Zero verification previously lived in first-party Bash under `scripts/`:

| Script | Role |
| --- | --- |
| `preflight.sh` | Host OS/CPU/RAM/disk gates |
| `install-k3s.sh` | K3s install + `k3s` group |
| `ensure-k3s-wsl-docker-mount-compat.sh` | WSL Docker Desktop mount workaround |
| `gen-password.sh` | URL-safe credential generation |
| `bootstrap-control-plane.sh` | Full foundation orchestration |
| `import-controller-image.sh` | Build/import/roll controller image |
| `run-postgres-migrations.sh` | Checksum-addressed migration Job |
| `verify-postgres-privileges.sh` | Controller privilege Job |
| `run-postgres-backup.sh` | CronJob apply + manual backup proof |
| `verify-postgres-restore.sh` | Isolated restore drill + evidence |

These scripts were hard to unit-test: they shelled out heavily, mutated the host/cluster, and encoded validation, templating, and checksum contracts inline. The product surface is already Go (`cmd/sandtrap`, `cmd/sandtrap-check`) with injectable runners and table-driven tests. Bash is historically a poor fit for regression coverage of those contracts.

Third-party installers under `infra/` (`get_helm.sh`, `install-opentofu.sh`) and agent-skill scaffolding scripts are **out of scope**. They are upstream download artifacts or non-runtime skill material, not Sandtrap maintainer logic.

## Decision

Replace first-party `scripts/*.sh` with a Go maintainer CLI and testable packages. Keep operator semantics (flags, defaults, exit codes, refusal rules) stable during migration via thin compatibility shims, then retire the shims once docs and call sites point at Go.

**Standing rule after this ADR:** new first-party maintainer automation is written in Go under `cmd/sandtrap-ops` / `internal/ops`. Do not add new Bash maintainer logic.

### Package and CLI layout

Add a dedicated ops binary so privileged host/bootstrap work stays separate from the product CLI:

```text
cmd/sandtrap-ops/          # CLI entrypoints + flag parsing
internal/ops/
  opexec/                  # commandRunner, privileged (sudo) helpers
  host/                    # preflight, k3s install, WSL mount drop-in
  secrets/                 # password generation, secret file hygiene
  postgres/                # migration / privilege / backup / restore Job flows
  image/                   # controller build + K3s import + rollout
  bootstrap/               # orchestration composing the packages above
  reporoot/ validate/      # shared path and flag validation helpers
```

Subcommand mapping (preserve today’s flag names where practical):

| Today | Go |
| --- | --- |
| `scripts/preflight.sh` | `sandtrap-ops host preflight` |
| `scripts/install-k3s.sh` | `sandtrap-ops host install-k3s` |
| `scripts/ensure-k3s-wsl-docker-mount-compat.sh` | `sandtrap-ops host ensure-wsl-docker-mount` |
| `scripts/gen-password.sh` | `sandtrap-ops secrets gen-password [length]` |
| `scripts/import-controller-image.sh` | `sandtrap-ops image import` |
| `scripts/run-postgres-migrations.sh` | `sandtrap-ops postgres migrate` |
| `scripts/verify-postgres-privileges.sh` | `sandtrap-ops postgres verify-privileges` |
| `scripts/run-postgres-backup.sh` | `sandtrap-ops postgres backup` |
| `scripts/verify-postgres-restore.sh` | `sandtrap-ops postgres restore-drill` |
| `scripts/bootstrap-control-plane.sh` | `sandtrap-ops bootstrap` |

Invocation for maintainers remains `go run ./cmd/sandtrap-ops …` (same pattern as `sandtrap` / `sandtrap-check`). Optional later: install a `sandtrap-ops` binary on the host; not required for the migration.

### Testability pattern (required)

Mirror `cmd/sandtrap-check`:

1. **Inject boundaries.** Every external process (`kubectl`, `docker`/`docker.exe`, `tofu`, `systemctl`, `curl`/`k3s` installer, `umount`) goes through a `commandRunner` interface. Host facts (`/etc/os-release`, `/proc/meminfo`, `/proc/mounts`, `nproc`, `df`, EUID, group membership) go through narrow reader interfaces.
2. **Pure core, thin main.** Put checksum addressing, template substitution, namespace/image/timeout validation, password alphabet rules, and Job naming in packages that take `io.Reader` / byte slices / fakes—no live cluster in unit tests.
3. **Fake kubectl transcripts.** Unit tests assert the exact argv sequences and YAML/ConfigMap payloads applied for migration, privilege, backup, and restore flows (success reuse, failed-Job retention, immutable ConfigMap create path).
4. **No real secrets in tests.** Password generation uses `crypto/rand` with alphabet assertions; secret create/reuse paths use fake runners returning canned Secret JSON/base64.
5. **Keep destructive host paths optional.** Live K3s/WSL/systemctl behavior stays behind build tags or manual maintainer drills; CI must not require a cluster.

### Coverage requirements

| Layer | Requirement |
| --- | --- |
| New `internal/ops/...` packages | ≥ **80%** statement coverage in default `go test` |
| `cmd/sandtrap-ops` | ≥ **70%** (flag dispatch + help paths); logic lives in packages |
| Critical contracts | Explicit tests for checksum inputs, Job reuse rules, `--backup-confirmed` refusal, Ubuntu 24.04 gate, namespace/image/timeout validators, URL-safe password alphabet |
| Race | `go test -race ./internal/ops/... ./cmd/sandtrap-ops/...` in CI |
| Integration | Optional tagged tests (`//go:build integration`) for a disposable cluster; **not** a gate for merging package work |

CI changes (`.github/workflows/test.yml`):

1. Keep `go test ./...`.
2. Add a coverage step for ops packages, for example:

   ```bash
   go test ./internal/ops/... ./cmd/sandtrap-ops/... \
     -coverprofile=/tmp/ops.cover -covermode=atomic
   go tool cover -func=/tmp/ops.cover | tee /tmp/ops.cover.txt
   # fail if any listed package is below its threshold
   ```

3. Enforce thresholds with a small Go helper or `go-test-coverage` config checked into the repo—prefer something reviewable and deterministic over brittle shell `awk`.
4. Publish the cover profile as a CI artifact for PR review.

Do **not** invent coverage for Bash during the transition; coverage applies only to the Go replacements.

### Compatibility and docs

1. While migrating, leave each `scripts/*.sh` as a thin wrapper that `exec`s `go run ./cmd/sandtrap-ops <subcommand> "$@"` (or a built binary if present). Preserve exit codes.
2. Update README, Maintainer Runbook, Ubuntu Host Toolchain guide, Implementation Roadmap, and ADR 0002 references in the **same PR** that flips each operator-facing command (per `document-new-interfaces`).
3. After all call sites and docs use Go, delete the Bash wrappers in a final cleanup PR.
4. Stop recommending `bash -n scripts/...` once wrappers are gone; replace with `go test` / `gofmt` checks already used elsewhere.

### Migration phases

Ship as stacked PRs so each phase lands with tests and coverage before the next orchestration layer depends on it.

#### Phase 0 — Harness and CI (no behavior change) — **Complete**

- Create `cmd/sandtrap-ops` skeleton (`--help`, version, exit plumbing).
- Add `internal/ops/opexec` (`commandRunner`, recording fake, privileged prefix helper).
- Wire coverage + race checks for the new packages in CI.
- Document the mapping table in README under bring-up.

#### Phase 1 — Pure / local host gates — **Complete**

- Port `gen-password` and `preflight` with full unit coverage (fake OS readers, alphabet/length tests, resource threshold math including the 1 GiB MemTotal allowance).
- Replace those two scripts with shims.
- Update ADR 0002 / README password guidance to `sandtrap-ops secrets gen-password`.

#### Phase 2 — Host install path — **Complete**

- Port `ensure-k3s-wsl-docker-mount-compat` (drop-in content golden test; `systemctl`/`umount` via fake runner).
- Port `install-k3s` (preflight call, groupadd/usermod argv, installer pipe, conditional WSL patch).
- Shim both scripts; keep privileged `sudo` behavior identical.

#### Phase 3 — PostgreSQL Job operators — **Complete**

- Port migration, privilege, backup, and restore-drill flows as packages sharing ConfigMap/Job helpers.
- Golden tests for template rendering and checksum formulas must match today’s Bash byte-for-byte where the contract is checksum-addressed.
- Shim the four scripts; bootstrap may keep calling shims until Phase 5.

#### Phase 4 — Image import — **Complete**

- Port `import-controller-image` (Docker Desktop `docker.exe` fallback, `k3s ctr` import with sudo, deploy/restart, `--skip-build` / `--skip-deploy`).
- Shim the script.

#### Phase 5 — Bootstrap orchestration — **Complete**

- Port `bootstrap-control-plane` as a composer over Phases 1–4 packages (OpenTofu plan/apply, role Secrets, role-contract SQL, migration → privileges → backup → controller secret → optional deploy).
- Preserve refusals: missing `--backup-confirmed`, non-Ubuntu 24.04, missing tools, unreachable Docker.
- Shim the bootstrap script; update Maintainer Runbook and infra README examples.

#### Phase 6 — Retire Bash — **Complete**

- Deleted `scripts/*.sh` forwarding wrappers.
- Grepped the repo for stale `scripts/*.sh` maintainer call sites; operator docs and README describe only `go run ./cmd/sandtrap-ops …`.
- CI has no `bash -n` gate on removed files; ops coverage and race checks remain the authority.
- `scripts/README.md` records the retirement and points maintainers at `sandtrap-ops`.

**Still open (not Phase 6):** host **contract verification** on a disposable Ubuntu + K3s machine. Deleting shims does not prove live checksum Jobs, privilege Jobs, backup freshness, bootstrap post-conditions, or Phase 2/3 gates. See Acceptance criterion 5 and the Implementation Roadmap “Ops host contract verification” section.

### Non-goals

- Rewriting third-party Helm/OpenTofu installers in Go.
- Replacing OpenTofu/Helm with a Go provisioner.
- Moving product sandbox/telemetry commands out of `cmd/sandtrap`.
- Requiring a live K3s cluster in default CI unit jobs.
- Changing Phase Zero security contracts (checksum Jobs, least privilege, backup confirmation) while porting—behavior first, structure second.

## Consequences

**Positive**

- Ops logic becomes unit-testable with the same fake-runner style as `sandtrap-check`.
- Checksum and privilege contracts gain regression tests instead of relying on manual drills alone.
- CI can enforce measurable coverage on the packages that matter for host bring-up.
- One language across product and maintainer tooling reduces dual maintenance.

**Trade-offs**

- Maintainers need a Go toolchain on the bring-up host (already required for `sandtrap` / controller builds).
- Stacked PRs require discipline so shims and docs stay aligned mid-migration.
- Some host interactions (systemd, privileged mounts) remain thin wrappers around OS tools; Go improves test seams, not the need for occasional live drills.

**Risks and mitigations**

| Risk | Mitigation |
| --- | --- |
| Checksum drift vs Bash | Freeze golden checksum fixtures from current script outputs before deleting Bash |
| Privileged path regressions | Keep argv-level tests for sudo/`sg`/`k3s ctr`; run one manual bootstrap on a disposable host after Phase 5 |
| Docs lag | Same-PR README/runbook updates per callable interface; Phase 6 grep gate |
| Coverage theater | Thresholds apply to `internal/ops` packages that hold logic; do not pad with generated stubs |

## Acceptance criteria

The migration is complete when:

1. Every in-scope former script has a Go subcommand with package tests and coverage at or above the thresholds above. **Met** for Phases 0–5.
2. CI fails if ops coverage drops below those thresholds or if `go test -race` fails on ops packages. **Met**.
3. Operator docs describe only Go invocations. **Met** (Phase 6).
4. `scripts/` contains no first-party Bash maintainer logic. **Met** (Phase 6; directory holds only `README.md`).
5. A disposable-host bootstrap drill using `sandtrap-ops bootstrap --backup-confirmed` succeeds with the same post-conditions as the former Bash bootstrap (namespace, CNPG, migrations, privilege Job, backup proof, controller when not skipped). **Open — operator contract verification on each host.**

### Host contract verification (still required)

Phase 6 retires shims only. Until the following are proven on a dedicated Ubuntu + K3s host, do not treat the Go ops migration as fully operator-accepted:

**Still required on the Ubuntu + K3s host**

1. `sandtrap-ops bootstrap --backup-confirmed` (or staged equivalent)
2. Checksum migration + privilege Jobs
3. Backup freshness + restore drill
4. Phase 2 and Phase 3 fixture gates

| Contract | How to verify |
| --- | --- |
| Full bootstrap post-conditions | `go run ./cmd/sandtrap-ops bootstrap --backup-confirmed` (or staged host/image/postgres commands) on a disposable host |
| Checksum-addressed migration + privilege Jobs | `sandtrap-ops postgres migrate` / `verify-privileges` against live K3s; compare to ADR 0002 acceptance |
| Backup freshness / restore drill | Successful labeled backup Job; `sandtrap-ops postgres restore-drill` with evidence under `docs/operations/postgres-restore-drills/` |
| Controller image import | `sandtrap-ops image import` then `platform status` / readiness |
| Phase 2 lifecycle gate | Two-owner isolation + idle expiry per Implementation Roadmap |
| Phase 3 fixture gates | `fixture prepare` → provision → telemetry → teardown for `http_api_fixture`, then `dependency_emulator` |

Unit tests and CI coverage are necessary but not sufficient for these contracts. Canonical tracking lives in the [Implementation Roadmap](../../product/Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md#still-required-on-the-ubuntu--k3s-host).
