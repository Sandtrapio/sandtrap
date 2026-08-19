#!/usr/bin/env bash
# Bootstrap the maintainer-operated, single-node control-plane foundation.
set -euo pipefail

root_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
namespace=sandtrap-system
postgres_cluster=sandtrap-postgresql
postgres_app_secret=sandtrap-postgresql-app
postgres_database=sandtrap_control
controller_secret=sandtrap-controller-database
assume_yes=false
backup_confirmed=false
skip_controller=false
plan_file=sandtrap.tfplan
privileged=()
docker_cmd=()
original_args=("$@")
tofu_docker_config_dir=

cleanup() {
  rm -f "$root_dir/infra/$plan_file"
  if [[ -n "$tofu_docker_config_dir" ]]; then
    rm -rf -- "$tofu_docker_config_dir"
  fi
}

run_tofu() {
  # Public OCI Helm charts do not need Docker credentials. Isolating the
  # provider from ~/.docker/config.json also avoids WSL configurations whose
  # credential helper (for example desktop.exe) is unavailable on the host.
  DOCKER_CONFIG="$tofu_docker_config_dir" tofu "$@"
}

usage() {
  cat <<'EOF'
Usage: scripts/bootstrap-control-plane.sh [options]

Options:
  --yes                 Apply without the final confirmation prompt.
  --backup-confirmed    Confirm the host backup covers /var/lib/rancher/k3s.
  --skip-controller     Deploy infrastructure and metadata only.
  -h, --help            Show this help.

CloudNativePG generates the database credentials in a Kubernetes Secret. No
database password is accepted on the command line or stored in OpenTofu state.
EOF
}

while (($#)); do
  case "$1" in
    --yes) assume_yes=true ;;
    --backup-confirmed) backup_confirmed=true ;;
    --skip-controller) skip_controller=true ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

require_command() {
  command -v "$1" >/dev/null || {
    echo "Required command is missing: $1" >&2
    echo "Install Ubuntu host tools: docs/Docs/Ubuntu Host Toolchain Installation Guide.md" >&2
    exit 1
  }
}

configure_docker() {
  if command -v docker >/dev/null && docker info >/dev/null 2>&1; then
    docker_cmd=(docker)
    return
  fi

  local desktop_docker="/mnt/c/Program Files/Docker/Docker/resources/bin/docker.exe"
  if [[ -x "$desktop_docker" ]] && "$desktop_docker" info >/dev/null 2>&1; then
    docker_cmd=("$desktop_docker")
    return
  fi

  echo "Docker is installed, but no Docker daemon is reachable." >&2
  echo "Start the native Docker service or Docker Desktop, then retry." >&2
  exit 1
}

confirm() {
  if "$assume_yes"; then
    return
  fi
  read -r -p "This will install/configure K3s resources on this host. Continue? [y/N] " reply
  [[ "$reply" =~ ^[Yy]$ ]] || { echo "Cancelled."; exit 0; }
}

if ! "$backup_confirmed"; then
  echo "Refusing to continue until host backups for /var/lib/rancher/k3s are confirmed." >&2
  echo "Re-run with --backup-confirmed after verifying the host backup configuration." >&2
  exit 1
fi

if [[ ! -f /etc/os-release ]]; then
  echo "This script must run on the dedicated Ubuntu 24.04 host, not Git Bash, WSL, or this workstation." >&2
  echo "Copy the repository to that host, then run: ./scripts/bootstrap-control-plane.sh --backup-confirmed" >&2
  exit 1
fi
. /etc/os-release
if [[ "${ID:-}" != "ubuntu" || "${VERSION_ID:-}" != "24.04" ]]; then
  echo "This script must run on Ubuntu 24.04. Detected: ${PRETTY_NAME:-unknown}." >&2
  exit 1
fi

if (( EUID == 0 )); then
  privileged=()
elif command -v sudo >/dev/null; then
  privileged=(sudo)
else
  echo "Run this script as root or install sudo for the current Ubuntu user." >&2
  exit 1
fi
require_command curl
require_command tofu
require_command helm
configure_docker

confirm

cd "$root_dir"
"${privileged[@]}" ./scripts/preflight.sh

if ! command -v k3s >/dev/null; then
  "${privileged[@]}" ./scripts/install-k3s.sh
fi

