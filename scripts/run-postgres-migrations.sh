#!/usr/bin/env bash
# Materialize and run the checksum-addressed PostgreSQL migration Job.
set -euo pipefail

root_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
namespace=sandtrap-system
image=sandtrap-controller:0.1.0
runner_id=
wait_timeout=3m

usage() {
  cat <<'EOF'
Usage: scripts/run-postgres-migrations.sh --runner-id <sha256:image-id> [options]

Options:
  --runner-id <id>       Required immutable runner image identifier.
  --image <reference>    Runner image reference (default: sandtrap-controller:0.1.0).
  --namespace <name>     Kubernetes namespace (default: sandtrap-system).
  --timeout <duration>   Job completion timeout (default: 3m).
  -h, --help             Show this help.

The command creates an immutable, checksum-addressed migration ConfigMap and a
bounded Job. It exits zero only after that exact bundle has completed. Existing
successful Jobs are reused; existing failed Jobs are retained for diagnosis.
EOF
}

while (($#)); do
  case "$1" in
    --runner-id|--image|--namespace|--timeout)
      (($# >= 2)) || { echo "Option $1 requires a value." >&2; exit 2; }
      option=$1
      option_value=$2
      case "$option" in
        --runner-id) runner_id=$option_value ;;
        --image) image=$option_value ;;
        --namespace) namespace=$option_value ;;
        --timeout) wait_timeout=$option_value ;;
      esac
      shift 2
      continue
      ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

[[ "$runner_id" =~ ^sha256:[a-f0-9]{64}$ ]] || {
  echo "--runner-id must be a sha256 image identifier." >&2
  exit 2
}
[[ "$image" =~ ^[A-Za-z0-9./:@_-]+$ ]] || { echo "Invalid image reference." >&2; exit 2; }
[[ "$namespace" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "Invalid namespace." >&2; exit 2; }
[[ "$wait_timeout" =~ ^[1-9][0-9]*[smh]$ ]] || { echo "Invalid timeout." >&2; exit 2; }

for command in cut find kubectl sed sha256sum; do
  command -v "$command" >/dev/null || { echo "Required command is missing: $command" >&2; exit 1; }
done

mapfile -t migration_names < <(
  find "$root_dir/migrations" -maxdepth 1 -type f -name '*.sql' -printf '%f\n' | LC_ALL=C sort
)
((${#migration_names[@]} > 0)) || { echo "No migrations found." >&2; exit 1; }

bundle_sha=$(
  {
    printf 'runner=%s\n' "$runner_id"
    printf 'image=%s\n' "$image"
    printf 'job-template='
    sha256sum "$root_dir/deploy/postgres/migration-job.yaml.tpl" | cut -d' ' -f1
    for name in "${migration_names[@]}"; do
      [[ "$name" =~ ^[0-9]{4}_[a-z0-9_]+\.sql$ ]] || {
        echo "Invalid migration filename: $name" >&2
        exit 1
      }
      printf '%s\0' "$name"
      sha256sum "$root_dir/migrations/$name" | cut -d' ' -f1
    done
  } | sha256sum | cut -d' ' -f1
)
bundle_short=${bundle_sha:0:16}
config_map_name="sandtrap-migrations-$bundle_short"
job_name="sandtrap-migrate-$bundle_short"

if kubectl -n "$namespace" get job "$job_name" >/dev/null 2>&1; then
  existing_job_sha=$(kubectl -n "$namespace" get job "$job_name" \
    -o jsonpath='{.metadata.annotations.sandtrap\.dev/migration-bundle-sha256}')
  if [[ "$existing_job_sha" != "$bundle_sha" ]]; then
    echo "Job $job_name does not match bundle $bundle_sha." >&2
    exit 1
  fi
  if [[ "$(kubectl -n "$namespace" get job "$job_name" -o jsonpath='{.status.conditions[?(@.type=="Complete")].status}')" == "True" ]]; then
    echo "Migration bundle $bundle_short already completed."
    exit 0
  fi
  echo "Migration Job $job_name already exists but is not complete." >&2
  echo "Inspect it with: kubectl -n $namespace describe job/$job_name" >&2
  echo "Logs: kubectl -n $namespace logs job/$job_name" >&2
  exit 1
fi

if ! kubectl -n "$namespace" get configmap "$config_map_name" >/dev/null 2>&1; then
  config_args=()
  for name in "${migration_names[@]}"; do
    config_args+=(--from-file="$name=$root_dir/migrations/$name")
  done
  kubectl -n "$namespace" create configmap "$config_map_name" \
    "${config_args[@]}" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$namespace" annotate configmap "$config_map_name" \
    "sandtrap.dev/migration-bundle-sha256=$bundle_sha" --overwrite >/dev/null
  kubectl -n "$namespace" patch configmap "$config_map_name" --type=merge \
    -p '{"immutable":true}' >/dev/null
else
  existing_bundle_sha=$(kubectl -n "$namespace" get configmap "$config_map_name" \
    -o jsonpath='{.metadata.annotations.sandtrap\.dev/migration-bundle-sha256}')
  existing_immutable=$(kubectl -n "$namespace" get configmap "$config_map_name" -o jsonpath='{.immutable}')
  if [[ "$existing_bundle_sha" != "$bundle_sha" || "$existing_immutable" != "true" ]]; then
    echo "ConfigMap $config_map_name does not match bundle $bundle_sha." >&2
    exit 1
  fi
fi

escaped_image=${image//&/\\&}
escaped_runner_id=${runner_id//&/\\&}
sed \
  -e "s|__JOB_NAME__|$job_name|g" \
  -e "s|__NAMESPACE__|$namespace|g" \
  -e "s|__BUNDLE_SHA__|$bundle_sha|g" \
  -e "s|__RUNNER_ID__|$escaped_runner_id|g" \
  -e "s|__IMAGE__|$escaped_image|g" \
  -e "s|__CONFIG_MAP_NAME__|$config_map_name|g" \
  "$root_dir/deploy/postgres/migration-job.yaml.tpl" | kubectl apply -f - >/dev/null

if ! kubectl -n "$namespace" wait --for=condition=Complete "job/$job_name" --timeout="$wait_timeout"; then
  echo "Migration Job $job_name did not complete; controller rollout is blocked." >&2
  kubectl -n "$namespace" logs "job/$job_name" --tail=100 >&2 || true
  exit 1
fi

kubectl -n "$namespace" logs "job/$job_name" --tail=100
echo "Migration bundle $bundle_short completed."
