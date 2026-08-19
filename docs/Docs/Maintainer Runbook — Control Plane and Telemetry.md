# Maintainer Runbook — Control Plane and Telemetry

This runbook operates the initial, single-node Sandbox Platform described in [ADR 0001](adr/0001-single-node-infrastructure-and-telemetry.md). It targets a dedicated Ubuntu 24.04 host with K3s, local persistent storage, and an existing host-level backup process. Install host prerequisites first using [Ubuntu Host Toolchain Installation Guide](Ubuntu%20Host%20Toolchain%20Installation%20Guide.md).

> The current Go control plane is a deployable shell with tested lifecycle and authorization contracts. Its PostgreSQL and Kubernetes adapters are **not wired yet**. The `sandtrap` CLI validates commands but does not yet create namespaces, reconcile expiry, or proxy backend telemetry queries. Use the direct, maintainer-only telemetry procedures below until those adapters are implemented.

## 1. Host and tool prerequisites

The host must have at least 4 vCPU, 16 GiB RAM, and 250 GiB available for K3s local-path storage below `/var/lib/rancher/k3s/storage`. Ensure the machine's existing backup system covers `/var/lib/rancher/k3s` before installing the platform.

Copy this repository to the host, then run:

```bash
cd /path/to/sandtrap
sudo scripts/preflight.sh
sudo scripts/install-k3s.sh
```

Run the commands as a non-root Ubuntu user with `sudo`, or as root. The bootstrap script supports both modes; a minimal Ubuntu image that has neither root access nor `sudo` cannot install K3s.

Install OpenTofu, Helm, Docker or Podman, and PostgreSQL client tools on the host. Add platform maintainers to the `k3s` group, then start a new shell so they can read `/etc/rancher/k3s/k3s.yaml`.

Verify the cluster:

```bash
kubectl get nodes
kubectl get storageclass
```

The default K3s `local-path` storage class is the v1 persistence mechanism. Do not use this deployment on a multi-node cluster; the ADR requires a new storage decision before that change.

## 2. Create required secrets and apply the infrastructure

### Automated bootstrap

After OpenTofu, Helm, Docker, and K3s host access are available, run the bootstrap script from the repository root. It performs the namespace bootstrap, secret creation, OpenTofu apply, migration, local controller-image import, and controller deployment in order.

```bash
export SANDTRAP_POSTGRES_PASSWORD='a-24-character-or-longer-URL-safe-password'
scripts/bootstrap-control-plane.sh --backup-confirmed
unset SANDTRAP_POSTGRES_PASSWORD
```

The script requires a host backup covering `/var/lib/rancher/k3s` and refuses to run without `--backup-confirmed`. It prompts before making changes; add `--yes` only for a reviewed, non-interactive run. Use `--skip-controller` when preparing only the database and observability foundation. It reuses an existing PostgreSQL secret and records applied schema migrations, so normal reruns are idempotent.

### Manual equivalent

Create the PostgreSQL administrator secret locally on the cluster. Do not commit its value, a generated `*.tfvars` file, or a database URL.

```bash
kubectl create namespace sandtrap-system --dry-run=client -o yaml | kubectl apply -f -
kubectl -n sandtrap-system create secret generic sandtrap-postgresql-auth \
  --from-literal=postgres-password='REPLACE_WITH_A_LONG_UNIQUE_PASSWORD' \
  --dry-run=client -o yaml | kubectl apply -f -
```

Initialize and review OpenTofu from the `infra` directory:

```bash
cd infra
tofu init
tofu fmt -check
tofu validate
tofu plan
tofu apply
```

Wait for the platform services to become ready:

```bash
kubectl -n sandtrap-system get pods --watch
kubectl -n sandtrap-system get pvc
kubectl -n sandtrap-system get svc
```

The expected releases are `postgresql`, `loki`, `tempo`, `prometheus`, and `otel-collector`. If a chart version or generated Service name differs, use `kubectl -n sandtrap-system get svc` as the source of truth rather than guessing endpoint names.

