# Railway health probe (SB-145 / SB-143)

A dedicated Railway service that runs a Tailscale userspace client. It reaches the private Sandtrap health gateway over the tailnet and nothing else. See [ADR 0006](../../../docs/architecture/adr/0006-private-railway-health-probes.md) and the [operator handoff](../../../docs/operations/sb-145-health-gateway-handoff.md).

Merging this directory changes nothing live. A person must create the Railway service.

## What it is

- Base image: official `tailscale/tailscale`, tag `v1.106.4`. Verified as the latest GitHub release and an existing Docker Hub tag on 2026-12-06. Re-check at rollout.
- The base `containerboot` entrypoint runs `tailscaled` in userspace mode. It needs no `/dev/net/tun` and no extra capabilities.
- A SOCKS5 proxy listens on `localhost:1055` only.
- The node joins the tailnet as `tag:sandtrap-health-probe`. The tailnet grant lets that tag reach only `tag:sandtrap-health-gateway` on `tcp:8080`.
- The service has no inbound port and no Railway public domain. Do not generate one.
- `probe.sh` is the positive probe. `probe-negative.sh` runs the SB-143 negative checks from the Railway side.

## Variables

Full template: `variables.example.env`. It has no values.

| Variable | Purpose | Secret |
| --- | --- | --- |
| `TS_AUTHKEY` | Enrollment credential. See Enrollment. | Yes |
| `TS_HOSTNAME` | Tailnet device name. `sandtrap-health-probe`. | No |
| `TS_EXTRA_ARGS` | `--advertise-tags=tag:sandtrap-health-probe`. | No |
| `TS_USERSPACE` | `true` (the image default). | No |
| `TS_SOCKS5_SERVER` | `localhost:1055`. Loopback only. | No |
| `TS_ACCEPT_DNS` | `true`, so MagicDNS names resolve through the proxy. | No |
| `TS_STATE_DIR` | `/var/lib/tailscale`. Mount the volume here. | No |
| `TS_AUTH_ONCE` | `true`. Log in only if not already authenticated. | No |
| `SANDTRAP_HEALTH_URL` | `http://sandtrap-health-gateway:8080/healthz`. | No |
| `PROBE_TIMEOUT` | Optional. Seconds per request. Default 10. | No |
| `PROBE_SOCKS5` | Optional. Default `localhost:1055`. | No |
| `PROBE_DENY_PORTS` | Optional. Ports the negative probe expects to be unreachable. Default `8081 443 6443`. | No |
| `RAILWAY_DEPLOYMENT_ID`, `RAILWAY_SERVICE_NAME` | Provided by Railway. Printed as evidence. | No |

Verified against the Tailscale Docker parameters page: `TS_AUTHKEY`, `TS_HOSTNAME`, `TS_STATE_DIR`, `TS_USERSPACE`, `TS_SOCKS5_SERVER`, `TS_EXTRA_ARGS`, `TS_ACCEPT_DNS`, `TS_AUTH_ONCE`.

Railway reference syntax is `${{shared.VAR}}` for shared variables and `${{ServiceName.VAR}}` for another service's variable. Verified. Alternative: set `TS_AUTHKEY` as a sealed service variable in the dashboard. Railway's docs page I read did not cover sealed variables, so check the dashboard behaviour (unverified).

Whether `TS_ACCEPT_DNS=true` is required for MagicDNS names to resolve through the userspace SOCKS5 proxy is unverified. If the hostname does not resolve, use the gateway's tailnet IP in `SANDTRAP_HEALTH_URL` and record it.

## Enrollment

The node must survive the expected restart. Two choices.

### Option 1: volume plus a one-off tagged auth key (recommended)

1. A tailnet admin creates a pre-approved, single-use, non-ephemeral auth key. Tag: `tag:sandtrap-health-probe`. Short expiry (days).
2. Store it as the shared variable `SANDTRAP_PROBE_TS_AUTHKEY` (or a sealed service variable).
3. Attach a Railway volume mounted at `/var/lib/tailscale`.
4. With `TS_AUTH_ONCE=true`, the first start enrolls. Later restarts reuse the node key in the volume.
5. After enrollment, delete the key variable and revoke the key.

Why this is recommended:

- A restart or redeploy keeps the same node identity. No new device and no `-1` hostname suffix.
- Tagged nodes have node-key expiry disabled, so a persisted identity does not lapse. (Tailscale behaviour for tagged devices, unverified in this session.)
- No long-lived credential stays in Railway after enrollment. The standing secret is gone.
- It matches the Tailscale guidance that state must persist, or every restart registers a new node.

Costs and limits (Railway volume docs, verified):

- A service with a volume can have only one volume and cannot use replicas.
- Redeploying a service with a volume causes a short outage. Deployments cannot overlap on one volume.
- If the volume is lost, the node must be re-enrolled with a new key.

### Option 2: no volume, reusable ephemeral tagged key or OAuth client secret

