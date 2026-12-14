# Maintainer Runbook — Control Plane and Telemetry

This runbook operates the initial, single-node Sandbox Platform described in [ADR 0001](../architecture/adr/0001-single-node-infrastructure-and-telemetry.md). [ADR 0002](../architecture/adr/0002-postgresql-delivery-access-migrations-and-recovery.md) is Accepted for v1 single-node delivery. Phased status and remaining gates live in the [Implementation Roadmap](../product/Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md). Install host prerequisites first using [Ubuntu Host Toolchain Installation Guide](Ubuntu%20Host%20Toolchain%20Installation%20Guide.md).

> The controller and `sandtrap` CLI expose maintainer-only create, inspect, list, destroy, and ownership-scoped telemetry queries for logs, traces, and metrics. The controller also runs idle expiry every five minutes (claim → delete namespace → retain `torn_down` metadata). Catalog provisioning of fixtures remains Phase 3 work gated by the Phase 2 host gate. Direct Tempo/Prometheus port-forwards below are for deep debugging only.



## 1. Host and tool prerequisites

The host must have at least 4 vCPU, 16 GiB RAM, and 250 GiB available for K3s local-path storage below `/var/lib/rancher/k3s/storage`. Ensure the machine's existing backup system covers `/var/lib/rancher/k3s` before installing the platform.

