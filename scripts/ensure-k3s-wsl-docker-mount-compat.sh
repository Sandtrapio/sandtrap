#!/usr/bin/env bash
set -euo pipefail
root_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root_dir"
exec go run ./cmd/sandtrap-ops host ensure-wsl-docker-mount "$@"
