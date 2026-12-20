# Railway portal service (SB-59)

A dedicated Railway service that runs the portal binary with the UI baked in (`Dockerfile.portal`), in mock mode (`PORTAL_MOCK=1`), behind a shared secret. See [ADR 0008](../../../docs/architecture/adr/0008-portal-railway-service-shared-secret-gate.md). The owner's steps are in [SB-225](https://linear.app/stbulmer/issue/SB-225/owner-authorize-the-portals-railway-service-and-set-its-shared-secret).

**Merging this directory changes nothing live.** Nothing on Railway is created, deployed or changed by the merge. An agent creates the service only after the owner has approved it on SB-225 (step 1). A push to `master` should never deploy it, because the service is pinned to one commit (unverified until the rollout: check `list-deployments` after the next push to `master`).

## What the portal does when deployed

- Every path except `/healthz` needs HTTP Basic credentials: any username, password equal to `PORTAL_SHARED_SECRET`. Without them: `401`, `WWW-Authenticate: Basic`, no page, no data.
- `/healthz` answers `ok` and nothing else. Railway's deploy health check uses it. Railway checks only when a deploy starts, not afterwards ([healthchecks](https://docs.railway.com/deployments/healthchecks)), so a crash later is handled by the restart policy.
- **Fail closed.** The image sets `PORTAL_REQUIRE_SHARED_SECRET=1`. With no `PORTAL_SHARED_SECRET` the container logs `PORTAL_SHARED_SECRET is required ...` and exits. The deploy then fails its health check and nothing is served (expected from Railway's docs; unverified on Railway). Do not set `PORTAL_REQUIRE_SHARED_SECRET` to `0` on the service.
- The shared-secret gate is temporary. Generate the secret with `openssl rand -base64 32`. [See docs in private repo](https://github.com/stbulmer/sbade/blob/main/SECURITY_BOUNDARIES.md#sandtrap-security-boundaries).
- The secret is never logged. The startup log says `shared-secret gate ON` or `OFF`.

## Files

| File | Purpose |
| --- | --- |
| `railway.json` | The service settings, as one record. **A new service does not read it** (see below). The runbook applies the same values with the MCP. |
| `variables.example.env` | Variable names and placeholders. No values. |
| `smoke.sh` | The smoke test. |

Why `railway.json` is not read: Railway's docs say "Config as Code is deprecated", "New services cannot opt into Config as Code", and existing files stop working on 2027-01-01 ([config as code](https://docs.railway.com/config-as-code)). The MCP's `update-service` says the same and rejects `railwayConfigFile` for new services. Do not pass it.

## Variables

| Variable | Set by | Value | Secret |
| --- | --- | --- | --- |
| `PORTAL_MOCK` | agent | `1` | No |
| `PORTAL_SHARED_SECRET` | **owner only**, sealed | `openssl rand -base64 32` | **Yes** |
| `PORTAL_REQUIRE_SHARED_SECRET` | the image | `1`, baked in | No |
| `PORT` | Railway | injected; the portal listens on it | No |

Sealed variables (Railway docs, [variables](https://docs.railway.com/variables)): sealed from the 3-dot menu in the dashboard, never shown in the UI or returned by the API, cannot be unsealed, not given to `railway variables` or `railway run`. So an agent cannot read the secret back, and must not call `list-variables` on this service (an unsealed value would come back in plaintext).

## Scope: the new dedicated project only

This runbook supports **one case: a new Railway project named `sandtrap-portal`, with one environment.** Railway's MCP creates a service in every non-fork environment unless told otherwise, applies a live source connection to every environment, and deletes a service from every environment unless scoped, and an existing project can have environments, staged changes and auto-deploying services this runbook does not account for. **If the owner chooses an existing project on SB-225, stop: this runbook must be revised and re-reviewed first.**

Pass the environment ID to every command that accepts it. For portal operations, use the new project's single environment ID (`<ENV>`). Do not rely on a default or a linked project.

## Rollout (an agent, after SB-225 step 1 is approved and this PR is merged)

Use the Railway MCP. Record every ID in a comment on SB-59. Never print, read back or record the secret, and do not call `list-variables` on this service (an unsealed value would come back in plaintext).

### 1. Record the "before" snapshot (read-only)

Use [What the proof can and cannot show](#what-the-proof-can-and-cannot-show) to interpret the snapshots. Take a fresh read-only snapshot of **each existing project**, **every environment** in each project, and **every service** in each environment. Record the results without secrets.

Use `list-projects` to find each project ID (`<existing-project-id>`). Use `list-services` for that project to find its environment IDs (`<existing-environment-id>`) and service IDs (`<existing-service-id>`). Use the returned IDs for each environment and service.

```
list-projects # project IDs and names
list-services         projectId=<existing-project-id> # environments and services (IDs, names)
describe-environment  projectId=<existing-project-id> environmentId=<existing-environment-id> # per environment, not the default
get-service-config    projectId=<existing-project-id> serviceId=<existing-service-id> environmentId=<existing-environment-id> # live config AND the "staged" part; variable NAMES only
get-staged-changes    projectId=<existing-project-id> environmentId=<existing-environment-id> # pending changes: expect none
list-domains          projectId=<existing-project-id> serviceId=<existing-service-id> environmentId=<existing-environment-id> # domains
list-tcp-proxies      projectId=<existing-project-id> serviceId=<existing-service-id> environmentId=<existing-environment-id>
list-deployments      projectId=<existing-project-id> serviceId=<existing-service-id> environmentId=<existing-environment-id> limit=50 # one call per service
```

Keep, per service and environment: source (repo, branch, pinned commit or image), builder and Dockerfile path, start command, health check, restart policy (the config read-back may not return it; see step 3), replicas and regions, cron, volume mounts, domains, TCP proxies, variable **names** live and staged, and the deployment **anchor**: the latest deployment ID, its time and its trigger, plus the full list of deployment IDs returned. If a project has any staged change, or a service shows an unknown field you cannot sanitize, stop and ask the owner before going on.

The baseline inventory is historical orientation. Take fresh snapshots at rollout and rollback as described here. [Private Railway portal baseline inventory](https://github.com/stbulmer/sbade/blob/main/OPERATIONS_PLAYBOOK.md#railway-portal-baseline-inventory)

Existing services may auto-deploy from GitHub pushes. A new deployment alone does not establish who triggered it. Attribute the trigger using step 7.

### 2. Create the project and an empty service

Use the ID returned by `create-project` as `<portal-project-id>` for portal operations. Use the ID returned by `create-service` as `<SVC>`.

```
create-project   name=sandtrap-portal  prDeploys=false           # CLI: railway init --name sandtrap-portal
list-services    projectId=<portal-project-id>                                   # GATE: exactly one environment. Record its ID as <ENV>. More than one: stop.
create-service   projectId=<portal-project-id> environmentId=<ENV> name=sandtrap-portal     # no image: an empty service; nothing deploys
```

### 3. Settings (the values in `railway.json`)

```
update-service  projectId=<portal-project-id> serviceId=<SVC> environmentId=<ENV>
  dockerfilePath=Dockerfile.portal  healthcheckPath=/healthz  healthcheckTimeout=300
  restartPolicyType=ON_FAILURE  restartPolicyMaxRetries=5  staged=false
set-variables   projectId=<portal-project-id> serviceId=<SVC> environmentId=<ENV>  variables={"PORTAL_MOCK":"1"}  skipDeploys=true  staged=false
get-service-config  projectId=<portal-project-id> serviceId=<SVC> environmentId=<ENV>    # confirm the settings; live variable names: PORTAL_MOCK
```

**Read-back gap (observed on the live `sandtrap-portal` service, SB-59 coordinator).** After `update-service` reported `restartPolicyType=ON_FAILURE` as updated, `get-service-config` did not show `restartPolicyType`. So that read-back does **not** confirm the restart policy. Treat it as unverified: look at the service's Settings in the dashboard (or ask the owner to), and record what you saw. Do not claim the restart policy is confirmed from `get-service-config`.

### 4. The owner sets the secret (SB-225 step 2) and **applies** it

Tell the owner on SB-225 that the service exists. In the dashboard, project `sandtrap-portal`, the service, **Variables**: add `PORTAL_SHARED_SECRET`, seal it, and **deploy or apply the pending change**. Railway stages dashboard variable edits until they are applied ([variables](https://docs.railway.com/variables)); this was observed on the live service: a variable added and sealed in the dashboard was staged, not live, until the owner applied it. Nothing else is deployed yet because the service has no source.

**Gate A: the secret is applied before any deploy.** Only continue when `get-service-config projectId=<portal-project-id> serviceId=<SVC> environmentId=<ENV>` shows, together:

- `PORTAL_SHARED_SECRET` and `PORTAL_MOCK` in the **live** variable names;
- nothing staged for this service: no staged variable names and no staged removals (`get-staged-changes projectId=<portal-project-id> environmentId=<ENV>` is empty);
- `PORTAL_REQUIRE_SHARED_SECRET` in neither list. It is baked into the image; an override to `0` or empty would let the portal start open if the secret is also empty.

If the secret is only staged, ask the owner to apply it. In this dedicated project the only staged change should be the portal's variable; read `get-staged-changes` and call `accept-deploy` only if that is all it contains. Never read the value.

### 5. Deploy, pinned to one commit, and confirm before any domain exists

```
connect-service-source  projectId=<portal-project-id> serviceId=<SVC>
  repo=stbulmer/sandtrap  branch=master  commitSha=<the merge commit of this PR>
```

This applies to every environment of the project, which is why step 2 requires exactly one. Pinning means later pushes to `master` should not deploy this service (the tool says the service "deploys exactly this commit and pushes to the branch no longer deploy it"; unverified in practice).

Unverified until the rollout: that Railway's GitHub app can read `stbulmer/sandtrap` (a private repository). If `connect-service-source` fails on access, open an `Owner:` issue with the `manual` label to install the app on that repository. A fallback that needs no GitHub access, from a clean checkout of the merge commit, with every target named: `railway up --project <portal-project-id> --environment <ENV> --service <SVC> --ci`.

**Gate B: the pinned deployment is up and the gate is on, with no public domain yet.** Follow `list-deployments projectId=<portal-project-id> serviceId=<SVC> environmentId=<ENV>` and `get-logs`. Continue only when the deployment is `SUCCESS` and its logs show `MOCK MODE` and `shared-secret gate ON`. A log line `shared-secret gate OFF`, a missing `MOCK MODE`, or `PORTAL_SHARED_SECRET is required` means stop. Do not work around it: ask the owner. The image refuses to start without the secret, so a running deployment with `gate ON` is the strongest check available before a URL exists.

### 6. Publish, then prove the gate is closed before anyone is given the URL

```
generate-domain  projectId=<portal-project-id> serviceId=<SVC> environmentId=<ENV>        # CLI: railway domain --project <portal-project-id> --service <SVC> --environment <ENV>
deploy/railway/portal/smoke.sh --gate-only https://<service-domain>
```

**Gate C:** do not post or share the URL anywhere until the smoke run prints `result=PASS`. The agent's own `--gate-only` request is the first request to the new domain. If it does not pass, run `delete-domain` for that domain at once and report. (A URL cannot be tested before it exists, so the window between the domain being created and this run is covered by Gate B.)

The owner proves the right credential (SB-225 step 3): sign in in a browser and see the status page with fixture data, or run the full script:

```sh
read -rs PORTAL_SHARED_SECRET && export PORTAL_SHARED_SECRET     # paste at the hidden prompt; keeps it out of shell history
deploy/railway/portal/smoke.sh https://<service-domain>
unset PORTAL_SHARED_SECRET
```

The script reads the secret from the environment, sends it to curl in a temporary `0600` header file (not on a command line), and prints only fixed text, HTTP codes and the base URL: never a header, a body or the credential. It checks the denials strictly, the real page, the assets it references, and the fixture report; `deploy/railway/portal/smoke_test.go` runs it against servers that misbehave in each of those ways.

### 7. Record the "after" snapshot and compare

Repeat step 1's commands for the existing projects, then compare against the "before" record, service by service and environment by environment:

- **Unchanged:** every sanitized field, domain, TCP proxy, variable name (live and staged), and the set of service IDs.
- **Deployment history:** the "before" anchor must still be in the "after" list. Any deployment newer than the anchor needs an attributed trigger that is not us, for example a push to that service's own repository by the owner. A deployment with no trigger, with a trigger you cannot attribute, or an anchor that has fallen off the 50 returned, makes the result **inconclusive**, not passed. Say so.
- **New in the new project only:** the `sandtrap-portal` project, its service, domain and deployments.

Post both snapshots, the comparison and its verdict (passed, failed or inconclusive) on SB-59.

## What the proof can and cannot show

The snapshots can show whether the recorded service IDs, sources, settings, domains and variable **names** match, and whether the deployment history meets step 7's anchor and trigger checks. The call record can show whether any of our mutating calls targeted an existing project, service or environment.

It cannot show:

- That a variable's **value** is unchanged. Only names are recorded, because values would be secrets.
- Changes to anything the tools do not return, or changes made by someone else in the window.
- That an unattributed deployment was not ours, only that our mutating calls did not target it. Treat those as inconclusive.
- Anything about Railway-side effects of creating a project in the same workspace (billing, limits).

The control is to keep all writes in the new project and access existing projects only for the read-only snapshots. Comparing the snapshots checks for differences in the recorded fields.

## Rollback: remove the service and prove nothing else changed

Teardown needs the owner's approval on SB-225 or SB-59 at the time. Do not remove the service on your own.

1. Take a **pre-delete snapshot** of everything (step 1 for the existing projects) **and of the portal service**: its settings, variable names, domains and deployment list.
2. `delete-service  projectId=<portal-project-id> serviceId=<SVC> environmentId=<ENV>` (CLI: `railway service delete --project <portal-project-id> --environment <ENV> --service <SVC>`; the defaults are the linked targets, so name all three). This removes its deployments, domain and variables. It cannot be undone.
3. A project created only for this service stays, empty. The MCP has no project-delete tool; the owner removes `sandtrap-portal` with `railway delete` or in the dashboard if they want it gone (this deletes the whole project, so check that it holds only the portal first).
4. Verify the removal explicitly: `list-services projectId=<portal-project-id>` no longer lists `sandtrap-portal`; `list-domains projectId=<portal-project-id> serviceId=<SVC> environmentId=<ENV>` shows none (or errors because the service is gone); and `curl -s -o /dev/null -w '%{http_code}' https://<service-domain>/healthz` no longer answers `200 ok` from the portal.
5. Take a **post-delete snapshot** and compare it with the pre-delete one. The only allowed differences are the portal service, its domain, its variables and its deployments (and the project, if the owner deleted it). Do **not** reuse step 7's "every service ID unchanged" rule for the portal project. For the existing projects, apply step 7's rules unchanged. Post the result and its verdict on SB-59.
6. The owner may delete the secret from their password manager.

## Local checks (what was run when this was written)

See the SB-59 pull request for the output. In short: `go test ./internal/portal ./cmd/sandtrap-portal`, the web e2e suite, `docker build -f Dockerfile.portal`, the fail-closed run with no secret, and `smoke.sh` against the built image with a throwaway secret. **Not verified:** anything on Railway itself, including the health check's behaviour there, GitHub access, and `update-service` accepting these values.
