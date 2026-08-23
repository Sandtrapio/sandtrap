#!/usr/bin/env bash
# Verify the deployed controller database role against the Phase Zero contract.
set -euo pipefail

root_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
namespace=sandtrap-system
image=ghcr.io/cloudnative-pg/postgresql:17-standard-trixie@sha256:6b7e6a1267254902840efa9936bbeb0a398a79b5b9cb2e82218e4a92b602e97c
wait_timeout=3m

usage() {
  cat <<'EOF'
Usage: scripts/verify-postgres-privileges.sh [options]

Options:
  --namespace <name>   Kubernetes namespace (default: sandtrap-system).
  --image <reference>  PostgreSQL client image.
  --timeout <duration> Job completion timeout (default: 3m).
  -h, --help           Show this help.

Creates a checksum-addressed, non-mutating Job that connects with the controller
Secret and fails unless required DML is present and schema/role administration
remains prohibited.
EOF
}

while (($#)); do
  case "$1" in
    --namespace|--image|--timeout)
      (($# >= 2)) || { echo "Option $1 requires a value." >&2; exit 2; }
      option=$1
      option_value=$2
      case "$option" in
        --namespace) namespace=$option_value ;;
        --image) image=$option_value ;;
        --timeout) wait_timeout=$option_value ;;
      esac
      shift 2
      ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[[ "$namespace" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "Invalid namespace." >&2; exit 2; }
[[ "$image" =~ ^[A-Za-z0-9./:@_-]+$ ]] || { echo "Invalid image reference." >&2; exit 2; }
[[ "$wait_timeout" =~ ^[1-9][0-9]*[smh]$ ]] || { echo "Invalid timeout." >&2; exit 2; }

for required in cut kubectl sed sha256sum; do
  command -v "$required" >/dev/null || { echo "Required command is missing: $required" >&2; exit 1; }
done

contract_sha=$(
  {
    sha256sum "$root_dir/deploy/postgres/privilege-check.sql"
    sha256sum "$root_dir/deploy/postgres/privilege-check-job.yaml.tpl"
    printf 'image=%s\n' "$image"
  } | sha256sum | cut -d' ' -f1
)
short_sha=${contract_sha:0:16}
config_map_name="sandtrap-db-privileges-$short_sha"
job_name="sandtrap-db-privileges-$short_sha-$(date -u +%Y%m%d%H%M%S)"

if ! kubectl -n "$namespace" get configmap "$config_map_name" >/dev/null 2>&1; then
  kubectl -n "$namespace" create configmap "$config_map_name" \
    --from-file="privilege-check.sql=$root_dir/deploy/postgres/privilege-check.sql" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$namespace" annotate configmap "$config_map_name" \
    "sandtrap.dev/privilege-contract-sha256=$contract_sha" --overwrite >/dev/null
  kubectl -n "$namespace" patch configmap "$config_map_name" --type=merge \
    -p '{"immutable":true}' >/dev/null
fi

if ! kubectl -n "$namespace" get job "$job_name" >/dev/null 2>&1; then
  escaped_image=${image//&/\\&}
  sed \
    -e "s|__JOB_NAME__|$job_name|g" \
    -e "s|__NAMESPACE__|$namespace|g" \
    -e "s|__CONTRACT_SHA__|$contract_sha|g" \
    -e "s|__CONFIG_MAP_NAME__|$config_map_name|g" \
    -e "s|__IMAGE__|$escaped_image|g" \
    "$root_dir/deploy/postgres/privilege-check-job.yaml.tpl" | kubectl apply -f - >/dev/null
fi

if ! kubectl -n "$namespace" wait --for=condition=Complete "job/$job_name" --timeout="$wait_timeout"; then
  echo "Controller privilege verification failed; controller rollout is blocked." >&2
  kubectl -n "$namespace" logs "job/$job_name" --tail=100 >&2 || true
  exit 1
fi
kubectl -n "$namespace" logs "job/$job_name" --tail=100
