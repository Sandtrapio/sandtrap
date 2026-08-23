# ADR 0002: PostgreSQL Delivery, Access, Migrations, and Recovery

- Status: Accepted for v1 single-node delivery
- Date: 2026-08-21
- Acceptance evidence: local database/recovery gates passed 2026-08-22; backup Job selector labels and `go run ./cmd/sandtrap-ops image import` complete the live backup-status rollout path (2026-08-23)
- Supersedes: the administrator/application-role migration procedure in the initial bootstrap implementation
- Related: [ADR 0001](0001-single-node-infrastructure-and-telemetry.md)

## Context

ADR 0001 selects PostgreSQL as Sandtrap's transactional metadata system of record. The initial implementation proves that CloudNativePG, persistent local storage, schema tracking, controller connectivity, and lifecycle persistence work on the single-node K3s host. It does not yet establish the final security and operational boundary:

- CloudNativePG initializes `sandtrap_control` with `sandtrap_controller` as its owner.
- Before this decision, the bootstrap script used the generated application owner credential to execute schema changes.
- The controller URL is derived from that same credential.
- Migrations execute imperatively through `kubectl exec` instead of a versioned Kubernetes Job.
- Host-backup confirmation exists, but repeatable database restore evidence is not recorded.

The bullets above describe the pre-decision baseline. Role separation,
checksum-ledger adoption, scheduled logical backup, and disposable restore
evidence are now implemented; remaining acceptance work is tracked above.
That arrangement is acceptable only as a foundation checkpoint. The controller now performs lifecycle writes on behalf of API clients, so its runtime identity must not be capable of modifying schemas, roles, or databases. Migration execution and recovery must also become repeatable before the platform is described as ready for delegated use.

This ADR is normative: **MUST**, **MUST NOT**, **SHOULD**, and **MAY** describe implementation requirements.

## Decision

### 1. Delivery topology

Sandtrap MUST continue to run PostgreSQL 17 through CloudNativePG in `sandtrap-system` for the single-node v1 platform.

- Cluster name: `sandtrap-postgresql`.
- Database name: `sandtrap_control`.
- Mode: one PostgreSQL instance, non-HA.
- Storage: K3s `local-path`, initially 20 GiB.
- Database traffic MUST remain cluster-internal; no Ingress, NodePort, or public listener is permitted.
- PostgreSQL major, operator chart, cluster chart, and image versions MUST remain pinned in source.
- OpenTofu MAY manage the operator, cluster specification, storage, and non-secret configuration. It MUST NOT receive database passwords or render them into state.

The InfraBuilder PostgreSQL scaffold MAY supply structural ideas for chart variables and generated configuration, but it MUST be adapted rather than copied. In particular, Sandtrap MUST NOT inherit disabled persistence, plaintext Terraform password inputs, generated Terraform state, or deployment assumptions outside the dedicated K3s host.

PostgreSQL remains the system of record for actors, sandboxes, resource inventory and relationships, lifecycle operations and events, external-integration usage metadata, and telemetry references. Raw log bodies, metric samples, and trace spans MUST NOT be stored in PostgreSQL.

### 2. Ownership and database roles

The implementation MUST separate schema authority from runtime data access.

| Identity | Login | Purpose | Required privileges | Forbidden privileges |
| --- | --- | --- | --- | --- |
| CloudNativePG bootstrap/superuser | Operator-controlled | Cluster creation and emergency recovery | Operator-required administration | Routine migrations and controller traffic |
| `sandtrap_migrator` | Yes, Job only | Own schema objects and execute checked-in migrations | `CONNECT`, schema ownership/`CREATE`, table/index/sequence DDL, migration ledger writes | Controller runtime use |
| `sandtrap_controller` | Yes, Deployment only | Read and mutate platform metadata | `CONNECT`, `USAGE` on the application schema, bounded table DML, required sequence usage | Database/schema/role creation, object ownership, `ALTER`, `DROP`, extension management, superuser/bypass-RLS/replication |
| `sandtrap_backup` | Yes, backup Job only | Produce database-consistent logical backups | `CONNECT`, schema `USAGE`, read-only access to application tables and sequences | DML, DDL, role administration, controller or migration use |

