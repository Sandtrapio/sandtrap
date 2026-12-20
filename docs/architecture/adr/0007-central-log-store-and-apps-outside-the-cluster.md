# ADR 0007: Central Log Store and Apps Outside the Cluster

- Status: Accepted
- Date: 2026-12-12
- Related: [SB-163](https://linear.app/stbulmer/issue/SB-163/sandtrap-adr-0007-central-log-store-and-apps-outside-the-cluster), [ADR 0001](0001-single-node-infrastructure-and-telemetry.md), [ADR 0006](0006-private-railway-health-probes.md), Linear project "Telemetry overhaul"

## Context and problem statement

Sandtrap runs a shared OpenTelemetry Collector for services on its cluster. Hydro Image Analyzer is the first real app that runs elsewhere, on Railway with a Raspberry Pi job, and it should take part in the platform after the fact. Logs are the signal that matters first.

Where do logs from the cluster and from Hydro end up so they can be read in one place, and how does an app outside the cluster get its logs there?

What exists at the evaluated revision:

| Piece | State |
| --- | --- |
| Cluster collector | Deployed by Argo CD. A sandbox receiver on 4317/4318 and a platform receiver on 14317/14318 with a bearer token. Logs go to Loki. [Collector values](../../../infra/values/otel-collector.yaml) |
| Cluster Loki | Single binary, 40 Gi local volume, 7-day retention, one tenant. [Loki values](../../../infra/values/loki.yaml) |
| Workload wiring | The controller injects `OTEL_SERVICE_NAME`, `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_PROTOCOL` into fixture Deployments. [Fixture Deployment](../../../internal/kubernetes/fixture.go) |
| Sandbox egress | Sandbox namespaces may reach DNS and the collector only. [Namespace policy](../../../internal/kubernetes/adapter.go) |
| Private path | [ADR 0006](0006-private-railway-health-probes.md) chose Tailscale for Railway-to-K3s traffic. Its health gateway is in the repository; its live proof is still open. |
| Hydro | Writes JSON logs to stdout for Railway. It has no OpenTelemetry. |

Two points of scope shape the decision:

- **[ADR 0001](0001-single-node-infrastructure-and-telemetry.md) is about the cluster.** Its rule that the collector is the only supported ingestion path applies to services on the cluster. An app outside the cluster is a different use case, not an exception to that rule.
- **The runbook's rule against exposing backend Services means no public exposure and no shared credentials.** A narrow gateway on the private tailnet is consistent with it.

One risk is carried into this decision. The cluster log path is not yet proven end to end: the repository uses two names for the collector Service, and scoped log queries select on Loki labels that the Loki values do not configure. Both are found by reading the files and are not confirmed on the host. Stage 0 below resolves them first.

## Decision drivers

- One place to read logs from the cluster and from apps outside it.
- Build on the Sandtrap platform and on the Tailscale decision already made.
- No public endpoint on the Sandtrap host.
- Keep per-sandbox scoping intact. An outside app must not be able to read or forge sandbox logs.
- Little to operate for one person.

## Considered options

1. The cluster's Loki is the central log store. Outside apps push logs through a private tailnet gateway.
2. A hosted log store outside the cluster. The collector forwards a copy, and outside apps write to it directly.
3. A self-hosted log store outside the cluster, for example on Railway beside Hydro.
4. Move Hydro onto the cluster.

## Decision outcome

Chosen option: **option 1**. It keeps one store and one query language, keeps logs on the owner's host, and reuses the collector, Loki and the Tailscale path that already exist.

```text
sandbox workloads ──► shared collector ───────────┐
(fixtures, generated services)                    ├──► cluster Loki (central log store)
Hydro on Railway ──tailnet──► log ingest gateway ─┘
```

- **Cluster services** use the shared collector. It remains their only supported path. This covers fixtures today and infrabuilder-generated services later.
- **Apps outside the cluster** do not use the shared collector. They push logs over OTLP to a log ingest gateway in `sandtrap-system`. The Tailscale Kubernetes Operator publishes that gateway to the tailnet, as it does the health gateway in ADR 0006.
- **The gateway accepts log pushes only.** The gateway rejects every other method and path, including Loki's query and delete APIs. Loki, the collector and the Kubernetes API stay internal. [See docs in private repo](https://github.com/stbulmer/sbade/blob/main/SECURITY_BOUNDARIES.md#sandtrap-security-boundaries).
- **The gateway marks outside logs.** It sets `telemetry.origin=external` and removes `sandbox.id`, whatever the sender set. `service.name` identifies the app. This adds a third origin beside `platform` and `sandbox`.
- **Tailnet identity limits who can push.** Outside senders carry a tag, and the tailnet grant allows that tag to reach the gateway port only.
- **Secrets live in Infisical.** This covers the tailnet credentials for the gateway and for each sender. No secret values go in this repository or in Linear.
- **Logs first.** Traces and metrics for outside apps are deferred. Swarm is out of scope.

### Stages

| Stage | Outcome |
| --- | --- |
| 0 | The cluster collector is proven on the host to carry logs, metrics and traces. |
| 1 | The log ingest gateway is live on the tailnet. |
| 2 | Hydro's logs arrive in the central log store. |
| 3 | infrabuilder-generated services run on Sandtrap and log through the collector. |

### Consequences

- Good: logs from the cluster and from outside apps are in one store, on the owner's host.
- Good: no public endpoint is added, and Loki is reachable from outside only through a push-only gateway.
- Good: sandbox workloads are unaffected. Their egress policy and the collector's sandbox pipeline do not change.
- Bad: an outside app's log history lives on a single-node, non-HA host. Logs sent while the host is down are lost once the sender's buffer fills. A cluster rebuild loses history unless the Loki volume is restored.
- Bad: 7 days on a 40 Gi volume was sized for short-lived sandboxes. Outside apps share that retention and that disk until the owner decides otherwise.
- Bad: each outside app depends on a tailnet client in or beside its own runtime.
- Bad: Infisical is new for this repository. Agents cannot reach it, so secret steps stay manual.
- Neutral: outside logs are not owner-scoped. `sandtrap telemetry query` covers sandboxes only, so reading `telemetry.origin=external` logs is a maintainer task until a later decision.

### Confirmation

- **Stage 0.** A smoke check sends a marked log line, metric and span through the sandbox receiver and reads each one back with the scoped queries. It passes again after a collector restart.
- **Stage 1.** A tagged tailnet peer can push a marked log line, and it is stored with `telemetry.origin=external`. A query or delete through the gateway is rejected. A push from an untagged device is refused. A push that claims `telemetry.origin=sandbox` is stored as `external`.
- **Stage 2.** A request to Hydro produces a log line in the central log store and in Railway's log view. Hydro keeps serving requests while the Sandtrap host is down.
- **Stage 3.** A generated service's log line is returned by a scoped query, and another sandbox cannot read it.

Record UTC timestamps, revisions and outcomes on the Linear issue for each stage. Record no credentials and no raw logs.

## Pros and cons of the options

### Option 1: cluster Loki through a private tailnet gateway

- Good: one store and one query language.
- Good: reuses the collector, Loki and the Tailscale path.
- Good: logs stay on the owner's host.
- Bad: the store shares the availability and the retention of a disposable single-node platform.

### Option 2: hosted log store

- Good: survives a cluster rebuild, needs outbound traffic only, and adds nothing to run.
- Bad: logs leave the owner's machines and are subject to a provider's plan limits.
- Bad: adds a second log store beside the cluster's Loki.

### Option 3: self-hosted log store outside the cluster

- Good: survives a cluster rebuild with data under the owner's control.
- Bad: adds a service, a volume and an authenticated endpoint to maintain, and a running cost.

### Option 4: move Hydro onto the cluster

- Good: one collector path for everything.
- Bad: puts a real app, its PostgreSQL and its bucket on a platform built for short-lived namespaces.
- Bad: Hydro needs a public endpoint, which the sandbox network policy denies.

## Open questions

These are the owner's to decide. None blocks Stage 0.

- **Retention and disk for outside apps.** Keep 7 days and 40 Gi for everything, or give outside logs a longer period and a larger volume.
- **Gateway implementation.** A small reverse proxy in front of Loki, or a second collector instance with only a logs pipeline. The second can stamp attributes and limit rates with existing processors.
- **How Hydro reaches the tailnet.** In-process, a separate forwarder service on Railway, or a userspace client beside Hydro. Tracked in SB-168.
