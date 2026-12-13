# Agent-Accessible K3s Test Environment — Plan

**Status:** Tabled (consider later; not on the critical path)  
**Created:** 2026-08-23  
**Related:** [Sandbox Platform — Implementation Roadmap](Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md), [Maintainer Runbook — Control Plane and Telemetry](../operations/Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md), [Ubuntu Host Toolchain Installation Guide](../operations/Ubuntu%20Host%20Toolchain%20Installation%20Guide.md)

## Intent

Give Cursor Cloud Agents a reachable Kubernetes API so they can run host-gate style checks (`sandtrap-ops image import`, `fixture prepare`, provision → telemetry → teardown) without nesting k3s inside the agent VM.

This plan does **not** change Phase 0–3 acceptance. Host gates remain proven on a dedicated Ubuntu + K3s machine until this work is deliberately un-tabled.

## Why not in the agent VM

Cloud Agent pods today are already containerized (overlay rootfs, `tini` as PID 1, systemd offline). Nested Docker/k3s fails on overlay-on-overlay mounts (`docker run` / image builds error with `invalid argument`). Installing `kubectl` alone is easy; standing up a real cluster inside the agent is not a small env tweak.

Prefer an **external** cluster the agent dials into.

## What the agent needs

| Requirement | Notes |
| --- | --- |
| Reachable API | Usually `https://<host>:6443` over a private path |
| Credentials | Kubeconfig or token as a Cursor environment **secret** |
| Client tools | `kubectl` (and optionally `sandtrap-ops` only) in the agent env `install` / image |
| Network | Agent egress is unrestricted in the current personal env; private VPN still preferred over a public API |
| Image import path | Prefer a host that can run Docker + `k3s ctr images import` (matches Maintainer Runbook), not a locked-down managed control plane |

Do **not** expose the k3s API to the open internet without strong auth and IP restriction. Prefer Tailscale/WireGuard (or an SSH tunnel) and store join keys / kubeconfig in secrets.

## Options (ranked for Sandtrap)

### 1. Existing Ubuntu + K3s host + Tailscale (preferred when available)

Reuse the maintainer host from the runbook.

1. Install Tailscale (or WireGuard) on the host.
2. Create a Cursor env secret with a Tailscale auth key (or equivalent) and a kubeconfig that points at the Tailscale IP / MagicDNS name.
3. Agent env `install` or `start`: join the mesh if needed, write `KUBECONFIG`, verify `kubectl get nodes`.
4. Agent runs the same host-gate commands remotely; heavy image build/import may still need to execute **on the host** (SSH or `sandtrap-ops` over a host agent) if the Cloud Agent cannot build/import images locally.

**Pros:** Matches docs topology, x86, free if the machine already exists.  
**Cons:** Depends on home/lab uptime; agent may still need a remote exec path for `ctr` import.

### 2. Oracle Cloud Always Free Ampere A1 VM

Always Free Ampere budget (as of mid-2026 docs): about **2 OCPU / 12 GB** total per free tenancy, plus small AMD micros and block storage. Enough RAM for a single-node k3s + controller + Postgres + fixture if kept lean.

1. Provision Ubuntu on `VM.Standard.A1.Flex` within Always Free limits.
2. Install Docker, k3s, and the Sandtrap toolchain (same as Ubuntu host guide).
3. Attach Tailscale; give the agent kubeconfig + mesh access as in option 1.
4. Build **linux/arm64** (or multi-arch) controller/fixture images.

**Pros:** Best free *cloud* VM for a standing lab.  
**Cons:** ARM image builds; OCI signup/capacity friction; free-tier limits can change.

### 3. Cheap paid x86 VPS (Hetzner / DigitalOcean ~$4–6/mo)

Ordinary Ubuntu droplet, same procedure as the maintainer host. Best “least surprise” dedicated test env if free-tier hassle is not worth it.

### 4. Trial credits / always-free micros (GCP e2-micro, AWS/Azure trials)

Useful for short spikes. GCP Always Free `e2-micro` is usually **too small** for the full Sandtrap stack. Treat as temporary labs, not the standing agent target.

### 5. Managed Kubernetes (GKE / EKS / AKS / Civo)

Generally a **poor** fit for Sandtrap host gates: harder local digest import (`docker save | k3s ctr …`), different storage/networking assumptions, and awkward free-tier economics. Revisit only if the product deliberately targets managed clusters.

### Out of scope / reject for this plan

- Nested k3s / k3d / kind **inside** the Cloud Agent pod (blocked until nested container storage works).
- Ephemeral playgrounds (Killercoda, Play with Kubernetes, short-lived Codespaces) as the standing agent API endpoint.

## Cursor environment work (when un-tabled)

Current agent environment is **personal DB-managed** (`environmentJson` not in-repo). When this plan is activated:

1. Add `kubectl` to the environment image or `install`.
2. Add secrets: `KUBECONFIG` (or split CA/token/server URL), optional Tailscale auth key.
3. Optional `start` step: mesh join + `kubectl cluster-info` readiness check (fail closed if the lab is down).
4. Document which commands run in-agent vs must SSH/exec on the k3s host (especially image build/import).
5. Draft-build / snapshot / Save per Cursor env-setup flow so new agents boot with the client wiring.

Do not put live kubeconfigs or auth keys in the git repo.

## Acceptance criteria (when resumed)

- From a fresh Cloud Agent, `kubectl get nodes` succeeds against the lab cluster using only env-configured secrets.
- At least one Phase 3-style path is demonstrated: catalog digest available → resource admit/provision → scoped telemetry query → teardown (image import may be host-side).
- Failure mode is clear when the lab is offline (agent start or preflight fails with an actionable message).
- Security: API not world-open; credentials rotatable via Cursor secrets only.

## Decision log

| Date | Decision |
| --- | --- |
| 2026-08-23 | Plan written; work **tabled**. Continue Phase 3 host gates on the dedicated Ubuntu + K3s machine. Revisit after host gates are proven or when agent-driven remote testing becomes a priority. |

## Suggested next steps when un-tabled

1. Choose option 1 (existing host) or 2/3 (dedicated VM).
2. Stand up Tailscale (or equivalent) and a least-privilege kubeconfig.
3. Wire Cursor secrets + `kubectl` into the personal environment; verify from a new agent.
4. Automate any host-side import steps the agent cannot run (thin `sandtrap-ops` remote helper or documented SSH).
5. Add a short Maintainer Runbook section pointing here for “agent lab” vs “maintainer host.”
