# Sandtrap Dependency Emulator Fixture

Phase 3 second fixture: a bounded non-root dependency/service mock for controlled latency and failure scenarios. It exports correlated OTLP logs, metrics, and traces through the sandbox collector ingress. Drafted in parallel with the `http_api_fixture` host gate; host validation of this kind remains after the first fixture gate.

## HTTP interfaces

| Interface | Behavior |
| --- | --- |
| `GET /healthz` | Liveness-only response: `200 {"status":"healthy"}`. |
| `GET /readyz` | Returns `200` while the process accepts calls and `503` during shutdown. |
| `GET /v1/dependency/call` | Performs one successful dependency call and returns its `call_id`. |
| `GET /v1/dependency/call?fail=true` | Produces a controlled `503 dependency_unavailable` for observability testing. |

Pass `X-Request-ID` to supply a correlation identifier. Otherwise, the fixture generates one. Each call produces the `fixture.dependency.call` span, `sandtrap.fixture.dependency.calls` counter, `sandtrap.fixture.dependency.duration` histogram, and a correlated OTLP log record.

Optional environment inputs:

| Variable | Behavior |
| --- | --- |
| `SYNTHETIC_INTERVAL` | Continuous successful calls when set to a duration ≥ 1s. |
| `LATENCY_MS` | Injected delay before responding (0–5000). |
| `FAILURE_RATE` | Deterministic failure percentage (0–100) derived from the call id. |

## Run locally

```bash
cd fixtures/dependency-emulator
go test ./...
go run .
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS -H 'X-Request-ID: dep-1' http://127.0.0.1:8080/v1/dependency/call
curl -i 'http://127.0.0.1:8080/v1/dependency/call?fail=true'
```

## Build and load into local K3s

```bash
docker build -t sandtrap/dependency-emulator:0.1.0 fixtures/dependency-emulator
docker save sandtrap/dependency-emulator:0.1.0 | sudo k3s ctr images import -
```

Or via maintainer ops:

```bash
go run ./cmd/sandtrap-ops fixture prepare --kind dependency_emulator
```

## Catalog entry

[`catalog.json`](catalog.json) is the finite resource-type contract (kind `dependency_emulator`). Leave `image.digest` empty until a content digest is recorded; set `SANDTRAP_CATALOG_DIGEST_dependency_emulator` on the controller after import.

```bash
go run ./cmd/sandtrap resource create --sandbox "$SANDBOX_ID" --kind dependency_emulator
```

Teardown is sandbox destroy or idle expiry (namespace delete).
