# Infrastructure deployment

This configuration targets only the dedicated Ubuntu 24.04 host described in ADR 0001. It relies on K3s local-path persistent volumes beneath `/var/lib/rancher/k3s/storage`; ensure that directory is covered by the existing host backup system.

The chart versions are pinned. Upgrade them through a reviewed OpenTofu change and test on a disposable host first.

## One-time installation

Do this once on a new host. These steps download and install tools; they are not part of everyday spin-up.

1. Copy this repository to the target host.

2. Bootstrap K3s (downloads the K3s installer from `https://get.k3s.io`):

   ```bash
   cd /path/to/sandtrap
   sudo scripts/install-k3s.sh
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

Use these commands whenever you want the control-plane database running. This
first infrastructure slice deploys PostgreSQL only. Do not skip the PostgreSQL
secret; the committed values file contains no credentials and OpenTofu does not
store the password in its state.

```bash
kubectl create namespace sandtrap-system --dry-run=client -o yaml | kubectl apply -f -
kubectl -n sandtrap-system create secret generic sandtrap-postgresql-auth \
  --from-literal=postgres-password='REPLACE_WITH_A_LONG_UNIQUE_PASSWORD' \
  --dry-run=client -o yaml | kubectl apply -f -

cd /path/to/sandtrap/infra
tofu validate
tofu plan
tofu apply
```

Review `tofu plan` before applying. Wait until the releases are ready:

```bash
kubectl -n sandtrap-system get pods --watch
```

Expected release: `postgresql`. The chart creates the `sandtrap_control`
database and stores its data on a 20 GiB `local-path` persistent volume.

Verify the instance and database:

```bash
kubectl -n sandtrap-system rollout status statefulset/postgresql --timeout=5m
export PGPASSWORD='REPLACE_WITH_THE_SAME_PASSWORD'
kubectl -n sandtrap-system exec statefulset/postgresql -- \
  env PGPASSWORD="$PGPASSWORD" psql -U postgres -d sandtrap_control -c \
  'select current_database();'
unset PGPASSWORD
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
