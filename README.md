# Sandtrap Platform Foundation

This repository contains the first implementation slice of the Sandbox Platform PRD and ADR 0001.

The target is a dedicated Ubuntu 24.04 host running a single K3s node. It is intentionally non-HA and uses local persistent storage backed up by the host's established backup process.

## Layout

- `cmd/sandtrap`: CLI entry point.
- `internal`: lifecycle, telemetry-scoping, and identity rules with unit tests.
- `migrations`: PostgreSQL system-of-record schema.
- `infra`: OpenTofu and Helm deployment definitions.
- `deploy`: Kubernetes templates and OpenTelemetry Collector configuration.
- `scripts`: host preflight and K3s bootstrap scripts for Ubuntu.

## Development checks

```powershell
go test ./...
go run ./cmd/sandtrap --help
```

## Command reference

### `sandtrap platform status`

Reports controller, Kubernetes, PostgreSQL migration, platform workload, and observability-backend health. It prints a table by default and exits nonzero when the platform is degraded or unhealthy.

The command connects to `http://127.0.0.1:8080` by default. On the K3s host, keep this port-forward running in a separate terminal:

```bash
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
```

Then run:

```bash
go run ./cmd/sandtrap platform status
go run ./cmd/sandtrap platform status --output json
```

Use `--controller-url <url>` or `SANDTRAP_CONTROLLER_URL` when the maintainer-only controller endpoint is available at a different address. Supported output formats are `table` and `json`.

Infrastructure is applied from the dedicated Linux host after K3s bootstrap. See `infra/README.md` for the required sequence. Do not run it against a production cluster.

For host setup, service operations, backups, and direct maintainer telemetry access, read `docs/Docs/Maintainer Runbook — Control Plane and Telemetry.md`.

Before running any setup steps, install OpenTofu, Helm, and Docker inside the target Ubuntu environment with `docs/Docs/Ubuntu Host Toolchain Installation Guide.md`.

The phased implementation sequence, including the dedicated database workstream and mock-fixture strategy, is in `docs/Docs/Sandbox Platform — Implementation Roadmap.md`.

On the target host, `scripts/bootstrap-control-plane.sh --backup-confirmed` automates the runbook's deployment sequence after OpenTofu, Helm, Docker, and host backup coverage are available.

The controller package defines and tests the reconciliation boundary. Wiring its PostgreSQL and Kubernetes adapters requires the target host's in-cluster credentials and is deliberately not executed from this workstation.