export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
if [[ ! -r "$KUBECONFIG" ]]; then
  "${privileged[@]}" groupadd --force --system k3s
  if (( EUID != 0 )); then
    "${privileged[@]}" usermod -aG k3s "$(id -un)"
  fi
  "${privileged[@]}" chgrp k3s "$KUBECONFIG"
  "${privileged[@]}" chmod 640 "$KUBECONFIG"
fi
if [[ ! -r "$KUBECONFIG" ]]; then
  if [[ "${SANDTRAP_K3S_GROUP_REFRESHED:-}" == "1" ]]; then
    echo "Cannot read $KUBECONFIG after joining the k3s group." >&2
    exit 1
  fi
  echo "Joined the k3s group; continuing in a group-updated shell."
  exec sg k3s -c "cd $(printf '%q' "$root_dir") && SANDTRAP_K3S_GROUP_REFRESHED=1 exec ./scripts/bootstrap-control-plane.sh $(printf '%q ' "${original_args[@]}")"
fi
require_command kubectl

cd "$root_dir/infra"
tofu_docker_config_dir=$(mktemp -d)
printf '{}\n' > "$tofu_docker_config_dir/config.json"
trap cleanup EXIT
run_tofu init

run_tofu plan -out="$plan_file"
run_tofu apply "$plan_file"

kubectl -n "$namespace" wait --for=condition=Ready \
  "cluster.postgresql.cnpg.io/$postgres_cluster" --timeout=5m

postgres_pod=$(kubectl -n "$namespace" get pods \
  -l "cnpg.io/cluster=${postgres_cluster},role=primary" \
  -o jsonpath='{.items[0].metadata.name}')
postgres_username=$(kubectl -n "$namespace" get secret "$postgres_app_secret" \
  -o jsonpath='{.data.username}' | base64 --decode)
postgres_password=$(kubectl -n "$namespace" get secret "$postgres_app_secret" \
  -o jsonpath='{.data.password}' | base64 --decode)
postgres_host=$(kubectl -n "$namespace" get secret "$postgres_app_secret" \
  -o jsonpath='{.data.host}' | base64 --decode)
controller_url=$(kubectl -n "$namespace" get secret "$postgres_app_secret" \
  -o jsonpath='{.data.uri}' | base64 --decode)

kubectl -n "$namespace" exec "$postgres_pod" -- \
  env PGPASSWORD="$postgres_password" psql -h "$postgres_host" -U "$postgres_username" -d "$postgres_database" -c \
  'CREATE TABLE IF NOT EXISTS schema_migrations (id TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now());'

migration_id=0001_platform_metadata
migration_applied=$(kubectl -n "$namespace" exec "$postgres_pod" -- \
  env PGPASSWORD="$postgres_password" psql -h "$postgres_host" -U "$postgres_username" -d "$postgres_database" -tAc \
  "SELECT 1 FROM schema_migrations WHERE id = '${migration_id}'")
if [[ "$migration_applied" != "1" ]]; then
  kubectl -n "$namespace" exec -i "$postgres_pod" -- \
    env PGPASSWORD="$postgres_password" psql -h "$postgres_host" -U "$postgres_username" -d "$postgres_database" \
    < "$root_dir/migrations/0001_platform_metadata.sql"
  kubectl -n "$namespace" exec "$postgres_pod" -- \
    env PGPASSWORD="$postgres_password" psql -h "$postgres_host" -U "$postgres_username" -d "$postgres_database" -c \
    "INSERT INTO schema_migrations (id) VALUES ('${migration_id}');"
fi

kubectl -n "$namespace" create secret generic "$controller_secret" \
  --from-literal=url="$controller_url" \
  --dry-run=client -o yaml | kubectl apply -f -

if ! "$skip_controller"; then
  cd "$root_dir"
  "${docker_cmd[@]}" build -t sandtrap-controller:0.1.0 .
  "${docker_cmd[@]}" save sandtrap-controller:0.1.0 | "${privileged[@]}" k3s ctr images import -
  kubectl apply -k deploy/controller
  kubectl -n "$namespace" rollout status deployment/sandtrap-controller --timeout=2m
fi

echo
echo "Sandtrap foundation is deployed."
echo "Check services: kubectl -n ${namespace} get pods,pvc,svc"
echo "Inspect platform status: kubectl -n ${namespace} port-forward deployment/sandtrap-controller 8080:8080"
echo "Then run: go run ./cmd/sandtrap platform status"
echo "Read telemetry access: docs/Docs/Maintainer Runbook — Control Plane and Telemetry.md"
echo "Platform status is operational; lifecycle and backend-query adapters are not implemented yet."
