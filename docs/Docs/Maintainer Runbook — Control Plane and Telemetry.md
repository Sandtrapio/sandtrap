# Maintainer Runbook — Control Plane and Telemetry

This runbook operates the initial, single-node Sandbox Platform described in [ADR 0001](adr/0001-single-node-infrastructure-and-telemetry.md). [ADR 0002](adr/0002-postgresql-delivery-access-migrations-and-recovery.md) is Accepted for v1 single-node delivery. Phased status and remaining gates live in the [Implementation Roadmap](Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md). Install host prerequisites first using [Ubuntu Host Toolchain Installation Guide](Ubuntu%20Host%20Toolchain%20Installation%20Guide.md).

> The controller and `sandtrap` CLI expose maintainer-only create, inspect, list, destroy, and ownership-scoped telemetry queries for logs, traces, and metrics. The controller also runs idle expiry every five minutes (claim → delete namespace → retain `torn_down` metadata). Catalog provisioning of fixtures remains Phase 3 work gated by the Phase 2 host gate. Direct Tempo/Prometheus port-forwards below are for deep debugging only.



## 1. Host and tool prerequisites

The host must have at least 4 vCPU, 16 GiB RAM, and 250 GiB available for K3s local-path storage below `/var/lib/rancher/k3s/storage`. Ensure the machine's existing backup system covers `/var/lib/rancher/k3s` before installing the platform.

Copy this repository to the host, then run:

```bash
cd /path/to/sandtrap
sudo go run ./cmd/sandtrap-ops host preflight
sudo go run ./cmd/sandtrap-ops host install-k3s
```

Run the commands as a non-root Ubuntu user with `sudo`, or as root. Bootstrap supports both modes; a minimal Ubuntu image that has neither root access nor `sudo` cannot install K3s. Use `go run ./cmd/sandtrap-ops …` only ([ADR 0003](adr/0003-migrate-ops-scripts-to-go.md)); first-party `scripts/*.sh` shims were removed in Phase 6. Host contract verification (bootstrap and Phase 0–3 gates) is still required on this machine.

Install OpenTofu, Helm, Docker or Podman, and PostgreSQL client tools on the host. Add platform maintainers to the `k3s` group, then start a new shell so they can read `/etc/rancher/k3s/k3s.yaml`.

Verify the cluster:

```bash
kubectl get nodes
kubectl get storageclass
```

The default K3s `local-path` storage class is the v1 persistence mechanism. Do not use this deployment on a multi-node cluster; the ADR requires a new storage decision before that change.

## 2. Create required secrets and apply the infrastructure



### Automated bootstrap

After OpenTofu, Helm, Docker, and K3s host access are available, run bootstrap from the repository root. It performs namespace/operator staging, secret creation, OpenTofu apply (PostgreSQL and ArgoCD), role hardening, GHCR image publish, checksum migration, controller privilege verification, an initial scheduled-backup proof, and ArgoCD app-of-apps sync in that order.

Set `GITHUB_TOKEN` or `GHCR_TOKEN` on the host before bootstrap so the controller image can be pushed and pulled from GHCR.

```bash
go run ./cmd/sandtrap-ops bootstrap --backup-confirmed
```

Bootstrap requires a host backup covering `/var/lib/rancher/k3s` and refuses to run without `--backup-confirmed`. It prompts before making changes; add `--yes` only for a reviewed, non-interactive run. Use `--skip-controller` when preparing only the database and observability foundation. It creates independent `sandtrap-postgresql-migrator`, `sandtrap-postgresql-controller`, and `sandtrap-postgresql-backup` basic-auth Secrets directly in Kubernetes, then reuses them on later runs. No database password is accepted through an argument, environment variable, OpenTofu variable, plan, or state.

CloudNativePG reconciles the corresponding login roles. The migrator owns the database and application objects, the controller receives DML only, and the backup identity receives read-only access. The operator-generated `sandtrap-postgresql-superuser` Secret is used during bootstrap only to transfer ownership from a legacy controller-owned database and is never injected into a workload.

