# Sandbox Platform — Implementation Roadmap

This roadmap supersedes the earlier single-stream implementation plan. It makes the database a prerequisite workstream, treats InfraBuilder as a source of reusable scaffolds and disposable fixtures, and records the maintainer-owned mock-app image discovery task.

## Phase 0 — Database Foundation (blocker)

**Goal:** establish PostgreSQL as a reliable platform metadata system of record before the control plane is connected to it.

1. Create ADR 0002 for PostgreSQL delivery, access, backup/restore, migrations, and retention. Use `C:\Users\bulme\infrabuilder\scaffolds\postgres` as a design input for the Helm release and database variables.
2. Define the platform database boundary:
   - database name: `sandtrap_control`;
   - migration role: schema creation and migration execution only;
   - controller role: least-privilege read/write access to platform tables, with no schema changes;
   - no raw logs, traces, or metrics in PostgreSQL.
3. Replace the current administrator-password-only deployment with separate Kubernetes secrets for the migration role and controller role. Secrets are created outside OpenTofu state and injected only into the matching Job or Deployment.
4. Add a versioned migration runner Job and `schema_migrations` tracking; remove manual `psql` migration execution from the normal bootstrap path.
5. Adapt—not copy—the InfraBuilder PostgreSQL scaffold: its current `values.yaml.tpl` disables persistence and accepts plaintext Terraform password values, both of which conflict with Sandtrap's local-volume and secret-outside-state requirements.
6. Configure PostgreSQL local persistence, a 20 GiB initial volume, and a host-backup/restore drill. The exit criterion is a restored database with a verified schema and controller-role connection.

**Gate:** do not describe the control plane as operational or deploy a controller with database credentials until the migration job, roles, and restore drill succeed.

## Phase 1 — Host and Observability Foundation

**Goal:** create the single-node K3s baseline without coupling it to unfinished control-plane code.

1. Complete the Ubuntu toolchain installation and run the host preflight.
2. Use OpenTofu to install K3s-local PostgreSQL, Loki, Tempo, Prometheus, and the OTel Collector.
3. Validate local persistent volumes, seven-day telemetry retention, backup coverage of `/var/lib/rancher/k3s`, and direct maintainer-only backend access.
4. Verify OTel gateway enrichment: platform signals receive `telemetry.origin=platform`; workload signals receive `telemetry.origin=sandbox` plus trusted Kubernetes-derived sandbox identifiers.

**Gate:** an instrumented fixture must produce a log, metric, and trace that can be located through bounded maintainer queries.

## Phase 2 — Control Plane and Sandbox Lifecycle

**Goal:** convert the current Go contracts into an operable platform service.

1. Implement PostgreSQL repository adapters for sandbox, resource, lifecycle-operation, event, and telemetry-reference records.
2. Implement Kubernetes adapters that create and delete a namespace, service account, resource quota, default-deny policy, and required telemetry/DNS egress rules per sandbox.
3. Wire CLI commands to the controller API: create, inspect, list, destroy, and scoped telemetry query.
4. Run the expiry controller every five minutes. It must claim an idempotent expiry operation, delete namespace-owned resources, record the lifecycle event, and preserve metadata/telemetry for seven days.
5. Restrict direct Loki, Tempo, and Prometheus access to maintainers; expose only metadata-authorized, sandbox-scoped queries through the CLI.

**Gate:** two owners can create isolated sandboxes, cannot retrieve each other’s telemetry, and one idle sandbox tears down without deleting its retained record.

## Phase 3 — Mock Infrastructure Fixtures

**Goal:** make repeatable, telemetry-rich mock environments easy to launch without admitting arbitrary infrastructure.

Use `C:\Users\bulme\infrabuilder` as the scaffolding solution. Its `sample-app`, `scaffolds\k3`, and local-service CLI provide the source material for fixture generation; its PostgreSQL scaffold supports the separate database track.

1. Generate or copy the InfraBuilder sample-app into a Sandtrap-owned fixture directory; do not reuse its Terraform state, k3d context, ingress, ArgoCD configuration, `.env.local`, or any generated state.
2. Add OTel SDK/exporter configuration and a synthetic request mode to the copied fixture.
3. Adapt InfraBuilder's K3 templates from k3d-specific deployment assumptions to the Sandtrap namespace, quota, NetworkPolicy, and OTel contract. Build the fixture as a locally imported K3s image with a pinned version/digest and deploy it through the Sandtrap resource contract, not InfraBuilder's original Terraform deployment.
4. Add a second fixture only after the first validates the contract: a dependency emulator or synthetic worker that exercises logs, metrics, traces, and bounded failure behavior.
5. Record each fixture as a supported catalog resource with inputs, limits, telemetry attributes, lifecycle behavior, and teardown ownership.

**Gate:** the fixture can be provisioned, emit correlated telemetry, be destroyed idempotently, and be recreated from its declared specification.

## Maintainer Task — Discover Mock Application Base Images

**Owner:** maintainer

Find and evaluate candidates for three deliberately small base-image categories:

- HTTP/API mock with health and readiness endpoints;
- dependency/service emulator suitable for controlled failure scenarios;
- synthetic workload emitter.

For each candidate, record image name and immutable digest, license, supported CPU architecture, compressed size, default user, health endpoint, configurable ports/environment, telemetry support, maintenance activity, known credentials/defaults, and local-import compatibility with K3s.

Select only images that run without privileged mode, do not require production credentials, have bounded resource needs, and can be instrumented or wrapped with OTel. Do not add a candidate to the catalog until it passes the Phase 3 isolation and teardown checks.

## Sequencing Summary

```text
Database foundation
        ↓
Host + observability baseline
        ↓
Control-plane adapters + lifecycle
        ↓
Mock infrastructure fixtures
        ↓
Curated mock-app image catalog
```

The database track is intentionally first: it is the prerequisite for reliable ownership, idempotency, lifecycle history, telemetry authorization, and a future CMDB projection.
