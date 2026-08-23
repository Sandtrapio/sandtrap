#!/usr/bin/env bash
# Build (optional), import the controller image into local K3s, and roll the Deployment.
# This is the Phase 0 live rollout step that exposes kubernetes.postgresql_backup in platform status.
set -euo pipefail

root_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
namespace=sandtrap-system
image=sandtrap-controller:0.1.0
wait_timeout=2m
skip_build=false
skip_deploy=false
privileged=()
docker_cmd=()

usage() {
  cat <<'EOF'
Usage: scripts/import-controller-image.sh [options]

Options:
  --image <reference>  Controller image tag (default: sandtrap-controller:0.1.0).
  --namespace <name>   Kubernetes namespace (default: sandtrap-system).
  --timeout <duration> Rollout timeout (default: 2m).
  --skip-build         Import the existing local image without rebuilding.
  --skip-deploy        Import only; do not apply or restart the controller.
  -h, --help           Show this help.

Builds the controller image when needed, imports it into the local K3s
containerd store (requires root or sudo for the host socket), applies
deploy/controller, and restarts the Deployment so imagePullPolicy IfNotPresent
picks up the newly imported layers. Use this after Phase 0 source changes so
live platform status includes kubernetes.postgresql_backup.
EOF
}

while (($#)); do
  case "$1" in
    --image|--namespace|--timeout)
      (($# >= 2)) || { echo "Option $1 requires a value." >&2; exit 2; }
      option=$1
      option_value=$2
      case "$option" in
        --image) image=$option_value ;;
        --namespace) namespace=$option_value ;;
        --timeout) wait_timeout=$option_value ;;
      esac
      shift 2
      ;;
    --skip-build) skip_build=true; shift ;;
    --skip-deploy) skip_deploy=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[[ "$image" =~ ^[A-Za-z0-9./:@_-]+$ ]] || { echo "Invalid image reference." >&2; exit 2; }
[[ "$namespace" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "Invalid namespace." >&2; exit 2; }
[[ "$wait_timeout" =~ ^[1-9][0-9]*[smh]$ ]] || { echo "Invalid timeout." >&2; exit 2; }

require_command() {
  command -v "$1" >/dev/null || {
    echo "Required command is missing: $1" >&2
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

if (( EUID == 0 )); then
  privileged=()
elif command -v sudo >/dev/null; then
  privileged=(sudo)
else
  echo "Run this script as root or install sudo for the current Ubuntu user." >&2
  exit 1
fi

require_command k3s
require_command kubectl
configure_docker

cd "$root_dir"
if ! "$skip_build"; then
  echo "Building ${image}."
  "${docker_cmd[@]}" build -t "$image" .
fi

if ! "${docker_cmd[@]}" image inspect "$image" >/dev/null 2>&1; then
  echo "Local image ${image} was not found. Build it first or omit --skip-build." >&2
  exit 1
fi

echo "Importing ${image} into local K3s containerd."
"${docker_cmd[@]}" save "$image" | "${privileged[@]}" k3s ctr images import -

if "$skip_deploy"; then
  echo "Image imported. Skipped controller deploy (--skip-deploy)."
  exit 0
fi

echo "Applying controller manifests and restarting the Deployment."
kubectl apply -k deploy/controller
kubectl -n "$namespace" rollout restart "deployment/sandtrap-controller"
kubectl -n "$namespace" rollout status "deployment/sandtrap-controller" --timeout="$wait_timeout"

echo
echo "Controller image ${image} is imported and rolled out."
echo "Confirm backup freshness with:"
echo "  kubectl -n ${namespace} port-forward deployment/sandtrap-controller 8080:8080"
echo "  go run ./cmd/sandtrap platform status"
echo "Expect kubernetes.postgresql_backup healthy after a successful labeled backup Job."