- Every restart or redeploy loses state and registers a new node.
- Ephemeral nodes are removed after they go offline, but not at once. The new node can get a `-1` hostname suffix while the old one lingers. The grant is tag-based, so access still works. The device name is not stable.
- The credential stays in Railway forever and is reusable. An OAuth client secret needs the auth-keys write scope and is a stronger secret than a single-use key.
- Per the Tailscale docs, a client secret used as `TS_AUTHKEY` needs `--advertise-tags` and yields ephemeral nodes by default. The `?ephemeral=true&preauthorized=true` form is not documented on the page I read, so do not rely on it (unverified). Only `?ephemeral=false` is documented.

Use option 2 only if the owner will not pay for a volume.

## Deploy

1. Create a Railway service named `sandtrap-health-probe` in the target project and environment. Source: the `Sandtrapio/sandtrap` repo at the merged commit.
2. Service settings: set the root directory to `/deploy/railway/health-probe`. Railway reads `railway.json` from the root directory. If it does not, set the config file path to `/deploy/railway/health-probe/railway.json`. The config-as-code page I read did not document monorepo settings, so confirm in the service settings (unverified).
3. Set variables from `variables.example.env`.
4. Attach the volume at `/var/lib/tailscale` (option 1). Volumes are a dashboard step. Config as code does not set them here.
5. Do not generate a public domain. Do not add a healthcheck path. There is no HTTP listener.
6. Deploy. In the Tailscale admin console, confirm device `sandtrap-health-probe` with tag `tag:sandtrap-health-probe`.

`railway.json` keys used: `$schema`, `build.builder`, `build.dockerfilePath`, `deploy.restartPolicyType`. All appear in the Railway config-as-code reference. That page says config as code is deprecated for legacy services after 2027-01-01. If so, set the same options in the dashboard: Dockerfile builder, restart policy Always.

## Run the probe

Required: a Railway account with access to the project and environment, and an SSH key registered with Railway. `railway ssh` connects to `ssh.railway.com`. Workspace key management needs workspace Admin. Project tokens (`RAILWAY_TOKEN`) cannot manage SSH keys. Use `railway login` or a workspace API token. (Verified on the Railway CLI ssh page. That page names no specific role to run the command itself.)

```sh
railway link            # choose project, environment, service
railway ssh -- probe.sh
railway ssh -- probe-negative.sh
```

Both scripts read `SANDTRAP_HEALTH_URL` from the environment. Whether the ssh session inherits the service variables is unverified. If it does not, pass the value explicitly:

```sh
railway ssh -- env SANDTRAP_HEALTH_URL=http://sandtrap-health-gateway:8080/healthz probe.sh
```

`RAILWAY_DEPLOYMENT_ID` and `RAILWAY_SERVICE_NAME` print as `unknown` if they are not inherited. Record them from the dashboard in that case.

## Expected output

Positive probe:

```
ts=<UTC_TIMESTAMP> deployment=<RAILWAY_DEPLOYMENT_ID> service=sandtrap-health-probe dest=http://sandtrap-health-gateway:8080/healthz status=200 result=PASS
```

Exit 0 only when status is 200, the body is `ok`, and the header `X-Sandtrap-Health-Gateway: forwarded` is present.

Negative probe: it first checks that `GET /healthz` returns 200. If not, it prints `result=INCONCLUSIVE` and exits 3, and runs no other check. Then it prints one `PASS` or `FAIL` line per check, and `result=PASS` or `result=FAIL` (exit 0 or 1). Checks:

- `GET /readyz` 404, `GET /metrics` 404, `GET /api/v1/sandboxes` with spoofed actor header 404, `POST /healthz` 405, `POST /api/v1/sandboxes` 404. Each must also carry `X-Sandtrap-Health-Gateway: rejected`, so the response can only have come from the gateway.
- No TCP connection on ports 8081, 443, 6443. These are corroborating only. The operator proxy forwards every port to the gateway Service, and the gateway listens only on 8080, so these fail even if the tailnet grant were widened. The deny evidence for ports is the tailnet policy tests.

The scripts print only the fields above. They never print environment secrets and never use `set -x`.

## Cost

The ADR requires the operator to check these before enabling the trial. Not checked here.

- Railway compute for one always-on small container, plus volume storage under option 1.
- Tailnet plan eligibility: device count, tags, grants, and the Kubernetes operator.

## Rollback

1. Delete the Railway service `sandtrap-health-probe`.
2. Delete its volume.
3. Delete the shared variable `SANDTRAP_PROBE_TS_AUTHKEY`, if you created it.
4. In the Tailscale admin console, remove device `sandtrap-health-probe` and revoke the auth key.
5. Remove the tailnet grant (see `deploy/tailscale/`).
6. Verify: the device is gone, and a probe from any remaining tailnet device tagged `tag:sandtrap-health-probe` fails.

## Local checks run when this was written

- `sh -n` on both scripts: passed.
- `shellcheck`: not installed, not run.
- `railway.json` parses as JSON.
- The scripts were run against an unreachable proxy (FAIL and INCONCLUSIVE paths) and against a local fake SOCKS5 proxy plus fake gateway written for the test (PASS paths). Neither is the real Tailscale proxy or gateway. The Docker image has not been built (no docker in this session).
