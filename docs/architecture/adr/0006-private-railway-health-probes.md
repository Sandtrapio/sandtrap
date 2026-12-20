# ADR 0006: Private Railway Health Probes through Tailscale

- Status: Accepted
- Date: 2026-12-07
- Related: [SB-52](https://linear.app/stbulmer/issue/SB-52/spike-choose-the-railway-to-k3s-tunnel), [SB-140](https://linear.app/stbulmer/issue/SB-140/provide-a-private-sandtrap-k3s-host-for-the-sb-52-trial), [ADR 0001](0001-single-node-infrastructure-and-telemetry.md)

## Context

The Sandtrap controller runs on single-node K3s. A Railway service needs a private path to the controller for the first SB-52 probe. The second probe tests whether a designated Sandtrap workload can reach the existing Hydro Image Analyzer health endpoint on Railway.

At the evaluated Sandtrap revision, the controller Service is a ClusterIP on port 8080. Its HTTP listener serves both `GET /healthz` and lifecycle routes. Health reports liveness. Lifecycle routes are intended for maintainer use. A network grant limits peer access to an address and port. An HTTP boundary is therefore needed to limit that peer to the health route. [Controller routes](../../../cmd/sandtrap/main.go) · [Controller Service](../../../deploy/charts/sandtrap-controller/templates/service.yaml) · [See docs in private repo](https://github.com/stbulmer/sbade/blob/main/SECURITY_BOUNDARIES.md#sandtrap-security-boundaries).

The owner accepted the Claude Sonnet 5.5 proposal after the parallel BB comparison. The independent review had preferred the other proposal, in part because it specified a health-only gateway. This decision uses Claude's Kubernetes Operator topology and includes that health-only boundary as an implementation requirement for the probe.

## Decision

Use the **Tailscale Kubernetes Operator** to publish a dedicated health gateway privately to the tailnet. Run a Tailscale userspace client in a dedicated Railway probe service, with a loopback SOCKS5 listener. Give the probe service a tagged identity. Limit its tailnet grant to the gateway and port.

The gateway forwards only `GET /healthz` to the controller's ClusterIP, strips caller-supplied actor identity headers, and rejects other methods and paths. Leave the controller Service internal and keep the Kubernetes API, pod and node routes, and lifecycle APIs outside the tunnel. A later portal integration will need an authenticated actor mapping before it can access lifecycle routes. [Tailscale Kubernetes ingress](https://tailscale.com/docs/kubernetes-operator/ingress) · [Userspace networking](https://tailscale.com/docs/concepts/userspace-networking)

For the outbound probe, allow only the designated Sandtrap workload to reach a proxy configured for HTTPS CONNECT to `hydro-image-analyzer-production.up.railway.app:443`. Use an operator-controlled workload selector and grant the proxy the DNS and upstream access it needs to enforce that destination. Preserve default deny, DNS, and telemetry for sandbox workloads. Kubernetes NetworkPolicy controls access to the proxy by peer and port. The proxy enforces the hostname. [Sandtrap namespace policy](../../../internal/kubernetes/adapter.go) · [Kubernetes NetworkPolicy](https://kubernetes.io/docs/concepts/services-networking/network-policies/)

Cloudflare Tunnel with Access would require a managed hostname and an Access policy on a public edge. Standalone WireGuard would put peer routing, NAT traversal, and restart management on the operator. Tailscale provides a private service identity and a Kubernetes-managed way to publish the gateway. The operator must verify Railway compute and storage costs and tailnet plan eligibility before enabling the trial.

## Consequences

- The tailnet administrator provisions grants and enrollment. The Railway maintainer configures probe identity and enrollment or state that survives the expected restart. The K3s operator controls the gateway, workload selector, and egress proxy.
- Keep enrollment credentials in the relevant secret store. Record sanitized test evidence in SB-52.
- Roll back by removing the probe service's grant and enrollment, disabling the trial gateway, and removing the workload exception and proxy. Verify both trial routes are unavailable afterward.

## Validation

**Pending.** The owner reported the K3s node Ready. A GET from the bb host returned HTTP 200 from the public Hydro health endpoint.

1. **Railway → Sandtrap.** From the named Railway deployment, use the userspace proxy to request the tailnet gateway's `/healthz`. Pass on HTTP 200, the controller body `ok`, and evidence that the gateway forwarded the call to the controller. Verify denial from an ungranted identity and rejection of non-health requests. Repeat after Railway restart and K3s host restart.
2. **Sandtrap → Railway.** From the designated Sandtrap workload, reach Hydro's exact `/healthz` URL through the proxy with TLS verification enabled. Pass on HTTP 200. Verify that an unrelated hostname, direct egress bypass, and the same request from an unselected workload are denied. Confirm DNS and telemetry still work. Verify the exception is removed after rollback.

Record UTC timestamps, source deployment or pod, destination, policy or deployment revision, and outcomes for both positive and negative checks.
