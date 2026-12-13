# Sandtrap HTTP/API Fixture

This Sandtrap-owned fixture adapts InfraBuilder's sample manifest constraints without copying its Terraform state, k3d context, ingress, ArgoCD configuration, or environment files. It runs as a bounded non-root workload and exports correlated OTLP logs, metrics, and traces through the sandbox collector ingress.

## HTTP interfaces

| Interface | Behavior |
| --- | --- |
| `GET /healthz` | Liveness-only response: `200 {"status":"healthy"}`. |
| `GET /readyz` | Returns `200` while the process accepts work and `503` during shutdown. |
| `GET /api/work` | Performs one successful synthetic operation and returns its `request_id`. |
| `GET /api/work?fail=true` | Produces a controlled failure with status `503` for observability testing. |

Pass `X-Request-ID` to supply a correlation identifier. Otherwise, the fixture generates one. Each work request produces the `fixture.work` span, `sandtrap.fixture.requests` counter, `sandtrap.fixture.request.duration` histogram, and a correlated OTLP log record.

## Run locally

Go 1.27 or later is required. The default OTLP endpoint is `http://127.0.0.1:4318`; exporter retries do not prevent the HTTP server from running when no local collector exists.

```bash
cd fixtures/http-api
go test ./...
go run .
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS -H 'X-Request-ID: example-1' http://127.0.0.1:8080/api/work
curl -i 'http://127.0.0.1:8080/api/work?fail=true'
```

Set `SYNTHETIC_INTERVAL=30s` to emit successful work continuously. Values below one second are rejected. `HTTP_ADDRESS` changes the listen address, and the standard `OTEL_EXPORTER_OTLP_*` variables configure export.

## Build and load into local K3s

```bash
docker build -t sandtrap/http-api-fixture:0.1.0 fixtures/http-api
docker save sandtrap/http-api-fixture:0.1.0 | sudo k3s ctr images import -
```

The manifest deliberately contains no Namespace, ingress, credentials, persistent storage, or NetworkPolicy. Apply it only to a platform-created sandbox namespace after that namespace has the Phase 2 quota, default-deny policy, and explicit collector egress rule:

```bash
export SANDBOX_NAMESPACE='REPLACE_WITH_PLATFORM_NAMESPACE'
kubectl -n "$SANDBOX_NAMESPACE" apply -k fixtures/http-api/k8s
kubectl -n "$SANDBOX_NAMESPACE" rollout status deployment/sandtrap-http-fixture --timeout=2m
```

Direct application is a maintainer development path, not the final resource contract.

## Catalog entry

[`catalog.json`](catalog.json) is the finite resource-type contract for this fixture (kind `http_api_fixture`). It records inputs, CPU/memory limits, the OTLP telemetry surface (`fixture.kind`, `fixture.work`, `sandtrap.fixture.*`), lifecycle ownership, and `admission.require_digest=true`.

- **Local maintainer path:** build/import `sandtrap/http-api-fixture:0.1.0` (tag + `imagePullPolicy: Never`) as above.
- **Controller admission:** the controller rewrites the image to `repository@sha256:…` from `catalog.json` (never a mutable tag). `image.digest` is recorded in this file for the published catalog; override with `SANDTRAP_CATALOG_DIGEST_http_api_fixture` on the controller only when rebuilding the fixture before republishing the controller image.

Provision through the control plane:

```bash
go run ./cmd/sandtrap resource create --sandbox "$SANDBOX_ID" --kind http_api_fixture
```

Platform-created ResourceQuota / NetworkPolicy come from sandbox create. Teardown is sandbox destroy or idle expiry (namespace delete).

## Run the Hydro health probe from a sandbox

Use the rebuilt fixture image in the designated Sandtrap workload. With the
workload-scoped egress policy and HTTP CONNECT proxy approved in
[ADR 0006](../../docs/architecture/adr/0006-private-railway-health-probes.md), run this from
the operator shell:

```bash
kubectl -n "$SANDBOX_NAMESPACE" exec "$FIXTURE_POD" -c http-api -- \
  /http-api-fixture probe-hydro-health --proxy "$EGRESS_PROXY_URL"
```

Set `EGRESS_PROXY_URL` to the approved proxy's credential-free `http://host:port`
URL. The command sends a single HTTPS GET to Hydro's fixed `/healthz` URL with a
10-second timeout, certificate verification, and redirects disabled. It prints
one JSON result with a UTC timestamp and destination. HTTP 200 with
`{"status":"ok"}` exits successfully. Other responses or connection failures
exit nonzero. Record the namespace and pod alongside the result for
[SB-144](https://linear.app/stbulmer/issue/SB-144/prove-a-sandtrap-workload-can-reach-hydro-health-on-railway).
