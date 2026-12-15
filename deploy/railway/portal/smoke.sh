#!/usr/bin/env bash
# Smoke test for the portal behind its shared secret (SB-59).
#
#   read -rs PORTAL_SHARED_SECRET; export PORTAL_SHARED_SECRET     # typed at a hidden prompt
#   deploy/railway/portal/smoke.sh <base-url>
#   deploy/railway/portal/smoke.sh --gate-only <base-url>          # no secret needed
#
# Denied (no credential, then a wrong one): /, /api/status, a deep path, /healthz/ and an
# /assets/ path each answer 401 with a Basic challenge, the portal's generic denial body, and
# no X-Sandtrap-Mock header. /healthz alone is open and says only "ok".
# Full mode adds the right credential (any username): / is the "Platform status" page with at
# least one script; every /assets/ file it references loads with the right content type (a script
# is non-empty JavaScript, not the HTML page; a stylesheet is CSS), and is denied both without a
# credential and with a wrong one;
# /api/status is the mock fixture report (status healthy, the four named checks, all healthy,
# controller_version mock) with X-Sandtrap-Mock: 1. --gate-only skips those, so an agent that
# does not hold the secret can still prove the gate is closed.
#
# Output is fixed text, three-digit HTTP status codes, asset numbers and the base URL only.
# Nothing derived from a response (a header, a body, a path the page names) is ever printed, and
# stderr is discarded after the arguments are checked, so a misbehaving server that reflects the
# Authorization header cannot get it into the output. The secret goes to curl in a temporary
# 0600 header file, never on a command line. Exit 0 only if every check passed.
set -uo pipefail
set +x # an inherited xtrace would print the secret

gate_only=0
if [ "${1:-}" = "--gate-only" ]; then gate_only=1; shift; fi
base="${1:-}"
if [ -z "$base" ] || [ "$#" -ne 1 ]; then
  echo "usage: (export PORTAL_SHARED_SECRET first) $0 [--gate-only] <base-url>" >&2
  exit 2
fi
base="${base%/}"
case "$base" in
  http://*|https://*) ;;
  *) echo "smoke: the base URL must start with http:// or https://" >&2; exit 2 ;;
esac
case "$base" in
  *@*) echo "smoke: the base URL must not contain credentials" >&2; exit 2 ;;
esac
if [ "$gate_only" = 0 ]; then
  if [ -z "${PORTAL_SHARED_SECRET:-}" ]; then
    echo "smoke: PORTAL_SHARED_SECRET is not set in the environment (use --gate-only to skip the credentialed checks)" >&2
    exit 2
  fi
  if ! command -v python3 >/dev/null 2>&1; then
    echo "smoke: python3 is required to check the fixture report (use --gate-only to skip)" >&2
    exit 2
  fi
fi

exec 2>/dev/null # from here on nothing but the lines below may reach the output
umask 077
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
fails=0
pass() { echo "PASS  $1"; }
fail() { echo "FAIL  $1"; fails=$((fails + 1)); }

# fetch <name> <path> [good|bad|none]: writes $work/<name>.{code,hdr,body}
fetch() {
  local name="$1" path="$2" cred="${3:-none}" args=()
  case "$cred" in
    good) # a header file, so the secret is never in a process listing
      printf 'Authorization: Basic %s\n' "$(printf '%s' "smoke:${PORTAL_SHARED_SECRET}" | base64 -w0)" >"$work/auth"
      args=(-H "@$work/auth") ;;
    bad)
      printf 'Authorization: Basic %s\n' "$(printf '%s' "smoke:not-the-secret" | base64 -w0)" >"$work/auth"
      args=(-H "@$work/auth") ;;
  esac
  curl -sS --max-time 20 -o "$work/$name.body" -D "$work/$name.hdr" -w '%{http_code}' ${args[@]+"${args[@]}"} "$base$path" >"$work/$name.code" 2>/dev/null \
    || echo 000 >"$work/$name.code"
  rm -f "$work/auth"
}
code() { # a three-digit status or 000; never anything else a server could choose
  local c; c="$(cat "$work/$1.code")"
  case "$c" in [0-9][0-9][0-9]) echo "$c" ;; *) echo 000 ;; esac
}
hdr() { grep -i "^$2:" "$work/$1.hdr" | head -1 | tr -d '\r'; } # for tests only; never echoed
# The portal's own denial: 401, a Basic challenge, the generic body, nothing from the mock.
denied() {
  [ "$(code "$1")" = 401 ] || return 1
  hdr "$1" www-authenticate | grep -qiE '^www-authenticate:[[:space:]]*basic([[:space:]]|$)' || return 1
  [ "$(tr -d '\r\n' <"$work/$1.body")" = "authentication required" ] || return 1
  [ -z "$(hdr "$1" x-sandtrap-mock)" ]
}