The migration role MUST own `schema_migrations` and all application objects. The controller MUST NOT own the database or application schema.

The implementation MUST revoke default creation rights that would let ordinary roles create objects in `public`. Migrations MUST establish current and future controller grants, equivalent to:

```sql
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO sandtrap_controller;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO sandtrap_controller;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO sandtrap_controller;

ALTER DEFAULT PRIVILEGES FOR ROLE sandtrap_migrator IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sandtrap_controller;
ALTER DEFAULT PRIVILEGES FOR ROLE sandtrap_migrator IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO sandtrap_controller;
```

Equivalent current and default read-only grants MUST be established for `sandtrap_backup`. The backup role MUST NOT receive `INSERT`, `UPDATE`, `DELETE`, `CREATE`, object ownership, or role-administration privileges.

If later tables contain fields the controller should not update, a migration MUST replace broad table DML with table- or column-specific grants. The controller role MUST be tested negatively: `CREATE TABLE`, `ALTER TABLE`, `DROP TABLE`, `CREATE ROLE`, and cross-database access must fail.

### 3. Secrets and credential lifecycle

Migration and controller credentials MUST be independent Kubernetes Secrets created outside OpenTofu state.

- A migration Secret MUST be readable only by the migration Job.
- `sandtrap-controller-database` MUST be readable only by the controller pod and contain only the controller connection material.
- A backup Secret MUST be readable only by the backup Job and contain only the backup-role connection material.
- The controller Deployment MUST never receive the migration or bootstrap credential.
- Migration pods MUST never receive the controller credential.
- Passwords and database URLs MUST NOT appear in command arguments, checked-in files, generated `*.tfvars`, OpenTofu plan/state, logs, events, status APIs, or lifecycle error messages.
- Secret values SHOULD be generated with `go run ./cmd/sandtrap-ops secrets gen-password` or an equivalent cryptographically secure generator and passed without shell-history exposure. Do not add new Bash password helpers; see [ADR 0003](0003-migrate-ops-scripts-to-go.md).
- Secret manifests containing values MUST NOT be written to the repository or a general-purpose temporary directory.

Credential rotation MUST support overlap: create or update the database role password, update the matching Kubernetes Secret, roll the consumer, verify connectivity, and only then invalidate the prior credential. Controller and migration credentials MUST rotate independently.

The normal bootstrap path MUST reuse existing Secrets rather than silently replacing credentials. Missing required Secrets MUST stop before infrastructure mutation and print recovery guidance without printing secret content.

### 4. Versioned migration Job

Normal bootstrap MUST NOT execute migrations with interactive `kubectl exec` or with controller credentials. It MUST create a bounded Kubernetes Job using the migration Secret.

The migration implementation MUST satisfy all of the following:

1. Migration files remain append-only under `migrations/` and use sortable identifiers such as `0001_platform_metadata.sql`.
2. The runner image or immutable ConfigMap content is versioned from the checked-in migration files. A content checksum MUST change the Job identity or pod template whenever migration content changes.
3. The Job runs as a non-root user, disables service-account token mounting unless Kubernetes API access is required, uses a read-only root filesystem where supported, and has CPU/memory limits plus an active deadline.
4. The runner uses `psql` with `ON_ERROR_STOP=1` and obtains a PostgreSQL advisory lock before examining or changing migration state.
5. `schema_migrations` is the authoritative ledger. Each migration and its ledger insertion MUST commit in the same database transaction.
6. An already-recorded migration is skipped. A recorded identifier whose checked-in checksum differs MUST fail; applied migration files are immutable.
7. Only one migration Job may hold the advisory lock. A second runner waits within a bounded timeout or fails without applying concurrent DDL.
8. Job logs may contain migration identifiers and sanitized PostgreSQL error classes, but MUST NOT contain SQL connection strings, passwords, Secret values, or arbitrary database row contents.

The deployment sequence MUST be:

```text
CloudNativePG ready
        ↓
migration Secret and role verified
        ↓
versioned migration Job succeeds
        ↓
controller-role privilege checks succeed
        ↓
controller Deployment rolls out
        ↓
/readyz and platform status pass
```