## 3. Initialize platform metadata

Apply the checked-in schema only after PostgreSQL is healthy:

```bash
cd /path/to/sandtrap
kubectl -n sandtrap-system exec -i statefulset/postgresql -- \
  psql -U postgres -d postgres < migrations/0001_platform_metadata.sql
```

Confirm the core tables exist:

```bash
kubectl -n sandtrap-system exec statefulset/postgresql -- \
  psql -U postgres -d postgres -c '\\dt'
```

Migrations are append-only. Before adding a future migration, take a host backup and test the migration on a disposable copy of the host or database volume.

## 4. Build and start the control-plane shell

The controller image is deliberately local. Build it on the host and import it into the K3s container runtime:

```bash
cd /path/to/sandtrap
docker build -t sandtrap-controller:0.1.0 .
docker save sandtrap-controller:0.1.0 | sudo k3s ctr images import -
kubectl apply -k deploy/controller
kubectl -n sandtrap-system rollout status deployment/sandtrap-controller
```

Check its liveness and dependency-aware platform status:

```bash
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
curl http://127.0.0.1:8080/healthz
go run ./cmd/sandtrap platform status
go run ./cmd/sandtrap platform status --output json
```

`/healthz` proves only that the controller process is alive. `platform status` checks the Kubernetes API, PostgreSQL connection and required migration, platform workloads, and observability backend endpoints. It exits nonzero when the platform is degraded or unhealthy. The detailed API is available at `/api/v1/platform/status`, `/readyz` returns `503` only for critical control-plane or database failures, and `/metrics` exposes the same state to Prometheus.

The default controller URL is `http://127.0.0.1:8080`. Override it with `--controller-url` or `SANDTRAP_CONTROLLER_URL`. Keep the controller Service cluster-local and use a maintainer port-forward; do not expose these diagnostic endpoints publicly.

### Status failure response

- `postgres.connection`: verify the controller database Secret, PostgreSQL pod readiness, Service DNS, and controller-role credentials. Status output never includes the database URL or credentials.
- `postgres.schema`: inspect `schema_migrations` and apply the checked-in migration through the documented migration procedure. Do not edit migration history by hand.
- `kubernetes.api`: verify the controller service account token and RBAC. A permission failure is distinct from an unavailable API.
- `kubernetes.*`: inspect pods for the named Helm release with `kubectl -n sandtrap-system get pods -l app.kubernetes.io/instance=<release>` and review events/PVC state.
- `backend.*`: inspect the corresponding Service and pod logs. These failures degrade status but leave the controller ready so diagnostics remain reachable.

Prometheus scrapes `/metrics` and evaluates the `sandtrap-platform` rules. Alertmanager is intentionally disabled, so inspect active alerts through the maintainer-only Prometheus UI/API until external routing is introduced.

The controller is not feature-complete until the PostgreSQL repository and Kubernetes namespace lifecycle adapters are implemented.

Build and inspect the maintainer CLI locally:

```bash
go test ./...
go run ./cmd/sandtrap --help
go run ./cmd/sandtrap telemetry query \
  --sandbox sbx-example --signal logs --query '{service_name="example"}'
```

The last command validates the request contract only. It does not yet execute the Loki query.

## 5. Send telemetry

Sandbox applications must send OTLP to the sandbox receiver. The collector uses Kubernetes workload metadata and overwrites tenancy attributes, so applications must never be trusted to set `telemetry.origin`, `sandbox.id`, `sandbox.owner.id`, or `platform.resource.id`.

For an application in a sandbox namespace, set:

```text
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.sandtrap-system.svc.cluster.local:4318
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_SERVICE_NAME=<application-service-name>
```

Platform components use the separate platform receiver on port `14318`. The OTel gateway emits `telemetry.origin=platform` for that ingress and `telemetry.origin=sandbox` for sandbox ingress. It enriches sandbox telemetry with the Kubernetes namespace as `sandbox.id`.

Use a deliberately small sample workload first. Confirm collector health before generating more load:

