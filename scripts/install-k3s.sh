#!/usr/bin/env bash
set -euo pipefail

"$(dirname "$0")/preflight.sh"

groupadd --force --system k3s
operator="${SUDO_USER:-}"
if [[ -z "$operator" && "${EUID}" -ne 0 ]]; then
  operator=$(id -un)
fi
if [[ -n "$operator" ]]; then
  usermod -aG k3s "$operator"
fi

curl -sfL https://get.k3s.io | INSTALL_K3S_EXEC="server --write-kubeconfig-mode 640 --write-kubeconfig-group k3s --disable traefik" sh -

# Docker Desktop's WSL /Docker/host 9p mount breaks kubelet mount parsing when
# path=C:\Program Files\... contains an unescaped space. Patch before first
# successful Ready if that mount (or any 7-field /proc/mounts line) is present.
if findmnt /Docker/host >/dev/null 2>&1 || awk 'NF != 6 { found=1 } END { exit !found }' /proc/mounts; then
  "$(dirname "$0")/ensure-k3s-wsl-docker-mount-compat.sh"
fi

echo "K3s installed. Users in the k3s group can read /etc/rancher/k3s/k3s.yaml."
