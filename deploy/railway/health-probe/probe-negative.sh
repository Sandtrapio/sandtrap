#!/bin/sh
# Negative checks for the Sandtrap health gateway (SB-143), run from Railway.
# Prints PASS/FAIL per check. Exit codes:
#   0  all checks passed
#   1  at least one check had an unexpected result
#   2  usage or configuration error
#   3  INCONCLUSIVE: the proxy or gateway was unreachable, so nothing was tested
# HTTP negatives must also carry "X-Sandtrap-Health-Gateway: rejected", so a
# 404/405 can only have come from the gateway itself.
# The TCP port checks are corroborating only. The operator proxy forwards all
# ports to a gateway that serves only 8080, so they fail even if the grant is
# widened. The deny evidence for ports is the tailnet policy tests.
# Sends a spoofed X-Sandtrap-Actor-ID on purpose (a fixed non-secret test value).
set -eu

URL="${SANDTRAP_HEALTH_URL:-}"
PROXY="${PROBE_SOCKS5:-localhost:1055}"
TIMEOUT="${PROBE_TIMEOUT:-10}"
DENY_PORTS="${PROBE_DENY_PORTS:-8081 443 6443}"

if [ -z "$URL" ]; then
  echo "probe-negative: SANDTRAP_HEALTH_URL is not set" >&2
  exit 2
fi

# base = scheme://host[:port] from the health URL (userinfo, path, query dropped).
base="$(printf '%s' "$URL" | sed -e 's#//[^/@]*@#//#' -e 's#^\(https\{0,1\}://[^/?#]*\).*#\1#')"
scheme="${base%%://*}"
hostport="${base#*://}"
case "$hostport" in
  \[*) host="${hostport%%]*}]" ;;   # bracketed IPv6, keep the brackets
  *) host="${hostport%%:*}" ;;
esac

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM

ts="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
echo "ts=$ts deployment=${RAILWAY_DEPLOYMENT_ID:-unknown} service=${RAILWAY_SERVICE_NAME:-unknown} gateway=$base"

# req METHOD PATH [curl args...] -> prints HTTP status (000 on connect failure);
# response headers are left in $tmp/hdr.
req() {
  m="$1"; p="$2"; shift 2
  : > "$tmp/hdr"
  curl -sS -o /dev/null -D "$tmp/hdr" -w '%{http_code}' \
    --socks5-hostname "$PROXY" \
    --connect-timeout "$TIMEOUT" --max-time "$TIMEOUT" \
    -X "$m" "$@" "$base$p" 2>/dev/null || true
}

has_rejected() {
  tr -d '\r' < "$tmp/hdr" | grep -iq '^x-sandtrap-health-gateway: *rejected$'
}

# Reachability pre-check: the positive path must work, or nothing below means anything.
pre="$(req GET /healthz)"
if [ "$pre" != "200" ]; then
  echo "INCONCLUSIVE reachability GET /healthz want=200 got=$pre"
  echo "result=INCONCLUSIVE"
  exit 3
fi
echo "PASS reachability GET /healthz status=200"

fail=0

# expect LABEL WANT_STATUS METHOD PATH [curl args...]
expect() {
  label="$1"; want="$2"; shift 2
  got="$(req "$@")"
  if [ "$got" = "$want" ] && has_rejected; then
    echo "PASS $label want=$want got=$got header=rejected"
  elif [ "$got" = "$want" ]; then
    echo "FAIL $label want=$want got=$got header=missing"
    fail=1
  else
    echo "FAIL $label want=$want got=$got"
    fail=1
  fi
}

expect "GET /readyz" 404 GET /readyz
expect "GET /metrics" 404 GET /metrics
expect "GET /api/v1/sandboxes with spoofed actor header" 404 GET /api/v1/sandboxes \
  -H "X-Sandtrap-Actor-ID: spoofed-negative-test"
expect "POST /healthz" 405 POST /healthz
expect "POST /api/v1/sandboxes" 404 POST /api/v1/sandboxes \
  -H "X-Sandtrap-Actor-ID: spoofed-negative-test" -d '{}'

# Corroborating only. Any HTTP status means a connection was made.
for port in $DENY_PORTS; do
  got="$(curl -sS -o /dev/null -w '%{http_code}' \
    --socks5-hostname "$PROXY" \
    --connect-timeout 5 --max-time 5 \
    "$scheme://$host:$port/" 2>/dev/null || true)"
  if [ "$got" = "000" ] || [ -z "$got" ]; then
    echo "PASS tcp $host:$port not reachable (corroborating only)"
  else
    echo "FAIL tcp $host:$port reachable status=$got"
    fail=1
  fi
done

if [ "$fail" -eq 0 ]; then echo "result=PASS"; else echo "result=FAIL"; fi
exit "$fail"
