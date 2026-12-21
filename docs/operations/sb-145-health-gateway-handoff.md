# SB-145 health gateway: operator handoff for the SB-143 live rollout

Related: [ADR 0006](../architecture/adr/0006-private-railway-health-probes.md), SB-143, SB-145, SB-52, SB-140.

Facts not checked against official docs or a live system are marked "unverified".

Run every command from the repository root, at the merged commit.

## 1. What this PR delivers

- `sandtrap health-gateway`: a health-only HTTP gateway in the controller image.
- `deploy/health-gateway/`: Kubernetes manifests for `sandtrap-health-gateway` in namespace `sandtrap-system`, applied with `kubectl apply -k`.
- `deploy/health-gateway/rbac/`: proposed Roles. They are not part of the kustomization.
- `deploy/tailscale/health-probe-grant.json`: a tailnet policy patch (tagOwners, one grant, tests).
- `deploy/railway/health-probe/`: the Railway probe service configuration and scripts.
- This handoff.

Merging this PR changes nothing live.

- `deploy/health-gateway/` is outside the Argo CD app paths. Argo CD does not sync it.
- The controller Helm chart is untouched.
- Nothing is applied to the tailnet, Railway, or the cluster until a person runs the steps below.

Do NOT use `go run ./cmd/sandtrap-ops image publish` for this trial. It rewrites `deploy/charts/sandtrap-controller/values.yaml` and refreshes Argo CD. That rolls the live controller. CI only builds on pull requests and merges. A manual run of the `pipeline` workflow also pushes the image, tagged with the commit SHA. Section 4 gives both ways to get the trial image.

## 2. Roles and access

Keep these separate. Do not give one person more than they need.

### 2a. K3s operator (Tailscale operator already installed)

- A cluster admin applies two proposed Roles once, and binds them to the operator identity. Replace the placeholder subject in each file first.
  - `deploy/health-gateway/rbac/operator-apply-role.yaml`: namespace `sandtrap-system`. Mutations are limited to resourceNames `sandtrap-health-gateway`. It has no `create`, so a cluster admin does the first `kubectl apply -k`. Later applies and the delete use the Role.
  - `deploy/health-gateway/rbac/tailscale-evidence-role.yaml`: read-only, namespace `tailscale`, for evidence about the proxy.
- No cluster-admin for the operator. No access to Secrets.
- Commands that the Roles do NOT cover are marked "cluster admin" below.

### 2b. Bootstrap prerequisites (only if the Tailscale operator is ABSENT)

Needs cluster-admin. Do not mix this with 2a.

- Helm install of `tailscale-operator` into namespace `tailscale`. Unverified command shape, confirm against the current docs:

  ```sh
  helm repo add tailscale https://pkgs.tailscale.com/helmcharts
  helm repo update
  helm upgrade --install tailscale-operator tailscale/tailscale-operator \
    --namespace tailscale --create-namespace \
    --set-string oauth.clientId=<OAUTH_CLIENT_ID> \
    --set-string oauth.clientSecret=<OAUTH_CLIENT_SECRET> \
    --wait
  ```

  Pass the OAuth values from a secret store. Do not paste them into a ticket or shell history.
