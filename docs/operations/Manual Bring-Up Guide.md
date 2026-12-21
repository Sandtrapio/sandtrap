# Manual Bring-Up Guide

This document is the reference for what `go run ./cmd/sandtrap-ops bootstrap` and
the commands it composes actually do, step by step. Use it when bootstrap fails
partway and you need to resume a single stage, when you are debugging a host
that cannot complete an automated run, or when you want to understand a
contract before trusting the one-shot command.

For the normal path — install tools, then run bootstrap — start with the
[README](../../README.md#bring-up-the-platform) or the
[Maintainer Runbook](Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md).
Both link back here for detail instead of repeating it.

All first-party maintainer automation is Go under `cmd/sandtrap-ops` /
`internal/ops` ([ADR 0003](../architecture/adr/0003-migrate-ops-scripts-to-go.md)). There are no
Bash scripts to fall back to; `scripts/` holds only a pointer back to
`sandtrap-ops`. "Manual" below means running the individual `sandtrap-ops`
subcommands (or, for infrastructure, raw `tofu`/`kubectl`) yourself instead of
letting `bootstrap` sequence them.

---

## 1. Host install path

Install OpenTofu, Helm, Docker, and PostgreSQL client tools first — see the
[Ubuntu Host Toolchain Installation Guide](Ubuntu%20Host%20Toolchain%20Installation%20Guide.md).
Then, from the repository root:

```bash
sudo go run ./cmd/sandtrap-ops host preflight
sudo go run ./cmd/sandtrap-ops host install-k3s
```

`host preflight` gates on Ubuntu 24.04, CPU/RAM/disk thresholds, and required
tools before anything installs K3s. `host install-k3s` runs the K3s installer,
adds the invoking user (or the user named by `sudo`) to the `k3s` group, and
installs a systemd drop-in that works around a WSL + Docker Desktop mount
quirk (below) so K3s does not crash-loop on hosts where it applies.

Add operators to the `k3s` group and open a new shell so `kubectl` can read
`/etc/rancher/k3s/k3s.yaml`.

**WSL + Docker Desktop caveat.** If K3s crash-loops with
`wrong number of fields (expected 6, got 7)`, enabling Docker Desktop's WSL
integration mounted `/Docker/host` with an unescaped space in `/proc/mounts`;
kubelet's mount parser expects exactly six fields per line. `install-k3s`
installs a systemd drop-in that lazy-unmounts `/Docker/host` before each K3s
start on new installs. On an already-installed cluster, apply the same fix
directly:

```bash
sudo go run ./cmd/sandtrap-ops host ensure-wsl-docker-mount
```

The Docker CLI over the Desktop socket keeps working; only the malformed 9p
resources share is removed from the mount table K3s sees.

`bootstrap` (section 3) calls both `host preflight` and `host install-k3s`
itself when K3s is not already installed, so most maintainers never need to
run this section by hand. Run it directly only to install K3s without
touching secrets or infrastructure, or to isolate a host-level failure.

---

## 2. GHCR credentials

Bootstrap and `image publish` need permission to push the controller image to
GHCR and to create the in-cluster `ghcr-pull` imagePullSecret. Credentials are
**never** committed to the repository and are **not** hard-coded into
manifests or Helm values.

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

---

## 3. What `bootstrap` does, in order

```bash
go run ./cmd/sandtrap-ops bootstrap --backup-confirmed
```

With a host backup covering `/var/lib/rancher/k3s`
([ADR 0002](../architecture/adr/0002-postgresql-delivery-access-migrations-and-recovery.md))
and [GHCR credentials](#2-ghcr-credentials) available, bootstrap runs:

1. Validates Ubuntu 24.04 and required tools; installs K3s when needed
   (section 1).
2. Applies the OpenTofu foundation: namespace, CloudNativePG operator, the
   observability Helm releases.
3. Creates or validates the three database role Secrets
   (`sandtrap-postgresql-migrator`, `-controller`, `-backup`) directly in
   Kubernetes, reusing existing ones on reruns so passwords do not rotate.
4. Applies `deploy/postgres/role-contract.sql` with the emergency superuser
   identity — an idempotent, privileged ownership cutover kept outside the
   ordinary migration stream.
5. Builds and publishes the controller image to GHCR (section 2), then runs
   the checksum-addressed migration Job as `sandtrap_migrator`.
6. Runs controller privilege verification and an initial scheduled-backup
   proof (section 4).
7. Applies ArgoCD Applications and waits for the control plane to become
   Synced and Healthy, unless skipped.

Declining the interactive prompt prints `Cancelled.` and exits successfully
without applying changes.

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

### Manual equivalent (steps 2–4)

For a manual deployment instead of letting bootstrap sequence it: apply only
the namespace and CloudNativePG operator, then create all three role Secrets
before applying the cluster. Generate each password without writing it to
shell history; each Secret must use type `kubernetes.io/basic-auth`, contain
`username` and `password`, and carry `cnpg.io/reload=true`. Bootstrap is the
reference implementation — treat a hand-run deployment as a diagnostic step,
not the normal path. Do not commit a credential, generated `*.tfvars`,
rendered Secret, or database URL.

```bash
cd infra
tofu init
tofu apply -target=kubernetes_namespace_v1.platform -target=helm_release.cloudnative_pg
# Create the three role Secrets without exposing password values in arguments.
# Then review and apply the complete plan:
tofu fmt -check
tofu validate
tofu plan
tofu apply
```

Wait for the platform services to become ready:

```bash
kubectl -n sandtrap-system get pods --watch
kubectl -n sandtrap-system get pvc
kubectl -n sandtrap-system get svc
```

The expected releases are `postgresql`, `loki`, `tempo`, `prometheus`, and
`otel-collector`. The collector Service is named `otel-collector` via
`fullnameOverride` in `infra/values/otel-collector.yaml`; the chart would
otherwise generate `otel-collector-opentelemetry-collector`. If a chart
version or generated Service name differs, use `kubectl -n sandtrap-system
get svc` as the source of truth rather than guessing endpoint names.

CloudNativePG reconciles the three named roles from `infra/main.tf`. Their
`kubernetes.io/basic-auth` Secrets are generated in the cluster and are not
represented in OpenTofu state. `deploy/postgres/role-contract.sql` is the
emergency-only, idempotent ownership cutover; it is outside the ordinary
migrator-owned `migrations/` stream. See
[the identity table](../../README.md#postgresql-metadata-repository) in the
README reference section for which credential each role uses.

OpenTofu-only and tear-down sequences: [infra/README.md](../../infra/README.md).

---

## 4. Phase Zero database verification (steps 5–6, run directly)

Bootstrap runs these automatically. Run them directly when validating a
database change without a controller rollout, or to isolate a failure in a
single stage:

```bash
go run ./cmd/sandtrap-ops postgres verify-privileges
go run ./cmd/sandtrap-ops postgres backup
go run ./cmd/sandtrap-ops postgres restore-drill
```

`postgres verify-privileges [--namespace <name>] [--image <reference>]
[--timeout <duration>]` creates a fresh, non-mutating Kubernetes Job using the
controller Secret. It exits nonzero unless required table/sequence access is
present and database creation, schema DDL, role administration, ledger
writes, and ownership remain prohibited. Bootstrap stops before controller
rollout on failure.

`postgres backup [--namespace <name>] [--timeout <duration>]` applies the
dedicated 5 GiB backup PVC and daily CronJob, starts one manual backup Job,
and exits only after `pg_dump --format=custom` plus `pg_restore --list`
succeed. Its output is limited to the artifact name and SHA-256 checksum. The
PVC is separate from the live PostgreSQL volume but still requires host
backup coverage for `/var/lib/rancher/k3s`.

`postgres restore-drill [--namespace <name>] [--timeout <duration>]
[--evidence-dir <path>]` mounts the newest backup read-only, restores it into
a same-major disposable PostgreSQL process backed by `emptyDir`, verifies
schema objects, ledger checksums, foreign keys/indexes, and the controller
privilege contract, then records sanitized Markdown evidence. Evidence
defaults to `docs/operations/postgres-restore-drills/`; no live database data
is changed. Run it after migrations, after material schema changes, and at
least as often as the host backup policy requires.

### Rerun migrations only

Maintainers normally materialize and wait for the migration Job with the
immutable local image identifier:

```bash
runner_id=$(docker image inspect --format '{{.Id}}' sandtrap-controller:0.1.0)
go run ./cmd/sandtrap-ops postgres migrate --runner-id "$runner_id"
```

`postgres migrate` accepts `--image`, `--namespace`, and `--timeout`. It
creates an immutable ConfigMap and Job named from the migration-content and
runner-image checksum, reuses an already successful Job, retains a failed Job
for diagnosis, prints bounded sanitized runner logs, and exits nonzero unless
the exact bundle completes. Migrations are append-only; filenames must match
`NNNN_lowercase_name.sql` and must not contain `BEGIN`, `COMMIT`, or
`ROLLBACK` because the runner owns the transaction containing both DDL and
its ledger insertion. Do not edit `schema_migrations` or an applied SQL file
— correct a failure with a forward migration instead.

Inspect failures with the printed `kubectl describe` and `kubectl logs`
commands.

---

## 5. Publish the controller image to GHCR (step 5, run directly)

After controller or status-probe changes, with
[GHCR credentials](#2-ghcr-credentials) in place:

```bash
go run ./cmd/sandtrap-ops image publish
```

`image publish [--tag <tag>] [--repository <name>] [--namespace <name>]
[--timeout <duration>] [--ghcr-token-file <path>] [--skip-build] [--skip-push]
[--skip-bump] [--skip-sync]` builds the controller image, pushes it to GHCR,
updates `deploy/charts/sandtrap-controller/values.yaml`, and refreshes the
ArgoCD `sandtrap-controller` Application. Commit and push the values change so
git remains the long-term source of truth. Confirm
`kubernetes.postgresql_backup` with `go run ./cmd/sandtrap platform status`
after a successful labeled backup Job.

### ArgoCD dashboard

After bootstrap, use the maintainer access path for the ArgoCD UI. [See docs in private repo](https://github.com/Sandtrapio/sbade/blob/main/SECURITY_BOUNDARIES.md#sandtrap-security-boundaries).
Retrieve the initial admin password with:

```bash
kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d; echo
```

Inspect sync health with `kubectl -n argocd get applications`. Bootstrap
applies `deploy/argocd/root-application.yaml`, which syncs observability Helm
releases, the controller chart, and the PostgreSQL backup CronJob. Use
`--skip-argocd-apps` for database-only preparation.

Check controller liveness and dependency-aware platform status:

```bash
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
curl http://127.0.0.1:8080/healthz
go run ./cmd/sandtrap platform status
```

`/healthz` proves only that the controller process is alive. `platform
status` checks the Kubernetes API, PostgreSQL connection and required
migration, platform workloads, and observability backend endpoints, and
exits nonzero when the platform is degraded or unhealthy.

**Status failure response:**

- `postgres.connection`: verify the controller database Secret, PostgreSQL
  pod readiness, Service DNS, and controller-role credentials. Status output
  never includes the database URL or credentials.
- `postgres.schema`: inspect `schema_migrations` and apply the checked-in
  migration through [section 4](#4-phase-zero-database-verification-steps-56-run-directly).
  Do not edit migration history by hand.
- `kubernetes.api`: verify the controller service account token and RBAC. A
  permission failure is distinct from an unavailable API.
- `kubernetes.*`: inspect pods for the named Helm release with `kubectl -n
  sandtrap-system get pods -l app.kubernetes.io/instance=<release>` and
  review events/PVC state.
- `backend.*`: inspect the corresponding Service and pod logs. These failures
  degrade status but leave the controller ready so diagnostics remain
  reachable.
- `kubernetes.postgresql_backup` degrades when no successful labeled backup
  Job (`app.kubernetes.io/name=sandtrap-postgresql-backup` with `succeeded
  >= 1`) exists or the latest completion is older than 26 hours. Re-apply
  `deploy/postgres/backup.yaml` (or rerun `sandtrap-ops postgres backup`) so
  CronJob-created Jobs carry that label, then roll the controller with
  `image publish` if the running image predates the probe.

---

## 6. Phase 3 fixture host gate

Requires the dedicated Ubuntu host with Docker and K3s (not a nested Cloud
Agent VM). Prepares the catalog fixture image, imports it, and proves
provision → telemetry → teardown end to end:

```bash
go run ./cmd/sandtrap-ops image publish
go run ./cmd/sandtrap-ops fixture prepare
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
go run ./cmd/sandtrap sandbox create --id sbx-fixture-gate --idempotency-key create-fixture-gate-1
go run ./cmd/sandtrap resource create --sandbox sbx-fixture-gate --kind http_api_fixture --idempotency-key resource-fixture-gate-1
go run ./cmd/sandtrap telemetry query --sandbox sbx-fixture-gate --signal traces --query 'name="fixture.work"'
go run ./cmd/sandtrap sandbox destroy --id sbx-fixture-gate --idempotency-key destroy-fixture-gate-1
```

`fixture prepare` builds `sandtrap/http-api-fixture:0.1.0`, records the OCI
manifest digest from the `docker save` archive (the digest containerd
indexes after import — not Docker's local image ID), imports into K3s, and
runs `kubectl set env` on the controller Deployment, printing
`export SANDTRAP_CATALOG_DIGEST_http_api_fixture=sha256:…`. The checked-in
`fixtures/http-api/catalog.json` already pins that digest, so admission
applies `repository@sha256:…` only — never a mutable tag. Destroy / idle
expiry tears down the namespace-owned Deployment and Service with the
sandbox.

After this gate passes, the second fixture is prepared the same way:

```bash
go run ./cmd/sandtrap-ops fixture prepare --kind dependency_emulator
go run ./cmd/sandtrap resource create --sandbox sbx-fixture-gate --kind dependency_emulator --idempotency-key resource-dep-gate-1
go run ./cmd/sandtrap telemetry query --sandbox sbx-fixture-gate --signal traces --query 'name="fixture.dependency.call"'
```

One command covers the same signals end to end instead of running this gate
by hand each time:

```bash
go run ./cmd/sandtrap-ops telemetry smoke
```

See the [Maintainer Runbook, "Smoke check"](Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md#smoke-check-logs-metrics-and-traces-end-to-end)
for what it does and what to record.

---

## Still open: host contract verification

Deleting the Bash shims in [ADR 0003](../architecture/adr/0003-migrate-ops-scripts-to-go.md)
proved the Go replacements compile and unit-test; it did not prove live
checksum Jobs, privilege Jobs, backup freshness, or bootstrap post-conditions
on a real Ubuntu + K3s host. Until a disposable-host run of this guide's
sections 1–6 succeeds with the same post-conditions as the former Bash
bootstrap, treat the Go ops migration as unit-tested but not yet
operator-accepted. See the ADR's "Host contract verification" section and the
[Implementation Roadmap](../product/Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md#still-required-on-the-ubuntu--k3s-host).
