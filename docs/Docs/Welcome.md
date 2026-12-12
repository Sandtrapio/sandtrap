# Sandtrap docs vault

Plan of record for remaining work: [[Sandbox Platform — Implementation Roadmap]] (includes the Go maintainer-ops engineering standard).

| Document | Role |
| --- | --- |
| [[Sandbox Platform — Implementation Roadmap]] | Phased status, gates, and outstanding work |
| [[Sandbox Platform — Product Requirements Document]] | Product intent and success criteria |
| [[Maintainer Runbook — Control Plane and Telemetry]] | Host bring-up, backups, telemetry ops |
| [[Pull Request and Branch Coordination]] | Parallel PRs, labels, GitHub branch protection |
| [[Ubuntu Host Toolchain Installation Guide]] | Tool install on Ubuntu / WSL |
| [[Agent-Accessible K3s Test Environment — Plan]] | Deferred: external k3s lab for Cloud Agents (tabled) |
| [[adr/0001-single-node-infrastructure-and-telemetry]] | Single-node infra and telemetry ADR |
| [[adr/0002-postgresql-delivery-access-migrations-and-recovery]] | PostgreSQL delivery, roles, recovery ADR |
| [[adr/0003-migrate-ops-scripts-to-go]] | Go maintainer ops standard (`sandtrap-ops`); host contract verification still open |
| [[adr/0004-gitops-argocd-control-plane]] | GitOps control plane with Argo CD ADR |
| [[adr/0005-controller-image-ghcr]] | Controller image on GHCR ADR |
| [[adr/0006-private-railway-health-probes]] | Private Railway health probes through Tailscale ADR |
| [[adr/0007-central-log-store-and-apps-outside-the-cluster]] | Central log store and apps outside the cluster ADR |
| [[Platform-Pipeline CI Split Review]] | Platform-pipeline vs sandtrap CI classification matrix |
| [[Platform-Pipeline Adoption Plan]] | Adoption stages, backlog, and acceptance gates |

The short [[sandbox-platform-prd]] note is an early draft and is superseded by the full PRD plus roadmap.
