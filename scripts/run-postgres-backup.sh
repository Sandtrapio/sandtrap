#!/usr/bin/env bash
# Apply the daily backup schedule and prove it by running one bounded backup.
set -euo pipefail

root_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
namespace=sandtrap-system
wait_timeout=10m

usage() {
  cat <<'EOF'
Usage: scripts/run-postgres-backup.sh [options]

Options:
  --namespace <name>   Kubernetes namespace (default: sandtrap-system).
  --timeout <duration> Backup completion timeout (default: 10m).
  -h, --help           Show this help.

Applies the backup PVC/CronJob, starts one manual Job, verifies completion, and
prints only the artifact name and checksum emitted by the backup workload.
EOF
}

while (($#)); do
  case "$1" in
    --namespace|--timeout)
      (($# >= 2)) || { echo "Option $1 requires a value." >&2; exit 2; }
      option=$1
      option_value=$2
      case "$option" in
        --namespace) namespace=$option_value ;;
        --timeout) wait_timeout=$option_value ;;
      esac
      shift 2
      ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[[ "$namespace" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "Invalid namespace." >&2; exit 2; }
[[ "$wait_timeout" =~ ^[1-9][0-9]*[smh]$ ]] || { echo "Invalid timeout." >&2; exit 2; }
command -v kubectl >/dev/null || { echo "Required command is missing: kubectl" >&2; exit 1; }

sed "s/namespace: sandtrap-system/namespace: $namespace/g" \
  "$root_dir/deploy/postgres/backup.yaml" | kubectl apply -f -

job_name="sandtrap-postgresql-backup-manual-$(date -u +%Y%m%d%H%M%S)"
kubectl -n "$namespace" create job "$job_name" --from=cronjob/sandtrap-postgresql-backup >/dev/null
if ! kubectl -n "$namespace" wait --for=condition=Complete "job/$job_name" --timeout="$wait_timeout"; then
  echo "PostgreSQL backup Job $job_name failed or timed out." >&2
  kubectl -n "$namespace" logs "job/$job_name" --tail=100 >&2 || true
  exit 1
fi
kubectl -n "$namespace" logs "job/$job_name" --tail=20
