# Sandbox Platform — PRD (early draft)

**Superseded as the working product brief.** Use [Sandbox Platform — Product Requirements Document](Sandbox%20Platform%20%E2%80%94%20Product%20Requirements%20Document.md) for product intent and [Sandbox Platform — Implementation Roadmap](Sandbox%20Platform%20%E2%80%94%20Implementation%20Roadmap.md) for phased status. This note is retained only as early philosophy scratch; decisions such as PostgreSQL (not Supabase) and OpenTofu/Helm on single-node K3s are recorded in ADR 0001 / ADR 0002.

## 1. Core Philosophy & Scope

### 1.1 Purpose

A disposable, low-stakes environment for exploring proof-of-concepts across unrelated domains (e.g. garden planning, infrastructure-load/logging emulation). The platform's value is the *shell* — lifecycle, tenancy, telemetry, agent/human boundaries — not any single POC's domain logic.

### 1.2 Guiding principles

- **Disposability by default.** Nothing built here is assumed to survive. If a POC needs to persist, that's a deliberate promotion decision, not a default.
- **Deliberate extension over unbounded flexibility.** The system offers a *finite* set of resource types to provision against. Adding a new type is an explicit, reviewed change — not something a POC or agent can request ad hoc. This keeps the surface area (and cost/security exposure) predictable as usage grows.
- **Least exposure.** No production credentials, keys, or data reachable from any layer — app, agent, or human — under any circumstance. This is a hard boundary, not a configuration option.
- **CLI-first.** Actions (create, run, teardown, inspect) are CLI-driven first. UI is deferred and will likely land first for telemetry/observability, where visual review outperforms text.

### 1.3 Non-goals

- **No real load, ever, by default.** Any load generation (e.g. infra/logging emulation) targets sandboxed or synthetic endpoints only. Pointing a POC at a real system is out of scope unless a future ADR explicitly changes this boundary.
- **No production access.** No production keys, secrets, or data — for the app, for in-app agents, or for builder agents — full stop. Sandbox platform gets its own credentials, scoped and capped.
- **No long-running POCs.** This is not a hosting platform. POCs are exploratory and time-boxed.
- **No unbounded external spend.** Free-tier external APIs are the default. Paid APIs are permitted only with an explicit, enforced usage cap — not a "best effort" budget alert.
- **No open-ended resource sprawl.** POCs choose from a finite, curated set of resource types. Novel resource types require an intentional extension process, not silent addition.
- Not a general-purpose PaaS, not a CI/CD platform, not a data warehouse (though it may use one as supporting infrastructure).

### 1.4 Lifecycle constraints

- Every POC has an explicit lifecycle: `draft → running → idle → torn down`.
- **Idle timeout: 60 minutes.** A POC with no activity for 1 hour is automatically torn down. This is enforced by the platform, not opt-in per POC.
- Teardown must be idempotent and complete — no lingering resources, no orphaned billing.

### 1.5 External dependency policy

- Prefer free-tier external APIs for any third-party consumption within a POC.
- Where a paid API is unavoidable, the POC's contract must declare a hard usage cap (requests/spend/time), enforced at the platform layer, not trusted to the POC's own logic.
- Third-party tools/agents consumed by a POC go through a defined **contract** (see §Agent & Interaction Boundaries, to be detailed in a later section) — this keeps the *consuming* layer (how the platform talks to a third party) separate from the *functional* layer (what the POC actually does with the result).

### 1.6 Tenancy & environment boundaries

- The platform must make tenancy legible at the directory/repo level — it should be obvious which resources, config, and state belong to which POC or tenant just from structure, not tribal knowledge.
- Supporting infrastructure is managed as code (Terraform-style, with state files) to keep expected vs. actual state reconcilable. Whether this is fully custom or delegated to the chosen backing platform (e.g. Supabase) is a build decision — deferred to its own ADR.

### 1.7 Agent & human interaction boundaries (placeholder — expand in dedicated section)

- Three distinct actor classes: **App**, **Agent**, **Human** — each with a clearly bounded interface into the platform, not shared implicit trust.
- Agents are two-fold:
  - **In-app agents**: tightly scoped, limited to a specific POC's task surface.
  - **Builder agents**: broader, used to construct/explore POCs themselves.
- Regardless of class, **no agent — in-app or builder — ever has a path to production keys.**

### 1.8 Supporting data & telemetry (placeholder — expand in dedicated section)

- A supporting database persists three kinds of information, whether platform-native or self-managed:
  - **Metadata** (what POCs exist, their type, owner, lifecycle state)
  - **Correlation telemetry** (linking events/runs across a POC's lifetime)
  - **Relational data** (POC-specific structured data, where relevant)
- Backing platform choice (e.g. Supabase) is deferred to a separate ADR, but the PRD assumes telemetry and metadata are first-class, not bolted on.

---
*Next sections to draft: Extensibility/Resource Type Catalog, Agent & Interaction Boundaries (full), Data Layer, Tenancy & IaC Structure, Third-Party Contract Spec.*