### Manual equivalent

For a manual deployment, first apply only the namespace and CloudNativePG operator, then create all three role Secrets before applying the cluster. Generate each password without writing it to shell history; each Secret must use type `kubernetes.io/basic-auth`, contain `username` and `password`, and carry `cnpg.io/reload=true`. The automated bootstrap is the reference implementation. Do not commit a credential, generated `*.tfvars`, rendered Secret, or database URL.

```bash
cd infra
tofu init
tofu apply -target=kubernetes_namespace_v1.platform -target=helm_release.cloudnative_pg
# Create the three role Secrets without exposing password values in arguments.
# Then review and apply the complete plan as shown below.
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

The expected releases are `postgresql`, `loki`, `tempo`, `prometheus`, and `otel-collector`. The collector Service is named `otel-collector`. The name is set explicitly with `fullnameOverride` in `infra/values/otel-collector.yaml`; the chart would otherwise generate `otel-collector-opentelemetry-collector`. If a chart version or generated Service name for another component differs, use `kubectl -n sandtrap-system get svc` as the source of truth rather than guessing endpoint names.

## 3. Initialize platform metadata

The bootstrap applies `deploy/postgres/role-contract.sql` with the emergency identity, builds and imports the local Sandtrap image, and then creates a checksum-addressed migration ConfigMap and bounded Job running as `sandtrap_migrator`. Use the bootstrap rather than an ad-hoc superuser or controller `psql` session:

```bash
cd /path/to/sandtrap
go run ./cmd/sandtrap-ops bootstrap --backup-confirmed --skip-controller
```

Confirm ownership and grants without printing Secret values:

```bash
kubectl -n sandtrap-system get cluster sandtrap-postgresql
kubectl -n sandtrap-system get secret \
  sandtrap-postgresql-migrator sandtrap-postgresql-controller \
  sandtrap-postgresql-backup sandtrap-postgresql-superuser
