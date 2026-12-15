# ADR 0008: The portal's Railway service, a shared-secret gate in the binary, and a fail-closed image

- Status: Proposed. It becomes Accepted when the owner merges the pull request. The rollout needs the owner's separate approval, [SB-225](https://linear.app/stbulmer/issue/SB-225/owner-authorize-the-portals-railway-service-and-set-its-shared-secret).
- Date: 2026-12-15
- Related: [SB-59](https://linear.app/stbulmer/issue/SB-59/deploy-the-portal-to-a-new-railway-service-mock-mode), [SB-56](https://linear.app/stbulmer/issue/SB-56/portal-api-stub-proxy-platform-status-with-a-mock-mode), [ADR 0006](0006-private-railway-health-probes.md)

## Context

The portal has no authentication. SB-59 puts it on a public Railway URL in mock mode, so the URL needs a placeholder gate until Slice 2 decides real authentication. The existing Railway projects hold the hydroponic (Hydro) app and an unrelated worker; trial code must not touch them.

## Decision

1. **A dedicated service.** The portal runs as its own Railway service, in a new project `sandtrap-portal`. The runbook supports only that; choosing an existing project needs the runbook revised and re-reviewed first. It shares no project, variable or database with the existing services. Teardown is deleting that service.
2. **The gate lives in the portal binary.** HTTP Basic authentication: any username, password equal to `PORTAL_SHARED_SECRET`, compared in constant time. A missing or wrong credential gets `401` with `WWW-Authenticate: Basic`, and no page content and no status data. It covers the UI, its assets and `/api/status`. This is a placeholder, not an identity system: one shared value, no per-user identity, no lockout or rate limit. Slice 2 replaces it.
3. **The image fails closed.** `Dockerfile.portal` sets `PORTAL_REQUIRE_SHARED_SECRET=1`. With the switch on and no secret, the portal **refuses to start**. Any value other than empty or `0` counts as on. A local `go run` and the web e2e suite do not read the Dockerfile and stay open, as before.
4. **One open path, `/healthz`.** It returns `ok` and nothing else. Railway's deploy health check cannot send credentials and requires a `2xx` answer.
5. **The secret is set only by the owner**, as a sealed Railway variable. The repository, Linear and agents hold names and placeholders, never values. The portal never logs it.

## Not weighed

An edge gate in front of Railway (the Cloudflare Access option [ADR 0006](0006-private-railway-health-probes.md) weighed for the probe) was not evaluated. A gate in the binary needs no second account or service, and Slice 2 chooses the real authentication.

## Why refuse to start rather than answer 503 everywhere

Railway uses the health check only to decide whether a new deployment may replace the old one; it does not monitor the endpoint after the deploy goes live (Railway docs; not yet observed on this service). A container that answers 503 everywhere, `/healthz` included, fails the check the same way a container that exits does, but it keeps a listener up and needs a second code path that must itself never leak. Refusing to start uses the existing `Config.Validate` path, leaves nothing listening, writes one clear log line, and under `ON_FAILURE` with a retry limit stops restarting instead of looping forever. Answering 200 on `/healthz` while 503 elsewhere was rejected: it would report a misconfigured service as healthy.

## Consequences

- A deploy without the secret fails its health check and serves nothing. The runbook sets the secret before the first deploy, so this is the failure path only.
- Anyone who obtains the secret can read the (mock) status page. The secret must be random (`openssl rand -base64 32`) because nothing limits guesses. Rotate by changing the variable.
- Railway's Config as Code is deprecated and new services cannot opt in, so `deploy/railway/portal/railway.json` records the settings but a new service does not read it. The runbook applies the same settings through the Railway MCP or CLI.
- The service is pinned to one commit, so a push to `master` deploys nothing to it.
