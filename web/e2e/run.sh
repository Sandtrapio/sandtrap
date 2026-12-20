#!/usr/bin/env bash
# Builds the status page and the mock API, serves the page with `vite preview`
# (with the production CSP headers) against the mock, runs the Playwright suite,
# and stops both processes on exit. This is what CI runs.
#
#   web/e2e/run.sh [port] [mock_port]     defaults: 3000 8090
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
web="$(cd "$here/.." && pwd)"
repo="$(cd "$web/.." && pwd)"
port="${1:-3000}"
mock_port="${2:-8090}"

# Refuse to run when a port is taken: otherwise the suite would test someone else's process.
port_busy() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }
if [ "$port" = "$mock_port" ]; then
  echo "run.sh: the page port and the mock port are both $port; pass two different ports" >&2
  exit 1
fi
for p in "$port" "$mock_port"; do
  if port_busy "$p"; then
    echo "run.sh: port $p is already in use. Stop whatever listens on it (a dev mock on 8090, for example) or pass other ports: run.sh [port] [mock_port]" >&2
    exit 1
  fi
done

work="$(mktemp -d)"
mock_pid=""
preview_pid=""
cleanup() {
  # Stop by PID only. The processes are started below and their PIDs are kept.
  [ -n "$preview_pid" ] && kill "$preview_pid" 2>/dev/null || true
  [ -n "$mock_pid" ] && kill "$mock_pid" 2>/dev/null || true
  [ -n "$preview_pid" ] && wait "$preview_pid" 2>/dev/null || true
  [ -n "$mock_pid" ] && wait "$mock_pid" 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

wait_for() { # url, label
  for _ in $(seq 1 100); do
    curl -sf -o /dev/null "$1" && return 0
    sleep 0.2
  done
  echo "timed out waiting for $2 at $1" >&2
  return 1
}

[ -d "$web/node_modules" ] || (cd "$web" && npm ci)
[ -d "$here/node_modules" ] || (cd "$here" && npm ci)

# The mock: the same fixture data the portal will serve.
(cd "$repo" && go build -o "$work/mockapi" ./web/e2e/mockapi)
"$work/mockapi" -addr "127.0.0.1:$mock_port" >"$work/mock.log" 2>&1 &
mock_pid=$!
wait_for "http://127.0.0.1:$mock_port/healthz" "mock API"
kill -0 "$mock_pid" 2>/dev/null || { echo "run.sh: the mock API (pid $mock_pid) exited; see $work/mock.log" >&2; cat "$work/mock.log" >&2; exit 1; }

# The app, built with a 2 s request timeout so the timeout scenario is quick.
(cd "$web" && VITE_STATUS_TIMEOUT_MS=2000 npm run build)

# Start vite directly (not through npx) so the PID we kill is the server itself.
(cd "$web" && STATUS_API_URL="http://127.0.0.1:$mock_port" \
  exec node node_modules/vite/bin/vite.js preview --host 127.0.0.1 --port "$port" --strictPort) \
  >"$work/preview.log" 2>&1 &
preview_pid=$!
wait_for "http://127.0.0.1:$port/" "vite preview"
kill -0 "$preview_pid" 2>/dev/null || { echo "run.sh: vite preview (pid $preview_pid) exited; see $work/preview.log" >&2; cat "$work/preview.log" >&2; exit 1; }

cd "$here"
APP_URL="http://127.0.0.1:$port" MOCK_URL="http://127.0.0.1:$mock_port" npx playwright test