```bash
kubectl -n sandtrap-system logs deployment/otel-collector --tail=100
kubectl -n sandtrap-system get pods
```

## 6. Maintainer-only telemetry access

Direct backend access is temporary and restricted to host/platform maintainers. Do not expose these Services through an ingress, NodePort, or user credentials. The future `sandtrap telemetry query` adapter must enforce PostgreSQL ownership checks and add the sandbox filter before accessing a backend.

First find the installed service names and ports:

```bash
kubectl -n sandtrap-system get svc
```

### Logs: Loki

Port-forward the Loki gateway, then discover the labels accepted by the installed Loki configuration:

```bash
kubectl -n sandtrap-system port-forward svc/loki-gateway 3100:80
curl -s http://127.0.0.1:3100/loki/api/v1/labels
```

Query a bounded time range. The exact query keys depend on Loki's OTLP attribute-to-label policy, so inspect the labels endpoint first. Do not make unbounded queries.

```bash
curl -G -s http://127.0.0.1:3100/loki/api/v1/query_range \
  --data-urlencode 'query={telemetry_origin="sandbox"}' \
  --data-urlencode 'limit=100' \
  --data-urlencode "start=$(date -u -d '15 minutes ago' +%s%N)" \
  --data-urlencode "end=$(date -u +%s%N)"
```

### Traces: Tempo

Forward the Tempo query service. The Service and port vary by chart version, so identify them from `kubectl get svc`.

```bash
kubectl -n sandtrap-system port-forward svc/tempo 3200:3200
curl -s http://127.0.0.1:3200/api/status/buildinfo
```

Retrieve a known trace by its trace ID:

```bash
curl -s http://127.0.0.1:3200/api/traces/<trace-id>
```

Use Tempo's search API only with a restrictive time range and trusted sandbox attribute filter. Attribute search syntax is backend-specific and remains behind the planned CLI adapter.

### Metrics: Prometheus

Forward Prometheus and use its read-only query API:

```bash
kubectl -n sandtrap-system port-forward svc/prometheus-server 9090:80
curl -G -s http://127.0.0.1:9090/api/v1/query \
  --data-urlencode 'query=up'
```

When sandbox identity is exported as a metric label, filter it explicitly:

```bash
curl -G -s http://127.0.0.1:9090/api/v1/query \
  --data-urlencode 'query=rate(http_server_request_duration_seconds_count{sandbox_id="sbx-example"}[5m])'
```

Metric names and label normalization must be confirmed from `/api/v1/label/__name__/values` before relying on a query in automation.

## 7. Retention, backups, and failure response

- PostgreSQL, Loki, Tempo, and Prometheus use local persistent volumes and retain data for seven days.
- Verify the host backup process includes K3s persistent-volume data and PostgreSQL data before creating any sandbox.
- Test restoration on a disposable host. A backup is not accepted until PostgreSQL tables can be queried and Loki, Tempo, and Prometheus can start against the restored volumes.
- If disk pressure occurs, stop new sandbox creation, inspect PVC and host disk consumption, and reduce workload telemetry before expanding disk. Do not delete PostgreSQL data or telemetry directories manually.
- A single host failure is expected to interrupt POCs and telemetry availability. Restore the host/volumes, then verify K3s, the OpenTofu-managed services, and the controller shell in that order.

## 8. What must be completed before platform use

The following items are intentionally outside the current scaffold and are required before delegating sandbox access beyond a platform maintainer:

1. Implement PostgreSQL repository and Kubernetes namespace adapters for the Go controller.
2. Implement real CLI calls for lifecycle operations and backend telemetry queries.
3. Add a sandbox workload catalog, namespace resource quotas, default-deny network policies, and egress allow-lists through the controller.
4. Add controller database-secret provisioning and migration automation.
5. Validate Helm values and full OpenTofu apply on the dedicated Ubuntu host.
6. Test backup and restoration of every local persistent volume.

Until then, this is a maintainer-operated infrastructure foundation—not a self-service sandbox platform.
