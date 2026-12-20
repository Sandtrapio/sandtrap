# Ubuntu Host Toolchain Installation Guide

Install these tools **inside the Ubuntu environment that will run** `go run ./cmd/sandtrap-ops bootstrap`. Installing `tofu`, Helm, or Docker on Windows does not make them available to the Ubuntu shell.

This is an installation guide only. After all verification commands pass, continue with [Maintainer Runbook — Control Plane and Telemetry](Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md).

## 1. Open an administrative Ubuntu shell

The bootstrap needs privileges to install K3s and import an image into its runtime. If your Ubuntu user does not have `sudo`, open Ubuntu as root from Windows PowerShell:

```powershell
wsl.exe -d Ubuntu -u root
```

All commands below assume that root shell. On a dedicated Ubuntu host, run the same commands as a user with `sudo` and prefix privileged commands with `sudo`.

## 2. Install base packages

```bash
apt-get update
apt-get install -y ca-certificates curl git gnupg lsb-release postgresql-client
```

## 3. Install Go

The repository's `go.mod` requires the standard Go 1.27.4 toolchain or newer. Ubuntu's `gccgo` command is not a compatible substitute and may report an older language version even when the host GCC package is current.

Follow the [official Go Linux installation instructions](https://go.dev/doc/install), ensure `/usr/local/go/bin` precedes distribution-provided Go commands in `PATH`, start a new shell, and verify:

```bash
command -v go
go version
go env GOROOT
```

Require `go version` to report Go 1.27.4 or newer and not `gccgo` before running repository tests.

## 4. Install OpenTofu

OpenTofu applies the repository's infrastructure configuration and Helm releases. Download the official installer, inspect it, then install the Debian package:

```bash
curl --proto '=https' --tlsv1.2 -fsSL \
  https://get.opentofu.org/install-opentofu.sh \
  -o /tmp/install-opentofu.sh

less /tmp/install-opentofu.sh
chmod +x /tmp/install-opentofu.sh
/tmp/install-opentofu.sh --install-method deb
rm /tmp/install-opentofu.sh

tofu version
```

The repository requires OpenTofu 1.8 or newer. Follow the [official OpenTofu Debian/Ubuntu instructions](https://opentofu.org/docs/v1.7/intro/install/deb/) if your environment requires repository configuration to be reviewed manually.

## 5. Install Helm

Helm is used to inspect the chart releases managed by OpenTofu. Use Helm's official install script only after inspecting it:

```bash
curl -fsSL -o /tmp/get_helm.sh \
  https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-4

less /tmp/get_helm.sh
chmod 700 /tmp/get_helm.sh
/tmp/get_helm.sh
rm /tmp/get_helm.sh

helm version
```

For an Apt-based installation instead, use the current commands in the [official Helm installation guide](https://helm.sh/docs/intro/install/).

## 6. Install or expose Docker

The bootstrap builds `sandtrap-controller:0.1.0` locally, then imports it into K3s. It requires the Linux `docker` command and a running daemon.

### WSL development environment: Docker Desktop integration

If Docker Desktop is installed on Windows, enable **Settings → Resources → WSL Integration → Ubuntu**. Restart the Ubuntu shell, then verify:

```bash
docker version
docker run --rm hello-world
```

This is the simplest Docker path for validating the bootstrap in WSL.

**WSL + Docker Desktop + K3s caveat:** enabling WSL integration mounts `/Docker/host` with an unescaped space in `/proc/mounts` (`path=C:\Program Files\Docker\Docker\resources`). Kubelet’s mount parser expects exactly six fields per line and fails ContainerManager with `wrong number of fields (expected 6, got 7)`. `sandtrap-ops host install-k3s` installs a systemd drop-in that lazy-unmounts `/Docker/host` before each K3s start. On an already-installed cluster, run:

```bash
sudo go run ./cmd/sandtrap-ops host ensure-wsl-docker-mount
```

The Docker CLI over the Desktop socket keeps working; only the malformed 9p resources share is removed from the mount table K3s sees.

### Dedicated Ubuntu host: Docker Engine

On the actual dedicated Ubuntu host, install Docker Engine from Docker's official Apt repository:

```bash
apt-get update
apt-get install -y ca-certificates curl
install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc

cat > /etc/apt/sources.list.d/docker.sources <<EOF
Types: deb
URIs: https://download.docker.com/linux/ubuntu
Suites: $(. /etc/os-release && echo "${UBUNTU_CODENAME:-$VERSION_CODENAME}")
Components: stable
Architectures: $(dpkg --print-architecture)
Signed-By: /etc/apt/keyrings/docker.asc
EOF

apt-get update
apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
docker run --rm hello-world
```

For a non-root Ubuntu maintainer, add the user to the `docker` group and start a new login session:

```bash
usermod -aG docker <ubuntu-user>
```

Follow Docker's [official Ubuntu installation guide](https://docs.docker.com/engine/install/ubuntu/) for firewall considerations and version pinning.

## 7. Verify the toolchain

From the Sandtrap repository, run:

```bash
# Set this to the clone used by the current Linux or WSL environment.
SANDTRAP_REPO=/path/to/sandtrap
cd "$SANDTRAP_REPO"
command -v curl git go tofu helm docker
go version
tofu version
helm version
docker version
go test ./internal/ops/... ./cmd/sandtrap-ops/...
go run ./cmd/sandtrap-ops --help
```

Then continue with:

```bash
go run ./cmd/sandtrap-ops bootstrap --backup-confirmed
```

### WSL-native checkout

Keep the development checkout on the WSL filesystem, for example `~/projects/sandtrap` (or another path under `$HOME`). Do not use `/mnt/c/...` as the active workspace for Bash, Go, OpenTofu, Helm, Docker, or Kubernetes commands. Windows editors may open the tree through `\\wsl$\<Distro>\home\<user>\projects\sandtrap`, but Linux tools must run inside WSL against that native path.

The committed `.gitattributes` and `.editorconfig` files require LF for repository text. Configure the WSL clone once:

```bash
git config --local core.autocrlf false
git config --local core.eol lf
```

Use the normal non-root WSL user for Linux-targeted commands. Prefer native Linux `core.filemode` behavior on the WSL clone rather than the shared-DrvFS `core.filemode=false` workaround.

## Notes for the actual platform host

- WSL is useful for validating `sandtrap-ops` and Go tests. The production-like Sandbox Platform target remains a dedicated Ubuntu 24.04 host, not a laptop WSL instance.
- K3s provides `kubectl` after its installation. Do not install a separate client unless you need one before K3s is present.
- The deployment downloads Helm charts and container images. An air-gapped/private-registry deployment requires a separate image and chart mirroring plan.
