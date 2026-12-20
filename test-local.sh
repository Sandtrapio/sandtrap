#!/usr/bin/env bash
# Runs CI jobs on this machine.
#
#   ./test-local.sh [job...]     no job: every job, in order
#   ./test-local.sh --list       the job names
#
# Exit status: 0 every selected check passed; 1 a check failed (the run stops there) or the database
# container could not be removed; 2 bad arguments; 3 nothing failed, but something could not be run
# (listed as NOT RUN); 130 or 143 interrupted.
#
# The integration tests DROP SCHEMA ... CASCADE and delete rows. postgres-integration only ever runs
# them against a postgres:17 container that this script creates and removes, after checking that the
# server it connects to is that container. It needs a local docker daemon.
#
# Database settings, NODE_OPTIONS, npm configuration and Go's flags, workspace and target platform
# are not inherited: any of them could point a test at your data or keep it from running.
set -euo pipefail

repo="$(cd "$(dirname "$0")" && pwd)"
all_jobs=(build unit catalog controller postgres-integration log-gateway image web e2e)

selected=()
for argument in "$@"; do
  case "$argument" in
    -h | --help) sed -n '2,/^set /{/^set /!p;}' "$0"; exit 0 ;;
    --list) printf '%s\n' "${all_jobs[@]}"; exit 0 ;;
  esac
  known=""
  for name in "${all_jobs[@]}"; do
    if [ "$name" = "$argument" ]; then known=1; fi
  done
  [ -n "$known" ] || { echo "test-local.sh: unknown job '$argument'; jobs: ${all_jobs[*]}" >&2; exit 2; }
  selected+=("$argument")
