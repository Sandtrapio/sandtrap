#!/usr/bin/env bash
# Generate a random password suitable for Postgres and similar services.
# Usage: gen-password.sh [length] (default: 32)

set -euo pipefail

LENGTH="${1:-32}"

# Only letters, digits, '.', '_', '~', '-' — safe for DATABASE_URL embedding.
openssl rand -base64 48 | tr -dc 'A-Za-z0-9._~-' | head -c "$LENGTH"
echo