```

Migrations are append-only and run as the migrator. Filenames must match `NNNN_lowercase_name.sql`; files must not contain `BEGIN`, `COMMIT`, or `ROLLBACK` because the runner owns the transaction containing both DDL and its ledger insertion. `deploy/postgres/role-contract.sql` is a separate idempotent, privileged ownership cutover and must not be included in the ordinary migration runner. Before adding a future migration, take a host backup and test it on a disposable copy of the host or database volume. Do not use the controller or backup credential for DDL.

To rerun the current immutable bundle without performing the full bootstrap:

```bash
runner_id=$(docker image inspect --format '{{.Id}}' sandtrap-controller:0.1.0)
go run ./cmd/sandtrap-ops postgres migrate --runner-id "$runner_id"
```

The command exits successfully for an already completed matching Job. It retains and reports an incomplete or failed Job instead of replacing its evidence. Inspect failures with the printed `kubectl describe` and `kubectl logs` commands; correct them with a forward migration, producing a new checksum-addressed Job. Do not edit `schema_migrations` or an applied SQL file.
After migrations, verify the deployed controller credential itself:

```bash
go run ./cmd/sandtrap-ops postgres verify-privileges
```

The command creates a fresh, non-mutating Job on every invocation. It exits
nonzero if controller DML is missing or if database/schema creation, role
administration, object ownership, migration-ledger writes, or dangerous table
privileges are present. Bootstrap stops before controller rollout on failure.

Apply the daily backup schedule and prove one artifact:

```bash
go run ./cmd/sandtrap-ops postgres backup
```

The 5 GiB `sandtrap-postgresql-backups` PVC is separate from the live database
PVC. The daily CronJob retains seven days of custom-format dumps and SHA-256
sidecars. The command exits only after both `pg_dump` and `pg_restore --list`
succeed and prints no row data or credentials.


## 4. Build and start the control-plane shell

The controller image is published to GHCR and deployed through ArgoCD. After a controller or status-probe change:

```bash
cd /path/to/sandtrap
export GITHUB_TOKEN=...   # or GHCR_TOKEN
go run ./cmd/sandtrap-ops image publish
```

`image publish` builds `ghcr.io/stbulmer/sandtrap-controller:<tag>`, pushes to GHCR, updates `deploy/charts/sandtrap-controller/values.yaml`, and refreshes the ArgoCD Application. Commit and push the values change so git remains authoritative.

### ArgoCD dashboard

```bash
# UI: http://<host-ip>:30080
kubectl -n argocd get applications
kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d; echo
```

Bootstrap applies `deploy/argocd/root-application.yaml`, which syncs observability Helm releases, the controller chart, and the PostgreSQL backup CronJob. Use `--skip-argocd-apps` for database-only preparation.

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

The controller has PostgreSQL repository and Kubernetes namespace lifecycle adapters, CLI-backed create/inspect/list/destroy, ownership-scoped Loki/Tempo/Prometheus queries, and a five-minute idle-expiry scheduler. Catalog provisioning is Phase 3. Keep direct backend access maintainer-only for deep debugging.

Idle expiry: on start and every five minutes the controller lists sandboxes with `expires_at <= now`, atomically claims `expire:<id>`, deletes the sandbox namespace, and marks the row `torn_down` without deleting metadata or telemetry references. Override the interval with `SANDTRAP_EXPIRY_INTERVAL` (Go duration, for example `30s`) only on disposable test deployments. After pulling controller changes, run `go run ./cmd/sandtrap-ops image publish` so the live Deployment includes the scheduler.

Build and exercise the maintainer CLI locally (with the controller port-forward from above):

```bash
go test ./...
go run ./cmd/sandtrap --help
go run ./cmd/sandtrap sandbox create --id sbx-example --idempotency-key create-sbx-example-1
go run ./cmd/sandtrap sandbox list
go run ./cmd/sandtrap telemetry query \
  --sandbox sbx-example --signal logs --query '{service_name="example"}'
go run ./cmd/sandtrap telemetry query \
  --sandbox sbx-example --signal traces --query '{ status=error }'
go run ./cmd/sandtrap telemetry query \
  --sandbox sbx-example --signal metrics --query 'up'
go run ./cmd/sandtrap sandbox destroy --id sbx-example --idempotency-key destroy-sbx-example-1
```

`telemetry query` calls `POST /api/v1/sandboxes/{id}/telemetry/query`. The controller checks ownership, injects the platform sandbox filter (keyed on the namespace stored for that sandbox, which is what the collector stamps as `sandbox.id`), and queries Loki (`LOKI_URL`), Tempo (`TEMPO_URL`, default `http://tempo:3200`), or Prometheus (`PROMETHEUS_URL`, default `http://prometheus-server`) over the last 15 minutes. TraceQL is wrapped with `resource.telemetry.origin` / `resource.sandbox.id`; PromQL selectors receive `telemetry_origin` / `sandbox_id` (promoted from OTLP resource attributes when the collector enables `resource_to_telemetry_conversion`).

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

### Smoke check: logs, metrics and traces end to end

One command shows that the shared collector carries all three signals from a sandbox workload to Loki, Prometheus and Tempo:

```bash
go run ./cmd/sandtrap-ops telemetry smoke
```

What it does:

1. Creates a sandbox with a fresh ID such as `smoke-20261212-101500-abcdef01`. The same string is the marker.
2. Provisions the `http_api_fixture` through the controller and waits for its Deployment to roll out.
3. Starts its own `kubectl port-forward` to the fixture Service and sends one `GET /api/work?fail=true` with `X-Request-ID: <marker>`. `fail=true` is the fixture's controlled failure, so the request answers HTTP 503 `simulated_failure` and the check expects that answer. It stops the port-forward when done.
4. Reads each signal back through the controller's scoped telemetry queries, the same path as `sandtrap telemetry query`. It polls the three signals at the same time, so a slow or stuck query on one signal does not stop the others from being checked. It polls until the data appears or `--timeout` (default `3m`) runs out. The timeout applies separately to the rollout wait and to the polling, so a run can take up to twice that long.
5. Destroys the sandbox, also on failure, unless you pass `--keep`.

