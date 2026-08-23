#!/usr/bin/env bash
# Hide Docker Desktop's malformed /Docker/host mount from kubelet on WSL.
#
# Docker Desktop WSL integration mounts Windows resources at /Docker/host.
# The /proc/mounts options field includes an unescaped space:
#   path=C:\Program Files\Docker\Docker\resources
# kubelet mount-utils splits on whitespace and requires exactly 6 fields, so
# ContainerManager aborts with:
#   system validation failed - wrong number of fields (expected 6, got 7)
#
# This installs a k3s systemd drop-in that lazy-unmounts /Docker/host before
# each start (no-op when absent). The docker CLI via the Docker Desktop socket
# continues to work; only the 9p resources share is removed for kubelet.
set -euo pipefail

if [[ "${EUID}" -ne 0 ]]; then
  echo "Run as root: sudo $0" >&2
  exit 1
fi

drop_in_dir=/etc/systemd/system/k3s.service.d
drop_in="${drop_in_dir}/hide-docker-desktop-mount.conf"

if ! systemctl cat k3s >/dev/null 2>&1; then
  echo "k3s.service is not installed; nothing to patch." >&2
  exit 1
fi

mkdir -p "${drop_in_dir}"
cat >"${drop_in}" <<'EOF'
[Service]
# Docker Desktop WSL integration publishes /Docker/host with mount options
# containing an unescaped space (path=C:\Program Files\...). kubelet's
# mount-utils parser requires exactly 6 whitespace-separated /proc/mounts
# fields and aborts with:
#   system validation failed - wrong number of fields (expected 6, got 7)
# Lazy-unmount before start so that line is gone when kubelet validates mounts.
# Failure is ignored when the mount is absent (dedicated hosts, or already cleared).
ExecStartPre=-/bin/umount -l /Docker/host
EOF

# Clear the bad mount now so the next start is not racing a crash loop.
if findmnt /Docker/host >/dev/null 2>&1; then
  umount -l /Docker/host || true
fi

systemctl daemon-reload
systemctl restart k3s

echo "Installed ${drop_in} and restarted k3s."
echo "Verify: systemctl is-active k3s && KUBECONFIG=/etc/rancher/k3s/k3s.yaml kubectl get nodes"