done
[ ${#selected[@]} -gt 0 ] || selected=("${all_jobs[@]}")

for name in $(compgen -e); do
  case "$name" in
    PG* | SANDTRAP_* | DATABASE_URL | NODE_OPTIONS | [Nn][Pp][Mm]_[Cc][Oo][Nn][Ff][Ii][Gg]_*) unset "$name" ;;
  esac
done
export CI=true # as on a hosted runner; the log gateway read-back then fails, not skips, without jq
# A non-empty GOFLAGS also overrides what `go env -w` saved, so a -run, -skip, -tags or -exec from
# either place is dropped.
export GOFLAGS=-count=1 GOWORK=off
if command -v go >/dev/null; then
  GOOS="$(cd "$repo" && go env GOHOSTOS)"
  GOARCH="$(cd "$repo" && go env GOHOSTARCH)"
  export GOOS GOARCH
fi

work="$(mktemp -d)"
not_run="$work/not-run"
: >"$not_run"
database_id_file="$work/postgres.cid"
database_host_file="$work/docker-host"
# No npm settings from ~/.npmrc or the global npmrc either (script-shell there would skip every
# script): npm is pointed at two files that do not exist.
export npm_config_userconfig="$work/npmrc-user" npm_config_globalconfig="$work/npmrc-global"

# Talks to the daemon the database container was created on, even if `docker context use` has moved
# since: on another daemon a container that is still running would look gone.
database_docker() {
  env -u DOCKER_CONTEXT DOCKER_HOST="$(cat "$database_host_file")" docker "$@"
}

# Removes only the container this run created, by the ID docker wrote for it. The ID is kept until
# the container is known to be gone, so a failed removal is tried again.
remove_database() {
  [ -s "$database_id_file" ] || return 0
  local id left
  id="$(cat "$database_id_file")"
  if ! database_docker rm -f -v "$id" >/dev/null 2>&1; then
    left="$(database_docker ps -a -q --no-trunc --filter "id=$id" 2>/dev/null)" && [ -z "$left" ] || return 1
  fi
  rm -f "$database_id_file"
}

# Starts the database container: `docker run -d --rm --cidfile ...` with the given arguments. A host
# port taken between docker choosing it and binding it fails the run ("port is already allocated", or
# a failed TCP listen: "address already in use", or "Only one usage of each socket address" on
# Windows; a Unix-socket bind error is not one); that, and only that, is tried once more, after the failed attempt's
# container and cidfile are gone (docker refuses to reuse a cidfile). Any other error fails at once.
# Docker's error text is always shown.
start_database() {
  local errors="$work/docker-run.err" attempt
  for attempt in 1 2; do
    if database_docker run -d --rm --cidfile "$database_id_file" "$@" >/dev/null 2>"$errors"; then
      return 0
    fi
    cat "$errors" >&2
    if [ "$attempt" -eq 2 ] || ! grep -qiE 'Bind for .* failed: port is already allocated|listen tcp[46]? [^ ]+:[0-9]+: bind: (address already in use|Only one usage of each socket address)' "$errors"; then
      return 1 # the container, if docker made one, is removed by cleanup
    fi
    echo "test-local.sh: host port taken; removing the failed container and trying once more" >&2
    remove_database || die "could not remove the container of the failed attempt"
    rm -f "$database_id_file" # remove_database leaves an empty cidfile, which docker would refuse to reuse
  done
}

leftover_advice() {
  echo "container $1 may still be running. Remove it: docker rm -f -v $1"
}

cleanup() {
  local status=$?
  trap '' INT TERM
  if ! remove_database && ! { sleep 1; remove_database; }; then
    echo "test-local.sh: $(leftover_advice "$(cat "$database_id_file")")" >&2
    # A failure or interrupt keeps its status; "passed" and "not run" do not.
    if [ "$status" -eq 0 ] || [ "$status" -eq 3 ]; then status=1; fi
  fi
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Records one check of the current job as not run; the rest of the job goes on.
missing() {
  echo "$current: $1" >>"$not_run"
  : >"$work/partial"
}

# Ends the current job as not run.
skip() {
  echo "$current: $1" >>"$not_run"
  : >"$work/skipped"
  exit 0
}

need() {
  command -v "$1" >/dev/null || skip "$1 is not installed"
}

need_docker() {
  command -v docker >/dev/null || skip "docker is not installed$1"
  docker info >/dev/null 2>&1 || skip "the docker daemon is not reachable$1"
}

# A remote daemon publishes its loopback ports on its own host, so this machine's same port is
# somebody else's server.
need_local_docker() {
  local endpoint
  endpoint="$(docker context inspect --format '{{.Endpoints.docker.Host}}' 2>/dev/null)" || endpoint=""
  case "$endpoint" in
    unix://* | npipe://*) echo "$endpoint" >"$database_host_file" ;;
    *) skip "the docker daemon is not local (endpoint '${endpoint:-unknown}')$1" ;;
  esac
}

die() {
  echo "test-local.sh: $1" >&2
  exit 1
}

random_hex() { # bytes
  od -An -N"$1" -tx1 /dev/urandom | tr -d ' \n'
}

fixture_tests() {
  (cd fixtures/http-api && go test ./...)
  (cd fixtures/dependency-emulator && go test ./...)
}

# pipeline.yml, the `ci` jobs. vet is extra.
job_build() {
  need go
  go build ./...
  go vet ./...
  if command -v golangci-lint >/dev/null; then
    golangci-lint run ./...
  else
    missing "golangci-lint is not on PATH (CI uses v2.15.0), so lint did not run"
  fi
}

# test.yml, job by job.
job_unit() {
  need go
  command -v kubectl >/dev/null || missing "kubectl is not installed, so the manifest render test skips itself"
  command -v curl >/dev/null || missing "curl is not installed, so the portal smoke tests skip themselves"
  command -v python3 >/dev/null || missing "python3 is not installed, so the portal smoke tests skip themselves"
  local jq=1
  if ! command -v jq >/dev/null; then
    jq=""
    missing "jq is not installed, so the log gateway read-back checks did not run"
    unset CI # with CI set they fail without jq instead of skipping
  fi
  go test ./...
  [ -z "$jq" ] || go test ./internal/loggateway -run Readback -v -count=1
  go test -race ./internal/ops/... ./cmd/sandtrap-ops/...
  go test -covermode=atomic -coverprofile="$work/ops.cover" ./internal/ops/... ./cmd/sandtrap-ops/...
  go run ./cmd/check-ops-coverage -profile "$work/ops.cover"
  fixture_tests
}

job_catalog() {
  need go
  go test ./internal/catalog/...
  fixture_tests
  if command -v python3 >/dev/null; then
    python3 -c 'import json; json.load(open("fixtures/http-api/catalog.json")); print("http-api catalog.json OK")'
    python3 -c 'import json; json.load(open("fixtures/dependency-emulator/catalog.json")); print("dependency-emulator catalog.json OK")'
  else
    missing "python3 is not installed, so the catalog.json files were not parsed"
  fi
}

job_controller() {
  need go
  go test ./internal/controller/... \
    ./internal/kubernetes/... \
    ./internal/controllerclient/... \
    ./cmd/sandtrap/...
  go test -race ./internal/controller/... ./internal/kubernetes/...
}

job_postgres_integration() {
  need go
  need_docker ", so there is no disposable PostgreSQL"
  need_local_docker ", so there is no disposable PostgreSQL"

  # A role and database nothing else has: another server cannot accept this login by accident.
  local name password id address url instance ready=""
  name="sandtrap_$(random_hex 6)"
  password="$(random_hex 16)"
  POSTGRES_PASSWORD="$password" start_database \
    --label com.sandtrap.disposable-test=true \
    -e POSTGRES_USER="$name" -e POSTGRES_PASSWORD -e POSTGRES_DB="$name" \
    -p 127.0.0.1::5432 postgres:17
  id="$(cat "$database_id_file")"
  address="$(database_docker port "$id" 5432/tcp | head -n 1)"
  [[ "$address" =~ ^127\.0\.0\.1:[0-9]+$ ]] || die "expected a loopback port, docker reported '$address'"

  # Over TCP on purpose: the image's first-start server listens on its socket only, so this waits
  # for the server the tests will use.
  for _ in {1..120}; do
    if database_docker exec "$id" pg_isready -h 127.0.0.1 -U "$name" -d "$name" >/dev/null 2>&1; then
      ready=1
      break
    fi
    sleep 0.5
  done
  [ -n "$ready" ] || die "PostgreSQL did not become ready in 60 s"

  # pg_isready answered inside the container; the tests connect from here. Before they drop
  # anything, the server reached from here has to be the one read inside.
  instance="$(database_docker exec "$id" psql -U "$name" -d "$name" -Atc 'SELECT system_identifier FROM pg_control_system()')"
  [[ "$instance" =~ ^[0-9]+$ ]] || die "could not read the new database's instance identifier"
  url="postgres://$name:$password@$address/$name?sslmode=disable"
  SANDTRAP_TEST_POSTGRES="$url" SANDTRAP_TEST_POSTGRES_INSTANCE="$instance" \
    go run ./internal/ciconfig/dbidentity || die "not connected to the new container; no test was run"

  SANDTRAP_TEST_POSTGRES="$url" PGUSER="$name" PGPASSWORD="$password" PGDATABASE="$name" \
    go test -p 1 ./internal/migration/ ./internal/metadata/ -run 'Integration|PostgresIntegration'
  remove_database || die "the tests passed, but the database container could not be removed"
}

job_log_gateway() {
  need go
  need_docker ""
  SANDTRAP_LOGGATEWAY_DOCKER=1 go test ./internal/loggateway -run Docker -v -count=1
}

# pipeline.yml, `build-image`: build only, nothing is pushed or left behind as a tag.
job_image() {
  need_docker ""
  docker buildx version >/dev/null 2>&1 || skip "docker buildx is not installed"
  docker buildx build --build-arg "VERSION=$(git rev-parse HEAD 2>/dev/null || echo dev)" \
    --output type=cacheonly --file Dockerfile .
}

need_node() {
  command -v node >/dev/null && command -v npm >/dev/null || skip "node and npm are not installed"
  case "$(node --version)" in
    v24.*) ;;
    *) echo "test-local.sh: warning: CI uses Node 24, this is $(node --version)" >&2 ;;
  esac
}