How each signal is matched:

- Logs: the log attribute `request.id`, which Loki stores as `request_id`. The marker is the value.
- Traces: the span attribute `request.id`. The marker is the value.
- Metrics: the counter `sandtrap_fixture_requests_total` has no per-request marker, because that would be a cardinality problem. The fixture also sends itself a request every 30 seconds, which counts under the same sandbox ID. So the check sends its request as the controlled failure and queries `sandtrap_fixture_requests_total{fixture_outcome="failure"}`. The sandbox ID, which the controller adds, plus that label select a series only the marked request creates. The check needs a sample with a value of at least 1. The logs and traces for this request carry the error severity and error status; that is expected.

It prints one line per signal with the OTLP endpoint the workload sent to (read from the fixture Deployment), the scoped query the controller ran, and PASS or FAIL. When a backend fails, the controller returns no scoped query, so the line shows `submitted_query=...` with the query the check sent instead. `query=none (not sent)` appears only when the check failed before it queried. A failure in one signal does not hide the others. Exit code is `0` if all three pass and the sandbox was cleaned up (or you passed `--keep`), `1` if any signal fails or the cleanup fails, `2` for bad arguments. Error text never includes user information from `--controller-url`.

It needs:

- The controller port-forward from section 4, or `--controller-url` / `SANDTRAP_CONTROLLER_URL`.
- `kubectl` access to the cluster.
- The http-api fixture digest set on the controller. Run `go run ./cmd/sandtrap-ops fixture prepare` first if provisioning is refused.

Record on the Linear issue:

- The sandbox ID, the marker, and the UTC `started` and `finished` times from the output.
- The Git revision you ran (`git rev-parse HEAD`).
- The three result lines.

Do not paste credentials or raw log bodies. The command prints neither.

If the sandbox cannot be destroyed, the run fails even when all three signals pass. The cleanup line and the result line (`result: FAIL (cleanup: sandbox <id> may be left behind)`) name the sandbox. The check could not confirm the state, so the sandbox, its namespace and the fixture Deployment may still be running. Check and destroy it with `go run ./cmd/sandtrap sandbox destroy --id <id>`, adding the same `--controller-url` you gave the smoke check if you gave one, then rerun the check. If the controller answers 404 for the destroy, the sandbox does not exist (for example, creation failed). The line then says nothing was left behind, and that alone does not fail the run.

If it passes, the sandbox is already gone. Use `--keep` only when you need to inspect the sandbox by hand, and destroy it afterwards with `sandtrap sandbox destroy --id <id>`.

### Collector rename (SB-160)

Before SB-160 the chart generated the collector objects with the name `otel-collector-opentelemetry-collector`. They are now named `otel-collector`. The Argo CD application has `prune: false`, so sync creates the new objects and leaves the old ones. Skip this note on a cluster that never ran the old name.

Two things still point at the old name until you act, so the cutover is ordered. Do not skip a gate. Both Deployments carry the same selector labels, so the new Service can be answered by the old pod. A Service that exists, or a request that succeeds through it, does not prove the new pod is ready.

