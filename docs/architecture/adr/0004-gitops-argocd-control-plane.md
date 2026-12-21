# ADR 0004: GitOps Control Plane with ArgoCD

- Status: Accepted
- Date: 2026-08-30
- Related: [ADR 0001](0001-single-node-infrastructure-and-telemetry.md), [ADR 0002](0002-postgresql-delivery-access-migrations-and-recovery.md), [ADR 0005](0005-controller-image-ghcr.md)

## Context

The control plane is brought up through imperative `sandtrap-ops bootstrap`, OpenTofu for PostgreSQL, and `kubectl apply -k` for the controller. Observability Helm values exist under `infra/values/`, but only PostgreSQL is wired into `infra/main.tf`. Platform status probes and the maintainer runbook already assume Loki, Tempo, Prometheus, and the OpenTelemetry Collector are running.

ArgoCD provides continuous reconciliation and an operations dashboard for long-lived control-plane workloads. Sandboxes remain short-lived and controller-managed; they must not be routed through ArgoCD.

## Decision

### Ownership split

| Layer | Owner | Examples |
| --- | --- | --- |
| Cluster bootstrap | OpenTofu | `sandtrap-system` namespace, CloudNativePG operator, PostgreSQL cluster, ArgoCD install |
| Secret choreography | `sandtrap-ops bootstrap` | Database role Secrets, controller database URL, GHCR pull Secret |
| One-shot evidence Jobs | `sandtrap-ops` | Checksum migrations, privilege verification, backup proof, restore drill |
| Long-lived control-plane apps | ArgoCD | Loki, Tempo, Prometheus, OTel Collector, controller Helm release, PostgreSQL backup CronJob |

OpenTofu MUST continue to manage PostgreSQL because role Secrets must exist before the cluster chart applies and passwords MUST NOT enter git or OpenTofu state ([ADR 0002](0002-postgresql-delivery-access-migrations-and-recovery.md)).

ArgoCD is installed through OpenTofu (`helm_release.argocd` in the `argocd` namespace). Bootstrap seeds a root Application that points at `deploy/argocd/apps/` in the GitHub repository.

### ArgoCD Applications

The app-of-apps root syncs these child Applications:

- `observability-loki`, `observability-tempo`, `observability-prometheus`, `observability-otel-collector` — upstream Helm charts with values from `infra/values/`
- `sandtrap-controller` — in-repo Helm chart at `deploy/charts/sandtrap-controller/`
- `postgres-backup` — plain manifest `deploy/postgres/backup.yaml`

Sync policy: `automated.selfHeal: true`, `automated.prune: false` to avoid accidental PVC pruning.

### Access

The ArgoCD dashboard is for maintainers. No Ingress is deployed for control-plane UIs in v1. [See docs in private repo](https://github.com/Sandtrapio/sbade/blob/main/SECURITY_BOUNDARIES.md#sandtrap-security-boundaries).

### Explicit non-goals

- Per-sandbox ArgoCD Applications
- Ingress or public listeners for PostgreSQL, the controller API, or ArgoCD
- Replacing imperative migration, privilege, or backup proof Jobs

## Consequences

- Control-plane Helm releases are declared in git and reconciled by ArgoCD; OpenTofu no longer owns observability charts.
- Bootstrap depends on the repository being reachable from the cluster through the configured Git remote.
- Maintainers gain ArgoCD sync health and drift visibility for the long-lived stack.
- ADR 0001 language assigning all Helm charts to OpenTofu is narrowed: OpenTofu retains cluster foundation and PostgreSQL; application-layer charts move to ArgoCD.

## Validation

- Bootstrap completes with all ArgoCD Applications `Synced` and `Healthy`.
- `sandtrap platform status` reports observability components healthy.
- Maintainers can reach the ArgoCD UI through the configured access path.
- Controller rollout occurs through ArgoCD after `sandtrap-ops image publish`.
