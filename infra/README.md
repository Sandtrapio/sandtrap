# Infrastructure deployment

This configuration targets only the dedicated Ubuntu 24.04 host described in ADR 0001. It relies on K3s local-path persistent volumes beneath `/var/lib/rancher/k3s/storage`; ensure that directory is covered by the existing host backup system.

The chart versions are pinned. OpenTofu manages the platform namespace, CloudNativePG operator, PostgreSQL cluster, and ArgoCD install. Long-lived control-plane Helm releases (Loki, Tempo, Prometheus, OpenTelemetry Collector, controller) are reconciled by ArgoCD per [ADR 0004](../docs/architecture/adr/0004-gitops-argocd-control-plane.md). Upgrade pinned versions through a reviewed change and test on a disposable host first.

## One-time installation

Do this once on a new host. These steps download and install tools; they are not part of everyday spin-up.

1. Copy this repository to the target host.

2. Bootstrap K3s (downloads the K3s installer from `https://get.k3s.io`):

   ```bash
   cd /path/to/sandtrap
   sudo go run ./cmd/sandtrap-ops host install-k3s
   ```

   Add platform operators to the `k3s` group, then start a new shell so they can read `/etc/rancher/k3s/k3s.yaml`.

3. Install OpenTofu (required). This downloads the official installer, then the `tofu` package:

   ```bash
   curl --proto '=https' --tlsv1.2 -fsSL https://get.opentofu.org/install-opentofu.sh -o install-opentofu.sh
   chmod +x install-opentofu.sh
   ./install-opentofu.sh --install-method deb
   rm -f install-opentofu.sh
   tofu version
   ```

   See [Installing OpenTofu on Debian/Ubuntu](https://opentofu.org/docs/intro/install/deb/) if you prefer to add the apt repository by hand.

4. Install the Helm CLI (optional, for inspection with `helm list` / `helm status`). OpenTofu deploys charts through its Helm provider; the CLI is not required for `tofu apply`.

   ```bash
   curl -fsSL -o get_helm.sh https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3
   chmod 700 get_helm.sh
   ./get_helm.sh
   rm -f get_helm.sh
   helm version
   ```

5. Initialize the OpenTofu working directory once (or again after provider/version changes). This downloads the Kubernetes and Helm providers into `infra/.terraform`:

   ```bash
   cd /path/to/sandtrap/infra
   tofu init
   ```

## Spin up PostgreSQL (recurring)

Use the repository bootstrap whenever you want the control-plane database
running. It stages the namespace and CloudNativePG operator, creates independent
migrator/controller/backup Secrets directly in Kubernetes, applies the
complete reviewed OpenTofu plan (PostgreSQL and ArgoCD), publishes the controller
image to GHCR, and syncs ArgoCD Applications unless `--skip-argocd-apps` is set.

```bash
cd /path/to/sandtrap
go run ./cmd/sandtrap-ops bootstrap --backup-confirmed --skip-controller
```

Bootstrap prompts before mutation and presents the full OpenTofu plan before
applying it. Add `--yes` only for a reviewed non-interactive run. Wait until the
release is ready:

```bash
kubectl -n sandtrap-system get pods --watch
```

Expected release: `sandtrap-postgresql`. The chart creates the
`sandtrap_control` database, makes `sandtrap_migrator` its owner, and stores its
data on a 20 GiB `local-path` persistent volume. `sandtrap_controller` has table
DML only, `sandtrap_backup` is read-only, and the generated `postgres` identity
is reserved for CloudNativePG and emergency maintenance.

Verify the instance and database:

```bash
kubectl -n sandtrap-system wait --for=condition=Ready \
  cluster.postgresql.cnpg.io/sandtrap-postgresql --timeout=5m
kubectl -n sandtrap-system get secret \
  sandtrap-postgresql-migrator sandtrap-postgresql-controller \
  sandtrap-postgresql-backup sandtrap-postgresql-superuser
```

## Tear down (recurring)

Removes the OpenTofu-managed namespace and Helm releases. Persistent volume data under `/var/lib/rancher/k3s/storage` may remain; delete those volumes only if you intend to wipe platform data.

```bash
cd /path/to/sandtrap/infra
tofu plan -destroy
tofu destroy
```

To remove K3s itself from the host (one-time decommission, not a routine tear-down):

```bash
sudo /usr/local/bin/k3s-uninstall.sh
```