- An OAuth client for the operator. Scopes per the quickstart: Services Read and Write, Devices Core Read and Write, Auth Keys Read and Write. Tag: `tag:k8s-operator`. The OAuth secret lives in the `tailscale` namespace as `operator-oauth` (the quickstart's name, used when applying it by hand).
- tagOwners: `"tag:k8s-operator": ["autogroup:admin"]` and `"tag:k8s": ["tag:k8s-operator"]`.
- The operator's tag must own every tag it assigns to proxies. So `tag:k8s-operator` must also own `tag:sandtrap-health-gateway`. The patch in `deploy/tailscale/` should do this. Check it. Tags apply only when the proxy device is created. Changing the annotation later does not retag it. See https://tailscale.com/docs/kubernetes-operator/reference/tags (verified).
- HTTPS must be enabled for the tailnet. MagicDNS is needed for the names in this runbook. The quickstart does not list MagicDNS as a prerequisite, so treat it as required here (unverified).
- The quickstart also lists autoApprovers, a grant to `tag:k8s-operator`, and a Funnel nodeAttr. Do NOT copy the Funnel nodeAttr for this trial. Funnel must stay off.

Source: https://tailscale.com/docs/kubernetes-operator/quickstart. The Helm command was not on that page.

### 2c. Tailnet policy admin

- Read the live policy first. Check for overlapping allows that would give `tag:sandtrap-health-probe` more than `tag:sandtrap-health-gateway:8080`. Check that no wildcard `*:*` or `autogroup` rule covers it.
- Merge `deploy/tailscale/health-probe-grant.json`. Follow `deploy/tailscale/README.md`.
- Run the policy tests and keep them passing. A policy validate API exists only as a third-party mirror in my reading (unverified). It validates a full merged policy, not a patch. The admin console policy editor runs the tests.
- Create the auth key for the probe (see `deploy/railway/health-probe/README.md`, Enrollment).

### 2d. Image build and GHCR

- A person with GHCR package write access to `ghcr.io/sandtrapio/sandtrap-controller` builds and pushes the trial image (section 4, step 2).
- The cluster pulls with the existing `ghcr-pull` image pull secret in `sandtrap-system` (the Deployment names it). Check that it exists and can pull the new tag. A pull secret that cannot read the new tag gives `ImagePullBackOff`.

### 2e. Railway

Permission on the project and environment to:

- create a service
- set variables
- attach a volume
- deploy
- run a command in the deployment (`railway ssh`, with an SSH key registered to the Railway account)

## 3. Pre-flight checks

```sh
kubectl -n sandtrap-system get svc,deploy,networkpolicy
kubectl -n sandtrap-system get pods
kubectl -n tailscale get deploy operator        # cluster admin, or tailscale-evidence-role
kubectl -n sandtrap-system get secret ghcr-pull # cluster admin (Secrets are not in the Roles)
```

Pass criteria:

- The controller Service `sandtrap-controller` exists and its pods are Ready.
- Existing default-deny policies are listed. Record their names. The gateway NetworkPolicy selects only gateway pods. If `sandtrap-system` has a default-deny ingress policy, the controller pods need a separate allow from the gateway pods. The manifests do not include one. Add it deliberately with the owner, or the gateway returns 502 (`upstream_error`).
- Operator Deployment `operator` is available. If not, do 2b first.
- Image check (step below, after the build).

Image check. The image entrypoint is `/sandtrap`. Run it with the argument `health-gateway` and no environment:

```sh
docker run --rm ghcr.io/sandtrapio/sandtrap-controller@<IMAGE_DIGEST> health-gateway
```

- PASS: exit code 2 and stderr contains `HEALTH_GATEWAY_UPSTREAM_URL is required`.
- FAIL: stderr contains `unknown command`. The image predates the subcommand.

`--help` is not a valid check. It exits 2 on old and new images.

## 4. Rollout order

Stop at the first failure. Roll back that step.

1. **Policy patch.** Tailnet admin merges `deploy/tailscale/health-probe-grant.json`. Run the policy tests first. Record the policy revision.
2. **Build and push a separate image tag from the merged commit.** Do not use `image publish`.

   ```sh
   git rev-parse --short HEAD    # <SHORT_SHA>
   docker buildx build --push \
     --build-arg VERSION=sb145-<SHORT_SHA> \
     -t ghcr.io/sandtrapio/sandtrap-controller:sb145-<SHORT_SHA> .
   docker buildx imagetools inspect ghcr.io/sandtrapio/sandtrap-controller:sb145-<SHORT_SHA>
   ```

   Alternative without local Docker: run the `pipeline` workflow by hand on `main`. A manual run pushes the image tagged with the full commit SHA and never moves the tag the chart pins.

   ```bash
   gh workflow run pipeline --ref main
   gh run watch <RUN_ID>
   docker buildx imagetools inspect ghcr.io/sandtrapio/sandtrap-controller:<FULL_SHA>   # or read the digest in the build step log
   ```

   The workflow pushes with the Actions token. The GHCR package must grant this repository write access (package settings, "Manage Actions access"). Unverified: whether that is already set.

   Read the digest from the push output or the `inspect` output (`Digest: sha256:...`). Record it as `<IMAGE_DIGEST>`. Run the image check from section 3. Log in to GHCR first with a token that has package write. Do not echo the token.
3. **Pin the digest.** The kustomization is already pinned to `sha256:fe7af101b86e4b4fdae83f88f2f8163de3200f74ec9d7ee2d753232eae1c827f`, built from master commit `88cb648` by a manual `pipeline` run. Skip this step unless you push a newer build. To change the digest, pick one:
   - Edit `deploy/health-gateway/kustomization.yaml` and replace the `digest:` line by hand. This needs no extra tool.
   - Or use the standalone `kustomize` binary (`kubectl kustomize` has no `edit`):

     ```sh
     (cd deploy/health-gateway && kustomize edit set image \
       ghcr.io/sandtrapio/sandtrap-controller=ghcr.io/sandtrapio/sandtrap-controller@<IMAGE_DIGEST>)
     ```

   Do not commit this edit unless the owner asks. Check the result:

   ```sh
   kubectl kustomize deploy/health-gateway | grep 'image:'
   ```
4. **Apply the gateway.** The first apply is cluster admin, because the Role has no `create`.

   ```sh
   kubectl apply -k deploy/health-gateway --dry-run=server   # cluster admin
   kubectl apply -k deploy/health-gateway                    # cluster admin (first apply)
   kubectl -n sandtrap-system rollout status deploy/sandtrap-health-gateway
   ```

   Later applies can use the operator Role.
5. **Confirm the operator proxy and tailnet device.**

   ```sh
   kubectl -n tailscale get statefulset,pod     # cluster admin or tailscale-evidence-role
   kubectl -n tailscale logs <PROXY_POD_NAME> --tail=20   # same
   ```

   The proxy StatefulSet name starts with `ts-sandtrap-health-gateway` (unverified). Use the label or name you see. In the Tailscale admin console, confirm device `sandtrap-health-gateway` with tag `tag:sandtrap-health-gateway` and no other tags. The Service annotations are `tailscale.com/expose`, `tailscale.com/hostname`, and `tailscale.com/tags`. The hostname annotation is described at https://tailscale.com/docs/kubernetes-operator/ingress/expose-workload-to-tailnet-l3 (verified). Funnel stays off. There must be no Ingress.
6. **Deploy the Railway probe.** Follow `deploy/railway/health-probe/README.md`. Confirm device `sandtrap-health-probe` with tag `tag:sandtrap-health-probe`.
7. **Run the probe.**

   ```sh
   railway ssh -- probe.sh
   railway ssh -- probe-negative.sh
   ```

   If `probe.sh` times out with the NetworkPolicy applied, see matrix row 13.

## 5. SB-143 verification matrix

Record for every row: UTC timestamp, Railway deployment ID, gateway destination, policy revision, image digest, pass or fail. Put sanitized results in SB-52. No keys, no raw logs, no tailnet IPs beyond what the owner allows.

Gateway log command used below (covered by the operator Role: pods/log in `sandtrap-system`):

```sh
kubectl -n sandtrap-system logs deploy/sandtrap-health-gateway --since=5m
```

Each request logs one line with `decision=<forwarded|rejected_path|rejected_method|upstream_error>`, method, path, upstream status and duration.

| # | Check | Origin | Command | Pass criterion |
| --- | --- | --- | --- | --- |
| 1 | Positive probe | Railway deployment | `railway ssh -- probe.sh` | Exit 0. `status=200 result=PASS`. |
| 2 | Forwarding evidence | K3s operator | gateway log command, then `kubectl -n sandtrap-system get pods` | A line with `decision=forwarded` and `upstream_status=200` for the row 1 request. Controller pods have no new restarts. |
| 3 | Wrong path | Railway | `probe-negative.sh` (`/readyz`, `/metrics`) | Both 404 with header `X-Sandtrap-Health-Gateway: rejected`. Gateway log `decision=rejected_path`. |
| 4 | Wrong method | Railway | `probe-negative.sh` (`POST /healthz`) | 405 with header `rejected`. Gateway log `decision=rejected_method`. |
| 5 | Spoofed actor header on a lifecycle path | Railway | `probe-negative.sh` (`GET` and `POST /api/v1/sandboxes` with `X-Sandtrap-Actor-ID`) | 404 with header `rejected`, from the gateway. Gateway log `decision=rejected_path` with `upstream_status=0`. The gateway builds a fresh upstream request only for `GET /healthz`, so by construction no upstream request is made for these paths. The controller does not log requests, so the controller is not evidence here. |
| 6 | Ungranted client denied | A tailnet device WITHOUT `tag:sandtrap-health-probe` | `curl -m 10 -sS -o /dev/null -w '%{http_code}\n' http://sandtrap-health-gateway:8080/healthz` | Timeout or refusal. Not 200. |
| 7 | Other-port denial | Policy and Railway | Policy tests at the recorded revision, plus `probe-negative.sh` (8081, 443) | Policy text and tests show only `tcp:8080` is granted. The TCP checks print `PASS` as corroboration only. See the note below. |
| 8 | Kubernetes API not reachable via the gateway device | Policy and Railway | Policy tests, plus `probe-negative.sh` (6443) | Same as row 7. |
| 9 | Funnel off, no Ingress | Cluster admin, tailnet admin | `kubectl get ingress -A` (cluster admin); `tailscale funnel status` on a tailnet device; admin console | No Ingress for the gateway. No Funnel. Unverified: whether `tailscale funnel status` reports for the operator proxy, so also check the policy has no `funnel` nodeAttr for `tag:sandtrap-health-gateway`. |
| 10 | After Railway restart | Railway | Restart the service in the dashboard. Then `probe.sh`. | Same device, no `-1` duplicate, `result=PASS`. Record the new deployment ID. Whether `TS_AUTH_ONCE=true` keeps the login across restarts is unverified. |
| 11 | After K3s host restart | K3s operator | Reboot the host (owner approval). Wait for node Ready. `kubectl -n sandtrap-system get pods`. Then `probe.sh`. | Gateway and proxy pods Ready. `result=PASS`. |
| 12 | Rollback verified | All | Section 6, then `probe.sh` | `probe.sh` fails (non-zero). Gateway gone from the tailnet. |
| 13 | NetworkPolicy admits the operator proxy | K3s operator, cluster admin | With the policy applied, run `probe.sh` (row 1 is this check). If it times out: `kubectl -n tailscale get pod -o wide` (cluster admin or evidence role) and the gateway log. | The probe returns 200 with the policy applied. The ingress rule allows only namespace `tailscale`. If the operator runs in another namespace, or K3s sees a different source IP, the probe times out. Check the proxy pod's namespace and the source IP the gateway sees. Do not widen the policy without the owner. |

Notes:

- Rows 7 and 8: the operator L3 proxy forwards every port to the gateway ClusterIP, and the gateway serves only 8080. Ports 8081, 443 and 6443 fail even if the tailnet grant were widened. So the TCP checks cannot detect a widened grant. The deny evidence for ports is the tailnet policy tests and the policy text at the recorded revision. Record the revision.
- `probe-negative.sh` prints `result=INCONCLUSIVE` and exits 3 if `GET /healthz` is not 200. Do not record any row as passed from an INCONCLUSIVE run.
- Row 6 needs a second tailnet device. Use one the owner names. Never use the probe or gateway device.
- Row 11 depends on SB-140 host access. See section 7.
- Row 9: the operator proxy with `tailscale.com/expose` is not an Ingress and is not Funnel. Funnel on this proxy would need the `funnel` nodeAttr and a serve config. The quickstart grants it to `tag:k8s`. Check that the policy as merged does not grant it to the gateway tag.
- `OPTIONS *` is answered by Go's HTTP server itself. It never reaches the gateway handler or the controller. It will not appear in the gateway log.

## 6. Rollback

Run in this order. Verify after each. Commands marked "cluster admin" need more than the proposed Roles.

| Resource | Action | Verify |
| --- | --- | --- |
| Tailnet grant, tests, tagOwners | Tailnet admin reverts the policy patch. Keep `tag:k8s-operator` rules if the operator is still in use. | Admin console policy diff shows only the patch removed. Policy tests pass. |
| Railway service | Delete `sandtrap-health-probe`. | Not in the dashboard. |
| Railway volume | Delete the volume. | Not listed in the project. |
| Railway variables | Delete `SANDTRAP_PROBE_TS_AUTHKEY` and any service variables. | Not listed. |
| Probe tailnet node and auth key | Remove device `sandtrap-health-probe`. Revoke the auth key. | Device not in admin console. Key not in the keys list. |
| Gateway workload | `kubectl delete -k deploy/health-gateway`. Fallback by label, which needs list and deletecollection rights (cluster admin): `kubectl -n sandtrap-system delete deploy,svc,sa,networkpolicy -l sandtrap.dev/trial=sb-143`. | `kubectl -n sandtrap-system get deploy,svc,sa,networkpolicy -l sandtrap.dev/trial=sb-143` prints `No resources found`. The `sa` is the ServiceAccount, listed on purpose. The controller is still Ready. |
| Operator-created proxy | Deleting the Service should remove the proxy. Then `kubectl -n tailscale get statefulset,secret` (cluster admin). Delete leftover `ts-sandtrap-health-gateway*` StatefulSet and Secret by hand (cluster admin, unverified names). | No proxy StatefulSet or Secret for the gateway. |
| Gateway tailnet device | Remove `sandtrap-health-gateway` in the admin console if it remains. | Device gone. |
| Trial image tag | Optional. Delete the `sb145-<SHORT_SHA>` tag from GHCR (package write). | Tag not listed. The live controller image is unchanged. |
| RoleBindings and Roles | Cluster admin: `kubectl -n sandtrap-system delete rolebinding,role sandtrap-health-gateway-operator`, and the evidence RoleBinding and Role in `tailscale` (names from the rbac files). | Not listed. |
| Tailscale operator | Only if it was bootstrapped for this trial (cluster admin): `helm -n tailscale uninstall tailscale-operator`. Remove the OAuth client and `tag:k8s-operator` rules. | `kubectl -n tailscale get all` is empty. OAuth client gone. |

Final check: `probe.sh` from any remaining tailnet device fails, and the controller Service is unchanged and Ready.

## 7. Known gaps and dependencies

- No authenticated tailnet policy read in this session. The overlap check is delegated to the policy admin (2c).
- The bb session cannot read the K3s kubeconfig. No manifest was applied or dry-run against the cluster.
- SB-140 host and access evidence is deferred by the owner. Row 11 needs it.
- The Railway image was not built. No docker in the authoring session. The probe scripts were run against an unreachable proxy and against a local fake SOCKS5 proxy and fake gateway, not the real ones.
- The published controller image tag `0.1.0` predates the `health-gateway` subcommand. The trial image is a separate `sb145-<SHORT_SHA>` tag pinned by digest. The live controller image is not touched.
- Live check still needed: the gateway NetworkPolicy ingress rule (namespace `tailscale` only) must admit the proxy traffic. See row 13.
- The gateway NetworkPolicy does not add an allow on the controller side. A default-deny ingress policy in `sandtrap-system` would block the gateway. See section 3.
- `shellcheck` was not installed. Not run on the scripts.
- Unverified: Helm command shape, proxy resource names in `tailscale`, MagicDNS resolution through the userspace SOCKS5 proxy with `TS_ACCEPT_DNS=true` (use the tailnet IP as a fallback), `TS_AUTH_ONCE` behaviour as relied on, Railway sealed variables, whether `railway ssh` sessions inherit service variables, Railway monorepo root directory settings, the tailnet policy validate API.
- Verified in docs: the `tailscale.com/tags` annotation and the rule that the operator tag must own proxy tags (https://tailscale.com/docs/kubernetes-operator/reference/tags); the `tailscale.com/hostname` annotation (https://tailscale.com/docs/kubernetes-operator/ingress/expose-workload-to-tailnet-l3).
- The ADR requires the operator to verify Railway compute and storage cost and tailnet plan eligibility before enabling the trial. Not done.
