# Sandtrap docs vault

Plan of record for remaining work: [[Sandbox Platform — Implementation Roadmap]] (includes the Go maintainer-ops engineering standard). Branch/PR conventions and CI live outside this vault, in the repository root's `contributions.md`.

## Product (`docs/product/`)

| Document | Role |
| --- | --- |
| [[Sandbox Platform — Product Requirements Document]] | Product intent and success criteria |
| [[Sandbox Platform — Implementation Roadmap]] | Phased status, gates, and outstanding work |
| [[Agent-Accessible K3s Test Environment — Plan]] | Deferred: external k3s lab for Cloud Agents (tabled) |

## Architecture decisions (`docs/architecture/adr/`)

| Document | Role |
| --- | --- |
| [[0001-single-node-infrastructure-and-telemetry]] | Single-node infra and telemetry ADR |
| [[0002-postgresql-delivery-access-migrations-and-recovery]] | PostgreSQL delivery, roles, recovery ADR |
| [[0003-migrate-ops-scripts-to-go]] | Go maintainer ops standard (`sandtrap-ops`); host contract verification still open |
| [[0004-gitops-argocd-control-plane]] | GitOps control plane with Argo CD ADR |
| [[0005-controller-image-ghcr]] | Controller image on GHCR ADR |
| [[0006-private-railway-health-probes]] | Private Railway health probes through Tailscale ADR |
| [[0007-central-log-store-and-apps-outside-the-cluster]] | Central log store and apps outside the cluster ADR |

## Operations (`docs/operations/`)

| Document | Role |
| --- | --- |
| [[Maintainer Runbook — Control Plane and Telemetry]] | Host bring-up, backups, telemetry ops |
| [[Manual Bring-Up Guide]] | What each `sandtrap-ops bootstrap` stage does; running a stage by hand |
| [[Ubuntu Host Toolchain Installation Guide]] | Tool install on Ubuntu / WSL |
| `sb-145-health-gateway-handoff.md` | Point-in-time evidence record for the SB-145/SB-143 Railway health gateway rollout |
| `postgres-restore-drills/` | Growing evidence series written by `sandtrap-ops postgres restore-drill` |