expect_denied() { # label path cred
  local n="d$((++seq))"
  fetch "$n" "$2" "$3"
  if denied "$n"; then pass "$1: GET $2 denied (401, Basic challenge, generic body)"; else fail "$1: GET $2 was not the portal's denial (HTTP $(code "$n"))"; fi
}
seq=0

fetch health /healthz
if [ "$(code health)" = 200 ] && [ "$(tr -d '\r\n' <"$work/health.body")" = ok ]; then pass "/healthz is open and says only ok"; else fail "/healthz: HTTP $(code health)"; fi

sentinel="/assets/smoke-sentinel-$$.js"
for cred in none bad; do
  label="no credential"; [ "$cred" = bad ] && label="wrong credential"
  for path in / /api/status /some/deep/path /healthz/ "$sentinel"; do
    expect_denied "$label" "$path" "$cred"
  done
done

if [ "$gate_only" = 0 ]; then
  fetch page / good
  if [ "$(code page)" = 200 ] && grep -q '<title>Platform status</title>' "$work/page.body"; then
    pass "right credential, GET /: the Platform status page"
  else
    fail "right credential, GET /: not the Platform status page (HTTP $(code page))"
  fi
  # Script entry points and stylesheets the page names. Paths are used only as request targets,
  # never printed: assets are reported by number.
  scripts="$(grep -oE '<script[^>]*src="/assets/[^"]+"' "$work/page.body" | grep -oE 'src="[^"]+"' | sed -E 's/^src="//; s/"$//' | sort -u)"
  styles="$(grep -oE '<link[^>]*href="/assets/[^"]+"' "$work/page.body" | grep -oE 'href="[^"]+"' | sed -E 's/^href="//; s/"$//' | sort -u)"
  if [ -z "$scripts" ]; then fail "the page references no script under /assets/"; fi
  n=0
  for kind in script style; do
    if [ "$kind" = script ]; then list="$scripts"; else list="$styles"; fi
    for a in $list; do
      n=$((n + 1))
      label="$kind asset $n"
      case "$a" in *[!A-Za-z0-9._/-]*|*..*) fail "$label: the path the page names is not a plain /assets/ path"; continue ;; esac
      fetch asset "$a" good
      ctype="$(hdr asset content-type | tr 'A-Z' 'a-z')"
      first="$(head -c 200 "$work/asset.body" | tr -d ' \t\r\n' | head -c 1)"
      ok=1
      [ "$(code asset)" = 200 ] || ok=0
      [ -s "$work/asset.body" ] || ok=0
      [ "$first" != "<" ] || ok=0 # the HTML shell, not an asset
      if hdr asset cache-control | grep -qi 'public'; then ok=0; fi
      if [ "$kind" = script ]; then
        case "$ctype" in *javascript*|*ecmascript*) ;; *) ok=0 ;; esac
      else
        case "$ctype" in *text/css*) ;; *) ok=0 ;; esac
      fi
      if [ "$ok" = 1 ]; then pass "right credential, $label: loads with the right content type, not HTML, not marked public"; else fail "right credential, $label: not a valid asset (HTTP $(code asset))"; fi
      for cred in none bad; do
        fetch asset "$a" "$cred"
        if denied asset; then pass "$label denied with $([ "$cred" = none ] && echo no || echo a wrong) credential"; else fail "$label was not denied with $([ "$cred" = none ] && echo no || echo a wrong) credential (HTTP $(code asset))"; fi
      done
    done
  done
  fetch api /api/status good
  if [ "$(code api)" != 200 ]; then
    fail "right credential, GET /api/status: HTTP $(code api)"
  elif [ "$(hdr api x-sandtrap-mock)" != "X-Sandtrap-Mock: 1" ]; then
    fail "right credential, GET /api/status: the mock header is missing or not 1"
  elif python3 -I - "$work/api.body" <<'PY'
import json, sys
try:
    r = json.load(open(sys.argv[1]))
    checks = r["checks"]
    ok = (r["status"] == "healthy" and r["controller_version"] == "mock" and isinstance(r["checked_at"], str)
          and isinstance(checks, list)
          and sorted(c["name"] for c in checks) == ["backend.loki", "kubernetes", "migrations", "postgres"]
          and all(c["status"] == "healthy" for c in checks))
except Exception:
    ok = False
sys.exit(0 if ok else 1)
PY
  then
    pass "right credential, GET /api/status: the healthy mock fixture, marked X-Sandtrap-Mock: 1"
  else
    fail "right credential, GET /api/status: the body is not the expected fixture report"
  fi
else
  echo "SKIP  right-credential checks (--gate-only)"
fi

if [ "$fails" -eq 0 ]; then echo "result=PASS base=$base"; exit 0; fi
echo "result=FAIL failures=$fails base=$base"
exit 1
