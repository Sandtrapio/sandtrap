#!/usr/bin/env bash
set -euo pipefail

required_cpu=4
# /proc/meminfo reports RAM available to Linux, not the DIMMs' nominal
# capacity. Allow up to 1 GiB for firmware, kernel, and device reservations
# when validating a host with 16 GiB physically installed.
required_mem_gib=16
reserved_mem_allowance_kib=$((1 * 1024 * 1024))
required_mem_kib=$((required_mem_gib * 1024 * 1024 - reserved_mem_allowance_kib))
required_disk_kib=$((250 * 1024 * 1024))
data_path="${SANDTRAP_DATA_PATH:-/var/lib/rancher/k3s/storage}"

[[ -f /etc/os-release ]] || { echo "Unsupported host: /etc/os-release missing" >&2; exit 1; }
. /etc/os-release
[[ "$ID" == "ubuntu" && "$VERSION_ID" == "24.04" ]] || { echo "Ubuntu 24.04 is required" >&2; exit 1; }

cpu=$(nproc)
mem=$(awk '/MemTotal/ {print $2}' /proc/meminfo)
mkdir -p "$data_path"
disk=$(df -Pk "$data_path" | awk 'NR == 2 {print $4}')

(( cpu >= required_cpu )) || { echo "Need ${required_cpu} vCPU; found ${cpu}" >&2; exit 1; }
mem_gib=$(awk -v kib="$mem" 'BEGIN { printf "%.1f", kib / 1024 / 1024 }')
(( mem >= required_mem_kib )) || { echo "Need ${required_mem_gib} GiB installed RAM (at least 15.0 GiB usable); found ${mem_gib} GiB usable" >&2; exit 1; }
(( disk >= required_disk_kib )) || { echo "Need 250 GiB free at ${data_path}" >&2; exit 1; }
command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }
echo "Sandtrap host preflight passed: ${cpu} vCPU, ${mem_gib} GiB usable RAM, $((disk / 1024 / 1024)) GiB free."