If the migration Job fails, bootstrap MUST stop and leave the existing controller version unchanged. Sandtrap will not implement automatic down-migrations. Recovery is a corrected forward migration or restoration from a verified backup.

### 5. Transaction and idempotency requirements

PostgreSQL remains authoritative when Kubernetes and database state temporarily diverge.

- A lifecycle operation MUST claim its idempotency key in PostgreSQL before mutating Kubernetes.
- Final sandbox state, operation completion, and the corresponding lifecycle event SHOULD commit atomically.
- Retrying a successful idempotency key MUST return the retained result without repeating non-idempotent work.
- A failed operation remains inspectable. Retrying after correction uses a new idempotency key unless the original operation is still `running` and explicitly resumable.
- Namespace deletion MUST NOT delete the sandbox, operation, event, resource-history, or telemetry-reference records.
- Database/schema unavailability makes `/readyz` return `503`, but `/healthz` and the detailed diagnostic endpoint remain available.

Database errors returned to API clients MUST be generic. Logs and persisted operation diagnostics MUST be bounded and sanitized; they MUST NOT contain SQL text with values, credentials, database URLs, or Secret contents.

### 6. Backup, recovery, and evidence

Backing up the live K3s storage directory alone is not sufficient proof of PostgreSQL recoverability. Sandtrap MUST combine the existing host backup with a database-consistent backup artifact or a CloudNativePG-supported physical backup method that is compatible with local storage.

For the v1 single-node implementation:

- A logical custom-format backup (`pg_dump --format=custom`) of `sandtrap_control` SHOULD run at least daily under a dedicated backup identity with read-only access.
- Backup output MUST be written to a dedicated path or volume covered by the host backup process, not only to the live PostgreSQL data volume.
- At least seven successful daily restore points SHOULD be retained. The effective recovery-point objective is therefore no worse than 24 hours when the host backup also succeeds.
- Backup jobs MUST emit success/failure metadata without printing row data or credentials.
- Bootstrap MUST continue to require explicit confirmation that `/var/lib/rancher/k3s` and the database-backup destination are protected.

A backup is not accepted until a restore drill succeeds on a disposable target using the same PostgreSQL major version. The drill MUST verify:

1. The database restores into an empty target without using the controller role.
2. `schema_migrations` contains every expected migration exactly once.
3. Representative actors, sandboxes, lifecycle operations/events, resources, and telemetry references can be queried.
4. Foreign keys and key indexes exist.
5. The controller role can connect and perform required DML.
6. The controller role cannot perform schema DDL or role administration.
7. A controller using the restored database passes PostgreSQL and schema readiness checks.

Each drill MUST record date, source backup identifier/time, target, PostgreSQL version, migration set, verification results, recovery duration, operator, and cleanup confirmation under `docs/operations/postgres-restore-drills/`. Evidence MUST omit credentials and database row contents.

The initial target is a best-effort recovery-time objective of four hours on the dedicated host. Failure to meet it does not imply high availability; it triggers a documented remediation before delegated platform use.

### 7. Retention and deletion

Torn-down sandbox metadata, lifecycle history, resource history, and telemetry references MUST remain queryable for at least seven days after `torn_down_at`. Compute deletion and database retention are separate operations.

- Foreign keys remain restrictive; namespace teardown MUST NOT cascade into metadata deletion.
- A future retention worker MAY purge eligible records only in dependency-safe batches and only after their referenced telemetry retention has elapsed.
- The retention worker MUST emit a platform log/metric summarizing each purge and support a dry-run mode before deletion is enabled.
- Manual deletion from PostgreSQL is an emergency maintainer procedure, not the normal lifecycle path.
- Backup retention is independent from live-record retention. Recovery documentation must explain that an older backup can contain records already purged from the live database.

### 8. Monitoring and failure response

Platform status and Prometheus checks MUST distinguish:

- PostgreSQL network/authentication failure;
- database connection exhaustion or timeout;
- missing `schema_migrations`;
- missing or unexpected migration identifiers;
- failed/stalled migration Job;
- failed or stale backup;
- controller-role privilege regression.

