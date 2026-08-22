#!/usr/bin/env bash
# Restore the newest logical backup into an isolated PostgreSQL process.
set -euo pipefail

root_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
namespace=sandtrap-system
wait_timeout=15m
evidence_dir="$root_dir/docs/operations/postgres-restore-drills"

usage() {
  cat <<'EOF'
Usage: scripts/verify-postgres-restore.sh [options]

Options:
  --namespace <name>      Kubernetes namespace (default: sandtrap-system).
  --timeout <duration>    Restore completion timeout (default: 15m).
  --evidence-dir <path>   Evidence output directory.
  -h, --help              Show this help.

Restores the newest checked backup into an empty disposable PostgreSQL instance,
verifies schema objects and the controller privilege boundary, and records a
sanitized Markdown evidence file. It never modifies the live database.
EOF
}

while (($#)); do
  case "$1" in
    --namespace|--timeout|--evidence-dir)
      (($# >= 2)) || { echo "Option $1 requires a value." >&2; exit 2; }
      option=$1
      option_value=$2
      case "$option" in
        --namespace) namespace=$option_value ;;
        --timeout) wait_timeout=$option_value ;;
        --evidence-dir) evidence_dir=$option_value ;;
      esac
      shift 2
      ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[[ "$namespace" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "Invalid namespace." >&2; exit 2; }
[[ "$wait_timeout" =~ ^[1-9][0-9]*[smh]$ ]] || { echo "Invalid timeout." >&2; exit 2; }
for required in cut kubectl sed sha256sum; do
  command -v "$required" >/dev/null || { echo "Required command is missing: $required" >&2; exit 1; }
done
kubectl -n "$namespace" get pvc sandtrap-postgresql-backups >/dev/null

contract_sha=$(
  sha256sum "$root_dir/deploy/postgres/role-contract.sql" \
    "$root_dir/deploy/postgres/privilege-check.sql" \
    "$root_dir/deploy/postgres/restore-drill-job.yaml.tpl" |
    sha256sum | cut -d' ' -f1
)
short_sha=${contract_sha:0:12}
config_map_name="sandtrap-restore-contract-$short_sha"
stamp=$(date -u +%Y%m%dT%H%M%SZ)
job_name="sandtrap-restore-drill-${stamp,,}"

if ! kubectl -n "$namespace" get configmap "$config_map_name" >/dev/null 2>&1; then
  kubectl -n "$namespace" create configmap "$config_map_name" \
    --from-file="role-contract.sql=$root_dir/deploy/postgres/role-contract.sql" \
    --from-file="privilege-check.sql=$root_dir/deploy/postgres/privilege-check.sql" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$namespace" annotate configmap "$config_map_name" \
    "sandtrap.dev/restore-contract-sha256=$contract_sha" --overwrite >/dev/null
  kubectl -n "$namespace" patch configmap "$config_map_name" --type=merge \
    -p '{"immutable":true}' >/dev/null
fi

sed \
  -e "s|__JOB_NAME__|$job_name|g" \
  -e "s|__NAMESPACE__|$namespace|g" \
  -e "s|__CONTRACT_SHA__|$contract_sha|g" \
  -e "s|__CONFIG_MAP_NAME__|$config_map_name|g" \
  "$root_dir/deploy/postgres/restore-drill-job.yaml.tpl" | kubectl apply -f - >/dev/null

if ! kubectl -n "$namespace" wait --for=condition=Complete "job/$job_name" --timeout="$wait_timeout"; then
  echo "PostgreSQL restore drill failed; evidence was not recorded." >&2
  kubectl -n "$namespace" logs "job/$job_name" --tail=100 >&2 || true
  exit 1
fi

result=$(kubectl -n "$namespace" logs "job/$job_name" --tail=100 | grep '^RESTORE_EVIDENCE ')
[[ "$result" == *" result=pass" ]] || { echo "Restore Job returned no passing evidence." >&2; exit 1; }
backup=$(sed -n 's/.* backup=\([^ ]*\).*/\1/p' <<<"$result")
postgres_major=$(sed -n 's/.* postgres_major=\([^ ]*\).*/\1/p' <<<"$result")
migration_count=$(sed -n 's/.* migration_count=\([^ ]*\).*/\1/p' <<<"$result")
duration=$(sed -n 's/.* duration_seconds=\([^ ]*\).*/\1/p' <<<"$result")

mkdir -p "$evidence_dir"
evidence_file="$evidence_dir/${stamp}.md"
cat >"$evidence_file" <<EOF
# PostgreSQL restore drill — $stamp

- Result: pass
- Source backup: \`$backup\`
- Target: disposable in-cluster PostgreSQL process with isolated \`emptyDir\`
- PostgreSQL major version: \`$postgres_major\`
- Verified migration rows: \`$migration_count\`
- Recovery duration: \`${duration}s\`
- Operator: \`$(id -un)\`
- Verification: checksum, empty-target restore, migration ledger, representative schema objects, foreign keys, indexes, and controller least-privilege contract
- Cleanup: Job has a seven-day TTL; its PostgreSQL process stopped before completion and its data is ephemeral
EOF
printf 'Restore drill passed; evidence: %s\n' "$evidence_file"