# web-ci.yml.
job_web() {
  need_node
  cd web
  npm ci
  npm run lint
  npm run build
  npm test
}

# web.yml. CI also installs Chromium's system libraries (--with-deps), which needs root.
job_e2e() {
  need_node
  need go   # run.sh builds the mock API
  need curl # and waits for it
  (cd web && npm ci)
  cd web/e2e
  npm ci
  npx playwright install chromium || echo "test-local.sh: warning: could not install Chromium" >&2
  node -e "require('@playwright/test').chromium.launch().then(b => b.close())" ||
    skip "Chromium cannot start here (web/README.md, Test)"
  "$repo/web/e2e/run.sh" "${E2E_PORT:-3000}" "${E2E_MOCK_PORT:-8090}"
}

passed=()
partial=()
failed=""
remaining=()
for current in "${selected[@]}"; do
  if [ -n "$failed" ]; then
    remaining+=("$current")
    continue
  fi
  echo "==> $current"
  rm -f "$work/skipped" "$work/partial"
  # Not in an `if` or `||`: bash ignores `set -e` inside those.
  set +e
  (
    set -e
    cd "$repo"
    "job_${current//-/_}"
  )
  status=$?
  set -e
  if [ "$status" -ne 0 ]; then
    failed="$current"
  elif [ -e "$work/partial" ]; then
    partial+=("$current")
  elif [ ! -e "$work/skipped" ]; then
    passed+=("$current")
  fi
done

leftover=""
remove_database || leftover="$(cat "$database_id_file")"

echo
echo "== summary =="
for name in ${passed[@]+"${passed[@]}"}; do echo "PASS     $name"; done
for name in ${partial[@]+"${partial[@]}"}; do echo "PARTIAL  $name: what ran passed; see NOT RUN below"; done
[ -z "$failed" ] || echo "FAIL     $failed"
for name in ${remaining[@]+"${remaining[@]}"}; do echo "NOT RUN  $name: stopped after the failure"; done
[ -z "$leftover" ] || echo "FAIL     cleanup: $(leftover_advice "$leftover")"
sed 's/^/NOT RUN  /' "$not_run"
echo "HOSTED ONLY  pipeline security scans (Trivy secrets, Checkov IaC), image SBOM and provenance"

[ -z "$failed$leftover" ] || exit 1
[ ! -s "$not_run" ] || exit 3