PostgreSQL connection and schema failures are readiness-critical. Backup age and restore-drill age are degraded operational conditions until an explicit policy promotes them to critical alerts.

Operators MUST NOT repair migration history by deleting or editing `schema_migrations` rows. The supported response is to diagnose the failed Job, correct the forward migration or configuration, and rerun with the same immutable migration content.

## Implementation sequence

Implementation must proceed in stages so the working controller is not given broader credentials during transition:

1. Add role/bootstrap SQL and create independent migration/controller Secrets outside OpenTofu state.
2. Change CloudNativePG initialization so the controller is not database/schema owner.
3. Add the migration runner, checksum ledger support, advisory lock, Job manifest, security context, timeouts, and tests.
4. Grant and negatively test the controller role, then update `sandtrap-controller-database` and roll the controller.
5. Remove migration SQL and application-owner credential extraction from bootstrap (now `sandtrap-ops bootstrap`; former `bootstrap-control-plane.sh` retired in ADR 0003 Phase 6).
6. Add consistent backup automation and record the first disposable restore drill.
7. Update platform status/runbook checks and mark this ADR Accepted only after all acceptance criteria pass. **Done** for v1: status probe, labeled backup Jobs, import script, runbook/README, and restore-drill evidence.

During transition, the existing owner credential MUST NOT be broadened or exposed to additional workloads. If controller cutover fails, roll back the controller Secret and Deployment to the last working credential while preserving the new migration role and migration ledger for diagnosis.

## Acceptance criteria

This ADR moved from Proposed to Accepted for v1 single-node delivery when all of the following were demonstrated:

- OpenTofu state contains no database password, URI, or rendered Secret value.
- Migration and controller pods receive different credentials.
- A fresh cluster reaches the expected schema using only the migration Job.
- Rerunning the same migration Job changes no schema or ledger rows.
- Tampered content for an applied migration is rejected.
- Two migration runners cannot apply DDL concurrently.
- The controller can execute every repository adapter operation.
- The controller fails all prohibited DDL/role operations.
- A failed migration prevents controller rollout without harming the prior working deployment.
- PostgreSQL failure produces `/readyz` `503` while `/healthz` remains `200`.
- A disposable restore drill meets the verification checklist and records sanitized evidence.
- Bootstrap and runbook procedures no longer use the application/controller owner credential for schema changes.

## Consequences

- The implementation gains more Secrets, Jobs, manifests, and operational checks, but compromise of the controller no longer implies schema-owner access.
- Forward-only migrations require greater review discipline; destructive schema changes need expand/migrate/contract sequencing across releases.
- Local single-node storage still has an availability limit. Backups and drills reduce data-loss risk but do not make PostgreSQL highly available.
- Logical backups add storage and execution overhead, accepted because platform metadata is small and recovery transparency is more valuable than optimizing backup throughput.
- Retained metadata improves diagnosis and authorization after teardown but requires a future bounded purge worker.

## Alternatives considered

- **Keep the controller as database owner:** rejected because an API/runtime compromise would permit schema destruction and privilege changes.
- **Run migrations from controller startup:** rejected because every controller replica would need DDL privileges and rollout behavior would become coupled to schema mutation.
- **Continue `kubectl exec` migrations:** rejected because execution is imperative, difficult to audit, and reuses an over-privileged credential.
- **Put database passwords in OpenTofu variables/state:** rejected because state becomes a secret store and credentials spread into plans, backups, and operator workstations.
- **Use only filesystem copies of the live PostgreSQL volume:** rejected because crash-consistent host copies do not by themselves prove database-consistent recovery.
- **Adopt a managed database now:** deferred because the v1 platform is intentionally local and low-cost; a managed service would change networking, cost, credential, and data-governance boundaries.
- **Delete metadata with Kubernetes namespaces:** rejected because retained ownership, lifecycle history, idempotency, and telemetry authorization are core platform requirements.

## Follow-up decisions

Separate ADRs are required before introducing multi-node/high-availability PostgreSQL, remote object storage, row-level security as an authorization boundary, external secret management, or a managed database service. Those changes are not implied by this v1 decision.