1. **Roll out a controller image that probes the new name, and prove it is the one running.** This change does not alter the controller image tag, so a running controller still probes `http://otel-collector-opentelemetry-collector:13133/`. `image publish` builds and pushes `<repository>:<tag>`, rewrites `tag:` in `deploy/charts/sandtrap-controller/values.yaml`, and hard-refreshes the Argo CD application; it does not restart pods. Its default tag is `0.1.0`, which is already in the chart, and the chart uses `imagePullPolicy: IfNotPresent`. Pushing new content to `0.1.0` changes no Pod template, so no new pod starts and `rollout status` reports success for the old one. Use a new tag:

   ```bash
   go run ./cmd/sandtrap-ops image publish --tag 0.1.1 --skip-sync
   git diff deploy/charts/sandtrap-controller/values.yaml   # tag: "0.1.1"
   ```

   Argo CD tracks the git `master` revision of the chart, so commit the values change and get it onto `master` through the normal pull request flow before continuing. Then refresh the application from that revision without rebuilding:

   ```bash
   go run ./cmd/sandtrap-ops image publish --tag 0.1.1 --skip-build --skip-push --skip-bump
   kubectl -n sandtrap-system rollout status deployment/sandtrap-controller
   ```

   Gate, with what you must see:

   ```bash
   kubectl -n sandtrap-system get deployment sandtrap-controller -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
   kubectl -n sandtrap-system get pods -l app.kubernetes.io/name=sandtrap-controller -o jsonpath='{.items[*].status.containerStatuses[0].imageID}{"\n"}'
   docker image inspect --format '{{index .RepoDigests 0}}' ghcr.io/stbulmer/sandtrap-controller:0.1.1
   ```

   The first line must end in `:0.1.1`. The `imageID` of every controller pod must contain the same `sha256:` digest as the `RepoDigests` line. If the Deployment still shows the old tag, Argo CD has not seen the values change. If the digest differs, the pod runs older content. Stop in either case. The probe URL can be overridden with `OTEL_COLLECTOR_HEALTH_URL`, but the controller chart has no setting for it and a hand edit of the Deployment is reverted by Argo CD, so the new image is the supported path. The controller does not expose the probe target it uses, so the image digest is the proof of which code runs.

2. **Gate: the new collector is ready.** Sync the `observability-otel-collector` application, then check the new Deployment and its endpoints:

   ```bash
   kubectl -n sandtrap-system rollout status deployment/otel-collector --timeout=180s
   kubectl -n sandtrap-system get endpoints otel-collector -o jsonpath='{range .subsets[*].addresses[*]}{.targetRef.name}{"\n"}{end}'
   kubectl -n sandtrap-system get pods -o wide
   ```

   `rollout status` must print `successfully rolled out`. Both Deployments match the Service selector, so while the old one still exists the endpoint list correctly contains pods of both. That is expected here. The gate is that at least one listed address is a Ready pod of the new Deployment: its name starts with `otel-collector-` but not `otel-collector-opentelemetry-collector-`, and `kubectl -n sandtrap-system get pod <name> -o jsonpath='{.metadata.ownerReferences[0].name}'` returns a ReplicaSet named for `otel-collector` (not `otel-collector-opentelemetry-collector`). The `get pods` output must show that pod `1/1 Running`. Stop if no new pod is behind the Service.

3. **Gate: the controller reports the collector healthy.** With the port-forward from the controller section running:

   ```bash
   go run ./cmd/sandtrap platform status
   ```

   `backend.otel_collector` must be healthy. While the old pod still exists this does not prove the new pod serves; it proves the controller from step 1 reaches the new Service name. If it reports degraded, the controller is still probing the old name or no collector is serving; do not continue.

4. **Delete the old objects, then check that only new endpoints remain.** Only after gates 1 to 3 pass:

   ```bash
   kubectl -n sandtrap-system delete deployment,service,configmap otel-collector-opentelemetry-collector
   kubectl delete clusterrolebinding,clusterrole otel-collector-opentelemetry-collector
   kubectl -n sandtrap-system get endpoints otel-collector -o jsonpath='{range .subsets[*].addresses[*]}{.targetRef.name}{"\n"}{end}'
   ```

   The endpoint list must now be non-empty and contain no `otel-collector-opentelemetry-collector-` pod. Run `go run ./cmd/sandtrap platform status` again; `backend.otel_collector` must still be healthy.

