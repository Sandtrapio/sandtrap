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
echo "K3s installed. Users in the k3s group can read /etc/rancher/k3s/k3s.yaml."
