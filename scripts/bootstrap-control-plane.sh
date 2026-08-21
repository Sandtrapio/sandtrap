#!/usr/bin/env bash
# Bootstrap the maintainer-operated, single-node control-plane foundation.
set -euo pipefail

root_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
namespace=sandtrap-system
postgres_cluster=sandtrap-postgresql
postgres_database=sandtrap_control
postgres_host=sandtrap-postgresql-rw
migrator_role=sandtrap_migrator
migrator_secret=sandtrap-postgresql-migrator
controller_role=sandtrap_controller
controller_role_secret=sandtrap-postgresql-controller
backup_role=sandtrap_backup
backup_secret=sandtrap-postgresql-backup
emergency_secret=sandtrap-postgresql-superuser
controller_secret=sandtrap-controller-database
assume_yes=false
backup_confirmed=false
skip_controller=false
plan_file=sandtrap.tfplan
privileged=()
docker_cmd=()
original_args=("$@")
tofu_docker_config_dir=
secret_work_dir=

cleanup() {
  rm -f "$root_dir/infra/$plan_file"
  case "$tofu_docker_config_dir" in
    /tmp/sandtrap-tofu-docker.*) rm -rf -- "$tofu_docker_config_dir" ;;
  esac
  case "$secret_work_dir" in
    /dev/shm/sandtrap-db-secrets.*) rm -rf -- "$secret_work_dir" ;;
  esac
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

The script generates independent migrator, controller, and backup credentials
directly in Kubernetes. CloudNativePG manages the roles and its emergency
superuser credential. No password is accepted as an argument or stored in
OpenTofu plan/state.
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

secret_value() {
  kubectl -n "$namespace" get secret "$1" -o "jsonpath={.data.$2}" | base64 --decode
}

ensure_role_secret() {
  local secret_name=$1
  local role_name=$2
  local password_file="$secret_work_dir/$secret_name.password"
  local existing_username
  local existing_type
  local existing_password
  local password

  if kubectl -n "$namespace" get secret "$secret_name" >/dev/null 2>&1; then
    existing_username=$(secret_value "$secret_name" username)
    existing_type=$(kubectl -n "$namespace" get secret "$secret_name" -o jsonpath='{.type}')
    existing_password=$(secret_value "$secret_name" password)
    if [[ "$existing_username" != "$role_name" ]]; then
      echo "Secret $secret_name has username $existing_username; expected $role_name." >&2
      exit 1
    fi
    if [[ "$existing_type" != "kubernetes.io/basic-auth" ]] || \
       [[ ! "$existing_password" =~ ^[A-Za-z0-9._~-]{24,}$ ]]; then
      echo "Secret $secret_name must be kubernetes.io/basic-auth with a 24+ character URL-safe password." >&2
      exit 1
    fi
    unset existing_password
    kubectl -n "$namespace" label secret "$secret_name" cnpg.io/reload=true --overwrite >/dev/null
    return
  fi

  password=$("$root_dir/scripts/gen-password.sh" 32)
  printf '%s' "$password" > "$password_file"
  unset password
  chmod 600 "$password_file"
  kubectl -n "$namespace" create secret generic "$secret_name" \
    --type=kubernetes.io/basic-auth \
    --from-literal="username=$role_name" \
    --from-file="password=$password_file" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$namespace" label secret "$secret_name" cnpg.io/reload=true --overwrite >/dev/null
  rm -f -- "$password_file"
  echo "Created database credential Secret $secret_name."
}