Copy this repository to the host, install OpenTofu, Helm, Docker or Podman, and PostgreSQL client tools, then run `sandtrap-ops bootstrap` as described in [README § Bring up the platform](../../README.md#bring-up-the-platform). Use `go run ./cmd/sandtrap-ops …` only ([ADR 0003](../architecture/adr/0003-migrate-ops-scripts-to-go.md)); first-party `scripts/*.sh` shims were removed in Phase 6. Host contract verification (bootstrap and Phase 0–3 gates) is still required on this machine.

Verify the cluster once K3s is installed:

```bash
kubectl get nodes
kubectl get storageclass
```

The default K3s `local-path` storage class is the v1 persistence mechanism. Do not use this deployment on a multi-node cluster; the ADR requires a new storage decision before that change.

## 2. Create required secrets and apply the infrastructure

Run bootstrap from the repository root with [GHCR credentials](Manual%20Bring-Up%20Guide.md#2-ghcr-credentials) (`GITHUB_TOKEN` or `GHCR_TOKEN`) available on the host:

```bash
go run ./cmd/sandtrap-ops bootstrap --backup-confirmed
```

It performs namespace/operator staging, secret creation, OpenTofu apply (PostgreSQL and ArgoCD), role hardening, GHCR image publish, checksum migration, controller privilege verification, an initial scheduled-backup proof, and ArgoCD app-of-apps sync in that order. It requires a host backup covering `/var/lib/rancher/k3s` and refuses to run without `--backup-confirmed`. It prompts before making changes; add `--yes` only for a reviewed, non-interactive run. Use `--skip-controller` when preparing only the database and observability foundation. It creates independent `sandtrap-postgresql-migrator`, `sandtrap-postgresql-controller`, and `sandtrap-postgresql-backup` basic-auth Secrets directly in Kubernetes, then reuses them on later runs. No database password is accepted through an argument, environment variable, OpenTofu variable, plan, or state.

CloudNativePG reconciles the corresponding login roles. The migrator owns the database and application objects, the controller receives DML only, and the backup identity receives read-only access. The operator-generated `sandtrap-postgresql-superuser` Secret is used during bootstrap only to transfer ownership from a legacy controller-owned database and is never injected into a workload.

For the manual OpenTofu/Secret equivalent of this step, and what each stage does under the hood, see the [Manual Bring-Up Guide § 3](Manual%20Bring-Up%20Guide.md#3-what-bootstrap-does-in-order). Expected releases once the cluster is ready: `postgresql`, `loki`, `tempo`, `prometheus`, and `otel-collector`.

## 3. Initialize platform metadata

Bootstrap applies `deploy/postgres/role-contract.sql` with the emergency identity, builds and imports the local Sandtrap image, and then creates a checksum-addressed migration ConfigMap and bounded Job running as `sandtrap_migrator`. Use bootstrap rather than an ad-hoc superuser or controller `psql` session:

```bash
go run ./cmd/sandtrap-ops bootstrap --backup-confirmed --skip-controller
```

Confirm ownership and grants without printing Secret values:

```bash
kubectl -n sandtrap-system get cluster sandtrap-postgresql
kubectl -n sandtrap-system get secret \
  sandtrap-postgresql-migrator sandtrap-postgresql-controller \
  sandtrap-postgresql-backup sandtrap-postgresql-superuser
```

Migrations are append-only and run as the migrator. Filenames must match `NNNN_lowercase_name.sql`; files must not contain `BEGIN`, `COMMIT`, or `ROLLBACK` because the runner owns the transaction containing both DDL and its ledger insertion. `deploy/postgres/role-contract.sql` is a separate idempotent, privileged ownership cutover and must not be included in the ordinary migration runner. Before adding a future migration, take a host backup and test it on a disposable copy of the host or database volume. Do not use the controller or backup credential for DDL. Do not edit `schema_migrations` or an applied SQL file — correct a failure with a forward migration instead.

Rerunning migrations, privilege verification, and backup without the full bootstrap are each one `sandtrap-ops postgres …` command — see [Manual Bring-Up Guide § 4](Manual%20Bring-Up%20Guide.md#4-phase-zero-database-verification-steps-56-run-directly).

## 4. Build and start the control-plane shell

The controller image is published to GHCR and deployed through ArgoCD. After a controller or status-probe change:

```bash
export GITHUB_TOKEN=...   # or GHCR_TOKEN
go run ./cmd/sandtrap-ops image publish
```

`image publish` builds `ghcr.io/stbulmer/sandtrap-controller:<tag>`, pushes to GHCR, updates `deploy/charts/sandtrap-controller/values.yaml`, and refreshes the ArgoCD Application. Commit and push the values change so git remains authoritative. The `Controller:` line of `platform status` shows the version embedded when the image was built, not the tag it carries now. `image publish --tag <tag>` builds with `--build-arg VERSION=<tag>`, so it reports `<tag>`. An image built by CI reports the full commit SHA, including when it is pulled as `latest`. A plain `docker build` reports `dev`. `image publish --skip-build` keeps whatever version the existing image was built with. For ArgoCD dashboard access and the full `platform status` failure-response table, see [Manual Bring-Up Guide § 5](Manual%20Bring-Up%20Guide.md#5-publish-the-controller-image-to-ghcr-step-5-run-directly).

Check liveness and dependency-aware platform status:

```bash
kubectl -n sandtrap-system port-forward deployment/sandtrap-controller 8080:8080
curl http://127.0.0.1:8080/healthz
go run ./cmd/sandtrap platform status
go run ./cmd/sandtrap platform status --output json
```

`/healthz` proves only that the controller process is alive. `platform status` checks the Kubernetes API, PostgreSQL connection and required migration, platform workloads, and observability backend endpoints. It exits nonzero when the platform is degraded or unhealthy. The `Controller:` line shows the version embedded when the image was built (see `image publish` above). The detailed API is available at `/api/v1/platform/status`, `/readyz` returns `503` only for critical control-plane or database failures, and `/metrics` exposes the same state to Prometheus.

The default controller URL is `http://127.0.0.1:8080`. Override it with `--controller-url` or `SANDTRAP_CONTROLLER_URL`. Keep the controller Service cluster-local and use a maintainer port-forward; do not expose these diagnostic endpoints publicly.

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
3. Starts its own `kubectl port-forward` to the fixture Service and sends one `GET /api/work?fail=true` with `X-Request-ID: <marker>`. `fail=true` is the fixture's controlled failure, so the request answers HTTP 503 `simulated_failure` by design, and the check expects that answer. A 503 here is not an error. It stops the port-forward when done.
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
- The http-api fixture image on the node, and its digest set on the controller. Run `go run ./cmd/sandtrap-ops fixture prepare` first. It builds the image, imports it into K3s and sets the digest on the controller. `bootstrap` does not do this.

If the fixture image is missing from the node, provisioning still succeeds, but the fixture pod sits in `ImagePullBackOff` (the kubelet tries `docker.io/sandtrap/http-api-fixture@sha256:...` and gets "pull access denied"), and the rollout never completes. The smoke check does not wait for the whole `--timeout` in that case. It polls the pod while it waits, and when a container has been in `ImagePullBackOff`, `ErrImagePull`, `InvalidImageName` or `ErrImageNeverPull` on two polls in a row (one `ErrImagePull` can be transient), it stops, prints the failure and exits `1`. Any other not-ready state, such as `CrashLoopBackOff`, waits until the timeout. In both cases a `fixture diagnostics:` block follows the signal lines. It holds structured fields only: the class of the `kubectl rollout status` outcome (timeout, not found, connection refused, forbidden, cancelled by the check, or other), then for each pod an alias such as `pod#1` and its phase, and for each container whether it is the fixture's own `http-api`, its restart count, and its waiting or terminated reason and exit code, then the last five events as type, reason, object alias and count. Inside this block it never prints a Kubernetes `message` field or kubectl's own output, because those can carry URLs, tokens or other secrets. It does not print any other API string either, unless the check already knows it: reasons, phases, event types and object kinds print only when they are on a fixed list of known values (anything else prints `other`), pods and ReplicaSets are never printed by name: the report labels them `pod#1`, `replicaset#1` and so on, in the order it meets them, and the container name prints only when it is the fixture's own `http-api` (otherwise `<container>`), and event counts use `series.count` when the event has one. This applies to the `fixture diagnostics:` block only. The rest of the smoke report is not covered by it: the OTLP endpoint on each signal line, the scoped query that the controller returns, and the controller error code in setup and cleanup messages can contain text supplied by the cluster or the controller, so read them before you paste the report anywhere public. Instead it prints a `summary:` line chosen from a fixed list for known reasons (for example `image pull was denied or the image does not exist`, `container is crash-looping`, `readiness probe failing`), or points at `kubectl -n <namespace> describe pods` when it does not recognise the cause. For an image pull failure it names `go run ./cmd/sandtrap-ops fixture prepare`, using the pods seen on the polls that stopped the wait even if a later read is empty. If a diagnostic read fails or times out, the block says so and the original failure is still reported. The pod read and the event read share one 15 second limit. After a kubectl call is cancelled, the check waits up to 3 more seconds for its output pipes to close, so a failing run can take that long beyond the stated timeouts.

Record on the Linear issue:

- The sandbox ID, the marker, and the UTC `started` and `finished` times from the output.
- The Git revision you ran (`git rev-parse HEAD`).
- The three result lines, after you have checked them as described below.

Only the `fixture diagnostics:` block is guaranteed free of credentials and raw log bodies. The result and signal lines are not: the OTLP endpoint on a signal line, the scoped query the controller returns and any controller error code can carry text supplied by the cluster or the controller, including credentials in a URL. Before you paste any other smoke output into an issue, read the OTLP endpoint line, the scoped query and any controller error code, and remove any credential you find. The code fix is tracked in SB-213. Do not paste raw log bodies.

If the sandbox cannot be destroyed, the run fails even when all three signals pass. The cleanup line and the result line (`result: FAIL (cleanup: sandbox <id> may be left behind)`) name the sandbox. The check could not confirm the state, so the sandbox, its namespace and the fixture Deployment may still be running. Check and destroy it with `go run ./cmd/sandtrap sandbox destroy --id <id>`, adding the same `--controller-url` you gave the smoke check if you gave one, then rerun the check. Cleanup is confirmed only by a destroy that succeeds, or by a 404 that carries the `sandbox_not_found` code (the sandbox does not exist, for example because creation failed). That 404 line says nothing was left behind and does not fail the run. Any other failure, including a bare 404 such as a proxy's error page, is not a confirmation: the run exits `1`.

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

   Gate: prove the running controller pods use the pushed image. An image that is only cached on the node proves nothing about the pods, so do not stop at a matching tag or a cached digest. This check has no tested command yet (tested commands for it are tracked in SB-212), so the runbook does not give a script for it. Before you go on and prune the old collector, all of the following must be true, as seen on the K3s node with `kubectl` and `k3s crictl`:

   - The Deployment `sandtrap-controller` and every controller pod reference `ghcr.io/stbulmer/sandtrap-controller:0.1.1`. Stop if a pod references another tag, or a pod of the old ReplicaSet is still running or terminating. Wait until it is gone and look again.
   - At least one controller pod is running, and the `controller` container of every running pod runs the image that the tag `0.1.1` resolves to on the node. Compare the container's own status by name, not another container's. The pod's `imageID` can be a repository digest or a bare image ID (the config digest), and containerd can return either, so resolve the `imageID` through the runtime (`crictl inspecti`) and compare the resolved image ID with the tag's image ID. Do not compare the text of `imageID` with the pushed digest, and do not accept an `imageID` that is only a tag. Stop if an ID is missing, empty or `null`, if it does not resolve, or if it differs from the tag's image ID.
   - The digest that `docker push` printed during `image publish` (the `digest:` line) is one of that same image's `repoDigests` on the node, as an exact match. Stop if it is not. To see the registry's digest from another machine, `docker buildx imagetools inspect ghcr.io/stbulmer/sandtrap-controller:0.1.1` needs a prior `docker login ghcr.io`, because the package is private.

   The kubelet takes `imageID` from the container runtime's image ID when the runtime returns one (see `pkg/kubelet/kuberuntime/kuberuntime_container.go` in kubernetes/kubernetes and `internal/cri/server/container_status.go` and `internal/cri/server/images/image_status.go` in containerd). If a value is missing, or a command exits non-zero, treat the gate as failed. This gate has not been run on a cluster.

   The probe URL can be overridden with `OTEL_COLLECTOR_HEALTH_URL`, but the controller chart has no setting for it and a hand edit of the Deployment is reverted by Argo CD, so the new image is the supported path. The controller does not expose the probe target it uses, so the image digest is the proof of which code runs.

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
   ```

   Then check that only new endpoints remain behind the Service `otel-collector`. The old pod can linger while it terminates, so look again for up to about 30 seconds before you treat a stale entry as a failure. The default table of `kubectl get endpoints` shows only IP addresses and ports. It cannot tell a missing, an old or an unrelated pod target from a good one, so do not use it as evidence. Read the structured objects instead, and make the comparison yourself. These commands only display data:

   ```bash
   kubectl -n sandtrap-system get endpoints otel-collector -o yaml
   kubectl -n sandtrap-system get endpointslices -l kubernetes.io/service-name=otel-collector -o yaml
   ```

   In the core/v1 `Endpoints` object, ready addresses are under `subsets[].addresses[]`. Addresses that are not ready are under `subsets[].notReadyAddresses[]` and do not count. In each `discovery.k8s.io/v1` `EndpointSlice`, the endpoints are under `endpoints[]`, and an endpoint counts as ready unless `conditions.ready` is explicitly `false`: the API treats an unset value as `true`, so an endpoint with no `conditions.ready` (for example `conditions: {}`) is ready and must pass every check below. For every ready address or endpoint, read its `targetRef` (the same `ObjectReference` fields in both objects): note its `kind`, `namespace`, `name` and `uid`. Then show each such pod's own `metadata.uid` and `metadata.ownerReferences`, the same two fields of the ReplicaSet named by the pod's `controller: true` owner reference, and the `metadata.uid` of the Deployment `otel-collector`:

   ```bash
   kubectl -n sandtrap-system get pod <pod-name> -o jsonpath='{.metadata.uid}{"\n"}{.metadata.ownerReferences}{"\n"}'
   kubectl -n sandtrap-system get replicaset <replicaset-name> -o jsonpath='{.metadata.uid}{"\n"}{.metadata.ownerReferences}{"\n"}'
   kubectl -n sandtrap-system get deployment otel-collector -o jsonpath='{.metadata.uid}{"\n"}'
   ```

   An object can list several owners and only one is its managing controller, so follow only the reference with `controller: true`, and compare UIDs, not names: a name can belong to an object that was deleted and recreated. The chain you verify is: endpoint `targetRef.uid` = the fetched Pod's `metadata.uid`; the Pod's `controller: true` owner `uid` = the ReplicaSet's `metadata.uid`; that ReplicaSet's `controller: true` owner `uid` = the Deployment's `metadata.uid`. A name only tells you which object to fetch. It is never the comparison.

   The check passes only when all of these hold, and you have confirmed each one by reading the output:

   - Every command succeeded. Do not read a result from a command that failed, even if it printed something.
   - There is at least one ready address or endpoint.
   - Every ready address or endpoint has a `targetRef` of kind `Pod` in namespace `sandtrap-system`. Stop if one has no `targetRef`, or a `targetRef` of another kind or namespace.
   - Every one of those `targetRef.uid` values is present and equals the `metadata.uid` printed for the Pod of that `targetRef.name`. Stop if `targetRef.uid` is missing or differs, or if the Pod cannot be fetched: the endpoint may point at an older Pod that had the same name.
   - Every one of those pods has an `ownerReferences` entry with `controller: true`, of kind `ReplicaSet`, whose `uid` equals the `metadata.uid` of the ReplicaSet you read. That ReplicaSet has an entry with `controller: true`, of kind `Deployment`, whose `uid` equals the `metadata.uid` of the Deployment `otel-collector` in `sandtrap-system`. A name prefix alone is not evidence, and an owner reference without `controller: true` does not count. Stop if a pod or ReplicaSet has no `controller: true` reference, if its managing controller is of another kind (a StatefulSet, say) or is the old `otel-collector-opentelemetry-collector` Deployment, or if any UID differs.

   Stop if it does not pass within about 30 seconds. A tested command for this check is tracked in SB-212; until it exists the commands above only display data and the comparison is yours. They have not been run on a cluster. Then run `go run ./cmd/sandtrap platform status` again; `backend.otel_collector` must still be healthy.

`sandtrap-ops bootstrap` also removes objects that Argo CD reports as needing pruning for the observability applications. It now defers that removal until every other resource of the application is Synced and Healthy, which for the collector means the new Deployment has rolled out. That check does not look at the controller, so on an existing install do step 1 (and prove it) before you run bootstrap, or the controller probe fails after the old Service is pruned.

The ServiceAccount `sandtrap-otel-collector` has a fixed name and is reused. Do not delete it.

## 6. Maintainer-only telemetry access

Direct backend access remains temporary and restricted to host/platform maintainers for deep debugging. Do not expose these Services publicly through an ingress or NodePort, and do not hand out shared credentials for them. A narrow gateway published privately to the tailnet is allowed where an ADR defines it: the health gateway in [ADR 0006](../architecture/adr/0006-private-railway-health-probes.md) and the push-only log ingest gateway in [ADR 0007](../architecture/adr/0007-central-log-store-and-apps-outside-the-cluster.md). Owner-scoped log, trace, and metric queries should go through `sandtrap telemetry query`, which enforces PostgreSQL ownership checks and adds the sandbox filter before calling Loki, Tempo, or Prometheus.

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

The value of `sandbox_id` is the sandbox's Kubernetes namespace, because the collector sets `sandbox.id` from `k8s.namespace.name`. It equals the logical sandbox ID when `--namespace` is omitted or is set to the same value as the sandbox ID, and differs otherwise. The controller reads the namespace from the stored sandbox record when it builds the selector for logs, traces and metrics, so use the namespace in manual selectors.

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

Aligned with the [Implementation Roadmap](../product/Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md). Phase 0–2 are complete in repository form. On each host: run `go run ./cmd/sandtrap-ops image publish` (or full bootstrap) so live `platform status` includes backup freshness and the expiry scheduler, then prove the Phase 2 gate before delegating sandbox access beyond a platform maintainer:

1. Pass the Phase 2 gate procedure (two owners, cross-owner telemetry denied, idle expiry retains `torn_down` metadata) documented in the Implementation Roadmap.
2. Complete the Phase 3 fixture host gate (section 9) for `http_api_fixture`.
3. On each dedicated host: confirm `/var/lib/rancher/k3s` backup coverage and run that host’s own restore drill before claiming recoverability there.

Until the Phase 2 host gate passes, this remains a maintainer-operated foundation—not a self-service sandbox platform.

## 9. Phase 3 fixture host gate (`http_api_fixture`)

Requires the dedicated Ubuntu host with Docker and K3s (not a nested Cloud Agent VM). Full command sequence and what each step does: [Manual Bring-Up Guide § 6](Manual%20Bring-Up%20Guide.md#6-phase-3-fixture-host-gate).

## 10. Log ingest gateway (apps outside the cluster)

[ADR 0007](../architecture/adr/0007-central-log-store-and-apps-outside-the-cluster.md) decides this. Apps outside the cluster push OTLP logs to a gateway on the tailnet. Sandbox workloads keep using the shared collector.

### What it is

| Item | Value |
| --- | --- |
| Release | Argo CD Application `observability-otel-log-gateway`, chart `opentelemetry-collector` 0.170.0, release `log-ingest-gateway` |
| Values | [`infra/values/otel-log-gateway.yaml`](../../infra/values/otel-log-gateway.yaml) |
| Image | `otel/opentelemetry-collector-contrib`, the chart's appVersion (0.158.0 for chart 0.170.0) |
| Service | `log-ingest-gateway` in `sandtrap-system`, ClusterIP, port `9318` (the rate limiting proxy; the collector listens on loopback `9319`) |
| Tailnet name and tag | `sandtrap-log-gateway`, `tag:sandtrap-log-gateway` |
| Sender tag | `tag:sandtrap-log-sender` (shared, see `deploy/tailscale/README.md`) |
| Grant | [`deploy/tailscale/log-sender-grant.json`](../../deploy/tailscale/log-sender-grant.json): sender tag to gateway tag, `tcp:9318` only |
| Rate limiter | sidecar `nginxinc/nginx-unprivileged` 1.30.6-alpine3.24, pinned by digest, config in ConfigMap `log-ingest-gateway-ratelimit` (from `extraManifests` in the values) |
| Path | sender, tailnet, operator proxy in namespace `tailscale`, `log-ingest-gateway:9318` (rate limiter), `127.0.0.1:9319` (collector), `http://loki-gateway:80/otlp` |

What it accepts and does:

- One receiver: OTLP/HTTP, on loopback 9319 behind the rate limiter on 9318. No gRPC. One pipeline: logs. The receiver registers `POST /v1/logs` only. Other paths and other methods are rejected. The gateway has no route to Loki's query or delete APIs, and its NetworkPolicy lets it reach only Loki's gateway and DNS.
- Port 9318 is not 4317 or 4318. The sandbox egress policy allows those two ports into `sandtrap-system`, and the gateway must stay outside it. Sandbox pods have no allowed path to 9318, and the gateway NetworkPolicy admits only the `tailscale` namespace.
- It deletes every `sandbox.*` and `platform.*` attribute (this covers `sandbox.id`, `sandbox.owner.id` and `platform.resource.id`) and any `telemetry.origin`, at resource, scope and log record level. Both `.` and `_` spellings are deleted, because Loki turns `.` into `_` in label names. It then sets `telemetry.origin=external` on the resource. `service.name` passes through.
- Limits: 256 KiB per request body (the proxy answers `413` above it, and `max_request_body_size` is the same cap in the collector), `memory_limiter` at 192 MiB inside a 256 Mi container limit, batches of at most 2000 records.
- **Sustained rate limit: 6 requests per minute, burst 6, for all outside senders together.** The collector image has no rate limiting component (checked in the otelcol-contrib 0.158.0 manifest: only `memorylimiter` and `deltatorate` match). A rate limiting nginx sidecar, `ratelimit`, listens on 9318 and forwards to the collector, whose receiver listens on `127.0.0.1:9319` and cannot be reached from outside the pod. Over the budget the proxy answers `429 Too Many Requests` at once, so OTLP SDKs back off and retry. Every request is at most 256 KiB, so at most about 25.6 KiB/s (14.8 GiB over the 7-day retention) is admitted. Senders must batch: see section 10.3.

### Prerequisites and secrets

- The Tailscale Kubernetes Operator is not declared in this repository. As for the health gateway, it is a prerequisite. See `docs/operations/sb-145-health-gateway-handoff.md` section 2b. It must run in namespace `tailscale`, and `tag:k8s-operator` must own `tag:sandtrap-log-gateway`.
- Tailnet credentials live in Infisical. Agents cannot reach it, so these steps are manual. Names proposed here, to be created by the owner:

| Secret name | What it is | Where it comes from | Used by |
| --- | --- | --- | --- |
| `TAILSCALE_OPERATOR_OAUTH_CLIENT_ID`, `TAILSCALE_OPERATOR_OAUTH_CLIENT_SECRET` | OAuth client of the operator | Tailscale admin console, existing if the health gateway uses it | the operator install only |
| `SANDTRAP_LOG_SENDER_TS_AUTHKEY_<APP>` | Tagged, reusable or one-off auth key for one sender's tailnet client, tag `tag:sandtrap-log-sender` | Tailscale admin console, one per sender | that sender only (for example Hydro on Railway, SB-168) |

- The gateway itself holds no secret. No value in this table is stored in the repository, in Linear or in a report.

### 10.1 Rollout

**Merging deploys and publishes the gateway.** The root Application syncs `deploy/argocd/apps` from `master`, and the gateway Service carries `tailscale.com/expose: "true"`. Once the operator creates the proxy, the gateway is on the tailnet. So the tailnet policy must already be in force at the merge. Part A is a prerequisite of the merge, not a step after it.

Run from the repository root. Stop at the first failure and, after the merge, roll back. Record each outcome with a UTC timestamp.

#### Part A. Before the merge (required)

Who and where: a tailnet admin (Owner, Admin or IT admin), in the Tailscale admin console, Access controls page. No cluster access is needed. Do not merge the pull request until A1 to A4 are recorded.

A1. Read the live policy. Look for anything that already lets a source reach `tag:sandtrap-log-gateway` or port 9318, because Tailscale policy is additive and any such rule would let an untagged peer in whatever the new grant says. Check these, as `deploy/tailscale/README.md` lists:

- a tailnet with no `acls` or `grants` section, which Tailscale treats as allow all (see [Access control lists](https://tailscale.com/docs/features/access-control/acls)); the default policy of a new tailnet also allows all devices to talk to each other;
- an `acls` or `grants` rule with `*` or `autogroup:member` as source or destination, or any rule whose destination includes the gateway tag or `tcp:9318`;
- subnet routers and exit nodes that give a peer another path.

Pass: none of these cover the gateway tag. If one does, narrow it before going on, and record what you changed.

A2. Merge `deploy/tailscale/log-sender-grant.json` into a copy of the live policy: its `tagOwners` entries, the one `grants` entry, and the `tests` entries. Add one deny test per real other source, named, so that an untagged peer is checked by name. The `src` of a test is a user (login name, an email address), a group or a tag. Tailscale's policy reference shows only users and tags there, and `autogroup:member` has been reported to fail validation as a test source (the unknown user or host error, [tailscale/tailscale#12370](https://github.com/tailscale/tailscale/issues/12370)), which would block the save. Do not use an autogroup as a test `src`. Use one entry per named member account that has no tag, filled in by the tailnet admin (these are placeholders, the repository holds no real addresses):

```json
{ "src": "<member-1-login>", "proto": "tcp", "deny": ["tag:sandtrap-log-gateway:9318"] },
{ "src": "<member-2-login>", "proto": "tcp", "deny": ["tag:sandtrap-log-gateway:9318"] }
```

and one entry for each other group or tag in use. Choose accounts that stand for the kinds of member the tailnet has (an owner, an admin, an ordinary member). Rules written with `autogroup:member` stay a thing to look for in A1, because they would admit all of those accounts, and these tests are what would catch it.

A3. Validate. Paste the merged policy into the policy editor and save. The tests run on save, and a failing test rejects the update (the editor shows which test failed). Expected result: the save succeeds, which means every test passed:

| Test | Expected |
| --- | --- |
| `tag:sandtrap-log-sender` to `tag:sandtrap-log-gateway:9318` | accept |
| `tag:sandtrap-log-sender` to gateway ports 22, 80, 443, 3100, 4317, 4318, 13133, to the health gateway on 8080 and to `tag:k8s-operator` on 443 and 6443 | deny |
| `tag:k8s-operator` and `tag:sandtrap-health-probe` to the gateway on 9318 | deny |
| each named member account, group and other tag from A2 to the gateway on 9318 | deny |

If you want a check that saves nothing, `POST /api/v2/tailnet/-/acl/validate` takes a full policy (not a patch) and returns the test errors. It needs an API credential from Infisical, so keep it out of shell history. Record the result either way.

A4. Apply the policy. The save in A3 is the apply, so A3 and A4 are one action. Record the policy revision (the editor's version history entry) and `date -u`. The new tags and the grant have no device behind them yet, so applying them changes nothing for any existing device. Confirm that the Access controls page now shows `tag:sandtrap-log-gateway` and `tag:sandtrap-log-sender` under tags, and that `tag:k8s-operator` owns the gateway tag. The operator must already run in namespace `tailscale` (see Prerequisites).

Only now merge. The untagged-peer check against the live gateway is repeated after the merge, in step 5 and 6 of Part B.

#### Part B. After the merge

1. Confirm that Part A was recorded and that its policy revision is still the live one (the editor's version history). If it is not, treat the gateway as exposed and go to the rollback, step 1.
2. Check that the operator runs, and record the commit:

   ```bash
   git rev-parse HEAD
   kubectl -n tailscale get deploy operator
   ```

3. Argo CD syncs the new Application from `master`. Check it:

   ```bash
   kubectl -n argocd get application observability-otel-log-gateway \
     -o jsonpath='{.status.sync.status} {.status.health.status} {.status.sync.revision}{"\n"}'
   kubectl -n sandtrap-system get deploy,pod,svc,networkpolicy -l app.kubernetes.io/instance=log-ingest-gateway
   kubectl -n sandtrap-system logs deployment/log-ingest-gateway --tail=50
   ```

   Pass: `Synced Healthy`, one pod with 2/2 containers Ready (`opentelemetry-collector` and `ratelimit`), one Service port `9318`, one NetworkPolicy, no errors in the log.
4. Check the proxy node. It can take a minute. Record the tailnet name and tag, not keys:

   ```bash
   kubectl -n tailscale get statefulset,pod | grep -i log-ingest
   ```

   Pass: one proxy pod, Ready. In the admin console the device `sandtrap-log-gateway` carries `tag:sandtrap-log-gateway` only. If the tag is wrong, delete the Service and let Argo CD recreate it, because tags apply only when the proxy is created.
5. Enroll one sender device with `tag:sandtrap-log-sender`, from an auth key held in Infisical. Do not paste the key into a shell history or a ticket. Use a second device with no tag, or a different tag, as the negative case.
6. Stage 1 confirmation. Pick a marker, for example `MARK=sb164-$(date -u +%Y%m%dT%H%M%SZ)`. From the tagged peer:

   ```bash
   GW=http://sandtrap-log-gateway:9318
   NOW=$(date +%s)000000000
   push() { # $1 = telemetry.origin to claim
   curl -sS -o /dev/null -w '%{http_code}\n' -X POST "$GW/v1/logs" \
     -H 'Content-Type: application/json' -d '{
     "resourceLogs":[{"resource":{"attributes":[
       {"key":"service.name","value":{"stringValue":"sb164-check"}},
       {"key":"telemetry.origin","value":{"stringValue":"'"$1"'"}},
       {"key":"sandbox.id","value":{"stringValue":"sbx-x"}}]},
       "scopeLogs":[{"logRecords":[{"timeUnixNano":"'"$NOW"'","severityText":"INFO",
         "body":{"stringValue":"'"$MARK-$1"'"},
         "attributes":[{"key":"sandbox_id","value":{"stringValue":"sbx-x"}},
                       {"key":"telemetry_origin","value":{"stringValue":"sandbox"}}]}]}]}]}'
   }
   push external      # a plain push: expect 200
   push sandbox       # a push that claims sandbox: expect 200, stored as external
   # Rejected: expect a 4xx for each, and nothing stored. These six requests in all
   # are within the burst of 7 (section 10.3). If you run this block again, wait
   # 70 seconds first, so the bucket is full.
   curl -sS -o /dev/null -w '%{http_code}\n' "$GW/loki/api/v1/query_range?query=%7Bjob%3D~%22.%2B%22%7D"
   curl -sS -o /dev/null -w '%{http_code}\n' -X POST "$GW/loki/api/v1/delete?query=%7Bjob%3D~%22.%2B%22%7D"
   curl -sS -o /dev/null -w '%{http_code}\n' "$GW/v1/logs"
   curl -sS -o /dev/null -w '%{http_code}\n' -X POST "$GW/v1/traces" -H 'Content-Type: application/json' -d '{}'
   ```

   From the untagged device, the same `push external` must fail to connect or time out (tailnet refusal). Record that it failed, and how.
7. Read the lines back on the host, from the repository root. Use the label names the installed Loki gives. Check `labels` first (section 6). The query selects the probe by its service name and the marker, and does not filter by origin: a copy stored under the wrong origin must reach the check, not be hidden by the selector. The check looks at every log record (`.values`), not only the stream labels, because one stream can hold both records and a labels-only print looks the same for one record and for two:

   ```bash
   kubectl -n sandtrap-system port-forward svc/loki-gateway 3100:80 &
   curl -G -s http://127.0.0.1:3100/loki/api/v1/query_range \
     --data-urlencode 'query={service_name="sb164-check"} |= "'"$MARK"'"' \
     --data-urlencode "start=$(date -u -d '15 minutes ago' +%s%N)" --data-urlencode "end=$(date -u +%s%N)" \
     | jq -r --arg markers "$MARK-external,$MARK-sandbox" -f infra/loggateway-readback.jq
   curl -G -s http://127.0.0.1:3100/loki/api/v1/query_range \
     --data-urlencode 'query={sandbox_id="sbx-x"}' \
     --data-urlencode "start=$(date -u -d '15 minutes ago' +%s%N)" --data-urlencode "end=$(date -u +%s%N)" \
     | jq '.data.result | length'
   ```

   Pass, first command: three lines, the last one `PASS`:

   ```text
   <MARK>-external records=1 external=1 sandbox_id=0 ok
   <MARK>-sandbox records=1 external=1 sandbox_id=0 ok
   PASS
   ```

   Each distinct marker is present, every copy of it, in any stream the query returned, is under `telemetry_origin="external"`, and none has a `sandbox_id`. A second copy of a marker under another origin makes the last line `FAIL`. The marker that claimed `sandbox` must appear here: that is the proof that a spoofed origin was stored as external. `FAIL` on the last line, or `records=0` for either marker, means the push was not stored as required. Pass, second command: `0`. The program is tested against one-record, two-record and mislabelled responses by `internal/loggateway/readback_test.go`. The ADR's `telemetry.origin` label depends on Loki's OTLP label config (PR 61). If the label is absent, say so in the record and read the stream by `service_name` instead.
8. Check that the sandbox path is unaffected: `go run ./cmd/sandtrap platform status` (or the section 5 sample workload) still shows the shared collector healthy.

Evidence to record on the Linear issue (no credentials, no raw logs):

| Item | Record |
| --- | --- |
| Commit and Argo CD revision | SHA, `date -u` |
| Part A (before the merge) | policy revision, test result, `date -u`, and who applied it |
| Steps 3 and 4 | outcome, pod and proxy Ready, UTC time |
| Tagged push, plain and claiming sandbox | HTTP status, UTC time |
| Rejected requests | the four status codes, and that the marker count in Loki did not change |
| Untagged push | refused or timed out, UTC time |
| Read-back | the three output lines of the first query (both markers `records=1 external=1 sandbox_id=0`, then `PASS`), and the second query count |

### 10.2 Rollback

Argo CD runs with `prune: false` and the root Application recreates a deleted Application from `master`. So remove the file from `master` first.

1. Fast stop for outside senders, no cluster change. Revoking an enrollment auth key is not a stop: it only prevents new enrollments. A device that is already enrolled stays authorized after its key expires or is revoked, until its node key expires, and the node keys of tagged devices do not expire by default ([auth keys](https://tailscale.com/docs/features/access-control/auth-keys), [key expiry](https://tailscale.com/docs/features/access-control/key-expiry)). So take access away from the devices, in this order. Who and where: a tailnet admin, in the admin console.

   a. Remove the grant. Access controls page: delete the `grants` entry for `tag:sandtrap-log-sender` to `tag:sandtrap-log-gateway` and the accept test for the sender with it, which would now fail. Keep the deny tests. Save. Record the policy revision and `date -u`. Check that no other rule reaches the gateway (Part A, A1). If one does, step c is the stop.
   b. Revoke the enrollment auth keys on the Keys page, so a removed device cannot enroll again. This comes before c because a device that is removed can be added back without admin approval when device approval is off ([remove a device](https://tailscale.com/docs/features/access-control/device-management/how-to/remove)), and a reusable key would let it.
   c. Remove every sender device: Machines page, the menu next to the device, Remove. A removed device loses its connection to the tailnet immediately. For several devices use the API, `DELETE /api/v2/device/{id}`, with a credential from Infisical.
   d. Confirm. From a device that was a sender, before you removed it if you can, or from one you keep for this: `tailscale ping sandtrap-log-gateway` and `curl -m 5 -sS -o /dev/null -w '%{http_code}\n' -X POST http://sandtrap-log-gateway:9318/v1/logs -H 'Content-Type: application/json' -d '{"resourceLogs":[]}'`. Expected: the curl times out or fails to connect (exit code 28 or 7, no HTTP status), and `tailscale ping` gets no reply. It must not print `200`. Then check that Loki gets nothing new from the senders: the count of `{telemetry_origin="external"}` lines (step 7 of 10.1) stops growing. If a request is still answered, the grant or another rule still allows it, or the device was not removed. Do not go on until it is refused. Record the UTC time and the result.
2. Revert the merge commit that added `deploy/argocd/apps/observability-otel-log-gateway.yaml`, through a pull request, and let it merge. The shared collector, Loki and sandbox policy are not touched by it.
3. Delete the Application and what it created (it has no cascade finalizer):

   ```bash
   kubectl -n argocd delete application observability-otel-log-gateway
   kubectl -n sandtrap-system delete deploy,svc,cm,sa,networkpolicy -l app.kubernetes.io/instance=log-ingest-gateway
   kubectl -n tailscale get statefulset,pod | grep -i log-ingest   # the operator removes its proxy
   ```

4. In the tailnet, finish what step 1 started: confirm the sender devices are removed and their auth keys revoked, then delete the grant's tests and both tagOwners entries (`tag:sandtrap-log-sender`, `tag:sandtrap-log-gateway`). Delete the Infisical secrets for the senders. Confirm again, with the check in step 1d, that a former sender cannot connect.
5. Check that the shared collector still works (section 5 sample workload) and that `kubectl -n sandtrap-system get svc,networkpolicy` shows no `log-ingest-gateway`. Loki keeps the logs already stored until retention removes them. Record revision, outcome and UTC times.

### 10.3 Ingestion budget for outside senders

Why: Loki has one tenant, one shared `ingestion_rate_mb: 4`, and one 40 Gi volume with 7-day retention (`infra/values/loki.yaml`). Without a limit of its own, one authorized sender could use the shared rate and fill the volume that sandbox and platform logs also need. The gateway therefore takes the outside traffic down to a budget sized to the disk, before Loki is reached.

| Setting | Value | Where |
| --- | --- | --- |
| Sustained | 6 requests per minute, one per 10 s (`rate=6r/m`) | `limit_req_zone` in the ConfigMap `log-ingest-gateway-ratelimit`, in `extraManifests` of `infra/values/otel-log-gateway.yaml` |
| Burst | 6 requests, answered at once (`burst=6 nodelay`), so 7 in the first instant | `limit_req` in the same file |
| Request cap | 256 KiB (`client_max_body_size 256k`; the receiver's `max_request_body_size` is 262144, the same) | same file, and the receiver |
| Over the limit | `429` at once (`limit_req_status 429`), `413` above the body cap | same file |

`nodelay` matters. Without it nginx holds excess requests, up to `burst`, and releases them at the sustained rate. That would keep a sender's connection open for up to a minute. With `nodelay` the burst is served at once and everything beyond it fails at once with `429`, while the sustained rate is still one request per 10 s: after the burst, one token returns every 10 s.

Arithmetic (checked):

| Step | Result |
| --- | --- |
| 256 KiB every 10 s | 25.6 KiB/s |
| per day: 25.6 KiB/s x 86,400 s | 2,211,840 KiB = 2.11 GiB |
| per 7 days (`retention_period: 168h`) | 14.77 GiB, about 37% of the 40 Gi volume |
| burst on top, once | 6 extra requests, 1.5 MiB |

For comparison, the first draft (1 request/s of up to 1 MiB) admitted 1 MiB/s, or 590 GiB over 7 days. That did not fit the volume.

What this number is and is not:

- It bounds **admitted bytes**, uncompressed request bodies, in the worst case where every request is full size. It does not bound **stored bytes**. Loki compresses chunks, so stored size is usually smaller. It also adds an index and a write-ahead log, and neither is counted here. Nothing in this repository measured the real stored size.
- It is **shared by all outside senders**. One bucket, because every sender arrives from the tailnet proxy and a per-address bucket would not tell them apart. One chatty app can make another get `429`.
- Retention deletes by age, not by size. The limit is the only thing that keeps outside logs from filling the volume.

Sender contract, what the gateway enforces and what a sender has to do. The gateway enforces the budget: it answers `429` beyond 6 requests per minute (burst 6) and `413` above 256 KiB. The sender is expected to keep inside it:

- export at most once every 10 s, with each request under 256 KiB;
- on `429`, retry with backoff and keep records in a bounded buffer meanwhile, so a long refusal drops the oldest records and does not grow memory;
- never send a request the gateway will answer `413` to. Do not rely on a retry: see below.

**Forwarder settings (SB-169). This is input to SB-169, not verified here.** No collector setting was run against this gateway in this pull request. SB-169 must prove the settings below with a test against this gateway's config (the docker test in `internal/loggateway` is the place to start) before any sender is onboarded: byte-aware batching, aggregate request pacing, and handling of a record that is too large by itself. The facts below come from the OpenTelemetry Collector sources and READMEs at tag v0.158.0 (`processor/batchprocessor/README.md`, `exporter/exporterhelper/README.md`, `exporter/otlphttpexporter/otlp.go`, `config/confighttp/server.go` and its README).

- The `batch` processor does not bound bytes or pace requests. `send_batch_size` and `send_batch_max_size` count spans, metric data points or log records, not bytes, so two 140 KiB records already pass 256 KiB in a two-record batch. `send_batch_size` is a trigger that flushes before `timeout`, so `timeout: 10s` is a latency limit and not a pacing interval. Do not use the batch processor to meet this contract.
- Byte-based sizing exists in the exporter's `sending_queue`. With `sizer: bytes` and a `batch` block, `batch.min_size` and `batch.max_size` are in bytes of serialized data, and `max_size` splits larger data. `batch.flush_timeout` is not a size. It is a duration and needs a unit, for example `10s`; a bare number is not a valid duration. A starting point to test, not a recommendation proven here:

  ```yaml
  exporters:
    otlphttp/gateway:
      endpoint: http://sandtrap-log-gateway:9318
      compression: gzip
      sending_queue:
        enabled: true
        sizer: bytes
        queue_size: 8388608      # bytes held while the gateway refuses, a bound on memory
        num_consumers: 1
        block_on_overflow: false # full queue rejects incoming data instead of blocking the pipeline
        batch:
          sizer: bytes
          min_size: 131072
          max_size: 204800       # 200 KiB, under the 256 KiB cap
          flush_timeout: 10s     # a duration with a unit, not bytes
      retry_on_failure:
        enabled: true
        initial_interval: 5s
        max_interval: 30s
        max_elapsed_time: 300s
  ```

- What these settings do and do not guarantee. `max_size` bounds the serialized (uncompressed protobuf) request, which is what the receiver checks, so 200 KiB leaves about 56 KiB of margin for the encoding overhead the sizer may not count. `flush_timeout` is a maximum wait: a batch is sent when `min_size` is reached or at `flush_timeout`, whichever comes first, so it can send sooner than 10 s, and when data above `max_size` is split the pieces can go out back to back. Nothing here paces requests across the whole forwarder, so these settings **reduce `429`s and do not prevent them**. `num_consumers: 1` limits concurrent sends but still does not space them. The gateway is what enforces the budget.
- How each limit counts a gzip body. nginx `client_max_body_size 256k` counts the body as sent, that is, the compressed bytes. The collector receiver's `max_request_body_size: 262144` is handed to the content decompressor in `confighttp` (`server.go`), so it counts the decompressed body. Both caps are 256 KiB and both apply, so the decompressed protobuf is the one that has to stay under 256 KiB. The OTLP/HTTP exporter compresses with `gzip` by default.
- Responses. The OTLP/HTTP exporter retries `429`, `502`, `503` and `504`, and treats every other status, including `413`, as permanent: that request is dropped and is not split. It honours a `Retry-After` header if the server sends one; this gateway does not send one, so the exporter's own backoff applies (`initial_interval` 5s, `max_interval` 30s, `max_elapsed_time` 300s by default; after that the batch is dropped). A bounded queue (`queue_size`) means a long refusal drops data when it is full, and does not grow memory. In the example, `block_on_overflow: false` is what makes the full queue reject incoming data: the exporter returns an error for the new data and counts it as an enqueue failure, instead of blocking the receiver. With `true` the queue would block the pipeline instead.
- A single record whose size alone exceeds the cap cannot be split by `max_size`. The forwarder must truncate or drop such records before export, and count them.
- What the forwarder should alert on: permanent export errors (a `413` drops that request for good), enqueue failures (the exporterhelper README names `otelcol_exporter_enqueue_failed_*` for data refused by a full queue), batches dropped after `max_elapsed_time`, and a sustained rate of `429` from the gateway (the budget is too small for the sender, or it is not batching). SB-169 must confirm the exact metric names for 0.158.0. Records are lost silently in all of these if nobody looks.

A raw OTLP SDK that exports every second is throttled by design: six requests pass at once and then one every 10 s.

What a maintainer watches: Loki volume usage (`kubectl -n sandtrap-system exec` into the Loki pod and `df -h` on the data path, or the volume metric in Prometheus), and the share of `429`s in the gateway's `ratelimit` log. If outside senders are throttled and the volume has room, raise the budget. Before raising it:

1. Measure the stored size of one week of outside logs, with `du` on the Loki chunks, and the volume's used share, with the current budget running.
2. Raise `rate=`, `client_max_body_size` (and `max_request_body_size`) only so that admitted bytes over 7 days stay well under the volume, with sandbox and platform logs and index included. Recompute the table. The static test `TestSustainedRateLimitIsConfigured` fails if the 7-day admitted volume exceeds half of the volume size (20 GiB).
3. Or enlarge the Loki volume, or add storage protection for sandbox logs, first.

To change it:

1. Edit `rate=`, `burst=` or `client_max_body_size` in `infra/values/otel-log-gateway.yaml`, and the receiver's `max_request_body_size` to match. The docker test `TestDockerGatewayWithRealCollector` asserts the burst, the `429`s beyond it, one more acceptance after about 10 s, the `413`, and that only accepted pushes are forwarded. Update its constants with the values.
2. Merge it through a pull request. Argo CD updates the ConfigMap, but a changed ConfigMap does not restart the pod. Run `kubectl -n sandtrap-system rollout restart deployment/log-ingest-gateway` and check that the pod is 2/2 Ready.

To see it working: `kubectl -n sandtrap-system logs deployment/log-ingest-gateway -c ratelimit --tail=50` shows `limiting requests, excess: ...` at warn level for every refused request. Senders see the `429` in their own export errors.

What it does not do: it does not limit by sender, and it does not bound the records per request, only the bytes. Loki's `ingestion_rate_mb` stays as the last backstop for the rate.
