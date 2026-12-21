# ADR 0005: Controller Image Delivery through GHCR

- Status: Accepted
- Date: 2026-08-30
- Related: [ADR 0004](0004-gitops-argocd-control-plane.md)

## Context

The controller image was built locally and imported into K3s containerd (`docker save | k3s ctr images import`), then deployed with `kubectl apply -k`. ArgoCD reconciles a declared image reference in git; the node must pull the image from a registry instead of relying on a local import.

## Decision

Publish the controller image to **GitHub Container Registry (GHCR)**:

- Repository: `ghcr.io/stbulmer/sandtrap-controller` (now `ghcr.io/sandtrapio/sandtrap-controller`, after the org move)
- Tags: semver (for example `0.1.0`) or git commit SHA for maintainer publishes
- Cluster auth: `kubernetes.io/dockerconfigjson` Secret `ghcr-pull` in `sandtrap-system`, created during bootstrap from `GITHUB_TOKEN` or `GHCR_TOKEN` on the host — never committed
- Declared state: `deploy/charts/sandtrap-controller/values.yaml` `image.repository` and `image.tag`
- Maintainer workflow: `sandtrap-ops image publish` builds, pushes, updates the Helm values tag, and triggers an ArgoCD sync

Rationale: GHCR aligns with the GitHub-hosted repository and supports standard `imagePullSecret` authentication on self-hosted K3s.

Checksum-addressed migration Jobs continue to use the controller image as their runner. After publish, Jobs reference the GHCR image and pull it with the same `ghcr-pull` Secret.

## Consequences

- Maintainers need a GHCR-capable token on the host before bootstrap or publish.
- Local-only `k3s ctr import` for the controller is retired.
- Fixture images remain on the local import path; only the controller moves to GHCR in this ADR.

## Validation

- `sandtrap-ops image publish` pushes a tagged image to GHCR.
- ArgoCD syncs the controller Deployment and the pod reaches Ready using the GHCR image.
- Migration Jobs complete using the published GHCR reference.