`sandtrap-ops bootstrap` also removes objects that Argo CD reports as needing pruning for the observability applications. It now defers that removal until every other resource of the application is Synced and Healthy, which for the collector means the new Deployment has rolled out. That check does not look at the controller, so on an existing install do step 1 (and prove it) before you run bootstrap, or the controller probe fails after the old Service is pruned.

The ServiceAccount `sandtrap-otel-collector` has a fixed name and is reused. Do not delete it.

## 6. Maintainer-only telemetry access

Direct backend access remains temporary and restricted to host/platform maintainers for deep debugging. Do not expose these Services publicly through an ingress or NodePort, and do not hand out shared credentials for them. A narrow gateway published privately to the tailnet is allowed where an ADR defines it: the health gateway in [ADR 0006](adr/0006-private-railway-health-probes.md) and the push-only log ingest gateway in [ADR 0007](adr/0007-central-log-store-and-apps-outside-the-cluster.md). Owner-scoped log, trace, and metric queries should go through `sandtrap telemetry query`, which enforces PostgreSQL ownership checks and adds the sandbox filter before calling Loki, Tempo, or Prometheus.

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

Once a sandbox log has arrived in the queried window, the labels endpoint should list `telemetry_origin`, `sandbox_id` and `service_name`. The first two come from the OTLP resource attributes `telemetry.origin` and `sandbox.id`. `infra/values/loki.yaml` keeps them as stream labels (`limits_config.otlp_config`), so a stream selector such as `{telemetry_origin="sandbox", sandbox_id="<namespace>"}` matches. Loki turns dots in attribute names into underscores.

The value of `sandbox_id` is the sandbox's Kubernetes namespace, because the collector sets `sandbox.id` from `k8s.namespace.name`. It equals the logical sandbox ID only when the sandbox was created without `--namespace`. The controller reads the namespace from the stored sandbox record when it builds the selector for logs, traces and metrics, so use the namespace in manual selectors.

An empty labels list proves nothing on its own: a correctly configured fresh Loki lists no names until a matching log arrives. Only treat missing `telemetry_origin` or `sandbox_id` as a stale config when a sandbox log is known to have been sent inside the queried time range (pass `start` and `end`) and the labels are still absent. To check whether the setting is applied, read the rendered or running Loki config rather than the labels endpoint: look for `limits_config.otlp_config` with `index_label` for `telemetry.origin` and `sandbox.id` in the `loki` ConfigMap (or the config file mounted in the running Loki pod), and confirm the pod started after that config last changed.

Log lines stored before that config change keep their old form. The two attributes were structured metadata on those lines, not stream labels, so the selector does not match them. They stop mattering once they age out. Retention is seven days (`retention_period: 168h`). To read older lines, select on another label such as `{service_name="..."}` and filter with `| sandbox_id="<namespace>"`.

Query a bounded time range. Do not make unbounded queries.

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

Use Tempo's search API only with a restrictive time range and trusted sandbox attribute filter when debugging outside the CLI. Prefer `sandtrap telemetry query --signal traces`, which injects `resource.sandbox.id` before calling `/api/search`.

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

Run a disposable restore drill after migrations, after material schema changes,
and at least as often as the host backup policy requires:

```bash
go run ./cmd/sandtrap-ops postgres restore-drill
```

The drill mounts the newest backup read-only, checks its SHA-256 sidecar,
restores into a same-major PostgreSQL process backed by `emptyDir`, verifies
the migration ledger, representative schema objects, foreign keys, indexes, and
the controller privilege contract, then writes sanitized evidence under
`docs/operations/postgres-restore-drills/`. It never connects to or modifies
the live database. Use `--evidence-dir <path>`, `--namespace <name>`, or
`--timeout <duration>` when the defaults do not fit the target host.