install_pgpass() {
  local username=$1
  local password=$2
  local remote_file=$3
  local escaped_password

  escaped_password=${password//\\/\\\\}
  escaped_password=${escaped_password//:/\\:}

  printf '*:*:*:%s:%s\n' "$username" "$escaped_password" | \
    kubectl -n "$namespace" exec -i "$postgres_pod" -- \
      sh -c 'umask 077; cat > "$1"' sh "$remote_file"
}

run_psql_file() {
  local username=$1
  local password=$2
  local sql_file=$3
  local remote_file="/tmp/sandtrap-pgpass-$$-${RANDOM}"
  local status

  install_pgpass "$username" "$password" "$remote_file"
  set +e
  kubectl -n "$namespace" exec -i "$postgres_pod" -- \
    env "PGPASSFILE=$remote_file" psql -h "$postgres_host" -U "$username" \
      -d "$postgres_database" -v ON_ERROR_STOP=1 < "$sql_file"
  status=$?
  set -e
  kubectl -n "$namespace" exec "$postgres_pod" -- rm -f -- "$remote_file"
  return "$status"
}

run_psql_query() {
  local username=$1
  local password=$2
  local query=$3
  local remote_file="/tmp/sandtrap-pgpass-$$-${RANDOM}"
  local status

  install_pgpass "$username" "$password" "$remote_file"
  set +e
  kubectl -n "$namespace" exec "$postgres_pod" -- \
    env "PGPASSFILE=$remote_file" psql -h "$postgres_host" -U "$username" \
      -d "$postgres_database" -v ON_ERROR_STOP=1 -tAc "$query"
  status=$?
  set -e
  kubectl -n "$namespace" exec "$postgres_pod" -- rm -f -- "$remote_file"
  return "$status"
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
tofu_docker_config_dir=$(mktemp -d /tmp/sandtrap-tofu-docker.XXXXXX)
trap cleanup EXIT
secret_work_dir=$(mktemp -d /dev/shm/sandtrap-db-secrets.XXXXXX)
chmod 700 "$secret_work_dir"
printf '{}\n' > "$tofu_docker_config_dir/config.json"
run_tofu init

# The role Secrets must exist before a fresh Cluster can initialize. Apply only
# the namespace and operator first, create the Secrets directly with kubectl,
# then review and apply the complete OpenTofu plan.
run_tofu apply -auto-approve \
  -target=kubernetes_namespace_v1.platform \
  -target=helm_release.cloudnative_pg

ensure_role_secret "$migrator_secret" "$migrator_role"
ensure_role_secret "$controller_role_secret" "$controller_role"
ensure_role_secret "$backup_secret" "$backup_role"

run_tofu plan -out="$plan_file"
run_tofu apply "$plan_file"

kubectl -n "$namespace" wait --for=condition=Ready \
  "cluster.postgresql.cnpg.io/$postgres_cluster" --timeout=5m

postgres_pod=$(kubectl -n "$namespace" get pods \
  -l "cnpg.io/cluster=${postgres_cluster},role=primary" \
  -o jsonpath='{.items[0].metadata.name}')
emergency_username=$(secret_value "$emergency_secret" username)
emergency_password=$(secret_value "$emergency_secret" password)
migrator_password=$(secret_value "$migrator_secret" password)
controller_password=$(secret_value "$controller_role_secret" password)

# The emergency identity is used only to transfer pre-ADR ownership and apply
# the privilege boundary. Its credential is never injected into a workload.
run_psql_file "$emergency_username" "$emergency_password" \
  "$root_dir/deploy/postgres/role-contract.sql"
unset emergency_password

run_psql_query "$migrator_role" "$migrator_password" \
  'CREATE TABLE IF NOT EXISTS schema_migrations (id TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now());' \
  >/dev/null

migration_id=0001_platform_metadata
migration_applied=$(run_psql_query "$migrator_role" "$migrator_password" \
  "SELECT 1 FROM schema_migrations WHERE id = '${migration_id}'")
if [[ "$migration_applied" != "1" ]]; then
  run_psql_file "$migrator_role" "$migrator_password" \
    "$root_dir/migrations/0001_platform_metadata.sql"
  run_psql_query "$migrator_role" "$migrator_password" \
    "INSERT INTO schema_migrations (id) VALUES ('${migration_id}');" >/dev/null
fi
unset migrator_password

controller_url_file="$secret_work_dir/controller.url"
printf 'postgresql://%s:%s@%s:5432/%s?sslmode=require' \
  "$controller_role" "$controller_password" "$postgres_host" "$postgres_database" \
  > "$controller_url_file"
unset controller_password
kubectl -n "$namespace" create secret generic "$controller_secret" \
  --from-file="url=$controller_url_file" \
  --dry-run=client -o yaml | kubectl apply -f -
rm -f -- "$controller_url_file"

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
echo "Controller lifecycle APIs are available; CLI lifecycle and scoped backend-query wiring remain."
