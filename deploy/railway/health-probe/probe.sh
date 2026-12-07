#!/bin/sh
# Positive probe for the Sandtrap health gateway (SB-143).
# Run inside the Railway deployment. Exit 0 only if:
#   HTTP status is 200, body is exactly "ok", and response header
#   X-Sandtrap-Health-Gateway: forwarded is present.
# Sends no actor header. Prints one sanitized evidence line. Never prints secrets.
set -eu

URL="${SANDTRAP_HEALTH_URL:-}"
PROXY="${PROBE_SOCKS5:-localhost:1055}"
TIMEOUT="${PROBE_TIMEOUT:-10}"

if [ -z "$URL" ]; then
  echo "probe: SANDTRAP_HEALTH_URL is not set" >&2
  exit 2
fi

ts="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
# Strip userinfo and query before printing the destination.
dest="$(printf '%s' "$URL" | sed -e 's#//[^/@]*@#//#' -e 's#[?#].*$##')"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM

status="$(curl -sS -o "$tmp/body" -D "$tmp/hdr" -w '%{http_code}' \
  --socks5-hostname "$PROXY" \
  --connect-timeout "$TIMEOUT" --max-time "$TIMEOUT" \
  -X GET "$URL" 2>/dev/null)" || status="000"

body="$(cat "$tmp/body" 2>/dev/null || true)"
result="FAIL"
if [ "$status" = "200" ] && [ "$body" = "ok" ] \
  && tr -d '\r' < "$tmp/hdr" | grep -iq '^x-sandtrap-health-gateway: *forwarded$'; then
  result="PASS"
fi

echo "ts=$ts deployment=${RAILWAY_DEPLOYMENT_ID:-unknown} service=${RAILWAY_SERVICE_NAME:-unknown} dest=$dest status=$status result=$result"
[ "$result" = "PASS" ]