`platform status` reports `kubernetes.postgresql_backup` as degraded when no
successful labeled backup Job (`app.kubernetes.io/name=sandtrap-postgresql-backup`
with `succeeded >= 1`) exists or the latest completion is older than 26 hours.
The check is operationally important but not readiness-critical. Re-apply
`deploy/postgres/backup.yaml` (or rerun `go run ./cmd/sandtrap-ops postgres backup`) so
CronJob-created Jobs carry that label, then roll the controller with
`go run ./cmd/sandtrap-ops image publish` if the running image predates the probe.

- PostgreSQL, Loki, Tempo, and Prometheus use local persistent volumes. The logical database backup schedule retains seven daily artifacts; telemetry retention remains seven days.
- Verify the host backup process includes `/var/lib/rancher/k3s`, including both live and backup PVCs, before creating any sandbox.
- A logical restore drill supplements but does not replace a full disposable-host restore of all K3s persistent volumes.
- If disk pressure occurs, stop new sandbox creation, inspect PVC and host disk consumption, and reduce workload telemetry before expanding disk. Do not delete PostgreSQL data or telemetry directories manually.
- A single host failure is expected to interrupt POCs and telemetry availability. Restore the host/volumes, then verify K3s, PostgreSQL, the restore evidence, observability backends, and the controller in that order.

## 8. What must be completed before platform use

Aligned with the [Implementation Roadmap](Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md). Phase 0–2 are complete in repository form. On each host: run `go run ./cmd/sandtrap-ops image publish` (or full bootstrap) so live `platform status` includes backup freshness and the expiry scheduler, then prove the Phase 2 gate before delegating sandbox access beyond a platform maintainer:

1. Pass the Phase 2 gate procedure (two owners, cross-owner telemetry denied, idle expiry retains `torn_down` metadata) documented in the Implementation Roadmap.
2. Complete the Phase 3 fixture host gate (section 9) for `http_api_fixture`.
3. On each dedicated host: confirm `/var/lib/rancher/k3s` backup coverage and run that host’s own restore drill before claiming recoverability there.

Until the Phase 2 host gate passes, this remains a maintainer-operated foundation—not a self-service sandbox platform.

## 9. Phase 3 fixture host gate (`http_api_fixture`)

Requires the dedicated Ubuntu host with Docker and K3s (not a nested Cloud Agent VM).

```bash
go run ./cmd/sandtrap-ops image publish
go run ./cmd/sandtrap-ops fixture prepare
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
go run ./cmd/sandtrap sandbox create --id sbx-fixture-gate --idempotency-key create-fixture-gate-1
go run ./cmd/sandtrap resource create --sandbox sbx-fixture-gate --kind http_api_fixture --idempotency-key resource-fixture-gate-1
go run ./cmd/sandtrap telemetry query --sandbox sbx-fixture-gate --signal traces --query 'name="fixture.work"'
go run ./cmd/sandtrap sandbox destroy --id sbx-fixture-gate --idempotency-key destroy-fixture-gate-1
```

`fixture prepare` builds and imports `sandtrap/http-api-fixture:0.1.0`, records
the OCI manifest digest from the docker-save archive (matching what K3s
containerd indexes), prints
`export SANDTRAP_CATALOG_DIGEST_http_api_fixture=sha256:…`, and can set that env on
the controller Deployment. The checked-in `fixtures/http-api/catalog.json` already
pins that digest so a republished controller admits
`repository@sha256:…` without a mutable tag. Destroy / idle expiry tears down the namespace-owned
Deployment and Service with the sandbox.

After this gate passes, the drafted second fixture can be prepared the same way:

```bash
go run ./cmd/sandtrap-ops fixture prepare --kind dependency_emulator
go run ./cmd/sandtrap resource create --sandbox sbx-fixture-gate --kind dependency_emulator --idempotency-key resource-dep-gate-1
go run ./cmd/sandtrap telemetry query --sandbox sbx-fixture-gate --signal traces --query 'name="fixture.dependency.call"'
```
