# Sandbox Platform — Product Requirements Document

## 1. Product Intent

The Sandbox Platform is a controlled environment for rapidly building, testing, and exploring proof-of-concepts (POCs) across a broad range of use cases.

Examples may include:

- Building a garden-planning assistant
- Prototyping an agent that consumes external APIs
- Experimenting with application workflows
- Emulating infrastructure activity and generating synthetic telemetry
- Testing integrations with third-party tools or agents
- Exploring infrastructure-as-code patterns
- Building small applications that combine application logic, agents, data, and external services

The platform is intentionally **not a general-purpose cloud platform**. Its purpose is to make experimentation cheap, fast, safe, and disposable while providing enough foundational infrastructure to support increasingly sophisticated POCs.

The core philosophy is:

> **Make experimentation easy without making production risk easy.**

A sandbox should be capable enough to feel real, while remaining sufficiently constrained that an experiment cannot accidentally become a production system—or create meaningful production impact.

---

## 2. Core Philosophy

### 2.1 Experimentation over permanence

Sandboxes are temporary by design.

A POC should be possible to create quickly, operate for a short period, inspect, iterate on, and then discard. Long-lived environments should not become the default.

The platform should therefore favor:

- Fast provisioning
- Minimal configuration
- Short-lived resources
- Automatic cleanup
- Reproducibility
- Declarative state where useful
- Low operational overhead

A sandbox that sits idle should eventually disappear rather than accumulate infrastructure indefinitely.

#### Initial lifecycle policy

A sandbox resource or environment that has been idle for **one hour** should be eligible for automatic teardown.

The exact definition of "idle" may vary by resource type and should be established as part of the implementation design.

---

### 2.2 Safe by construction

Security boundaries should be part of the platform rather than something each POC author has to design correctly.

In particular:

**Production credentials, production secrets, production tokens, and unrestricted production access must never be exposed to a sandbox, application, or agent.**

This applies equally to:

- Human-driven applications
- Embedded application agents
- Development/building agents
- Third-party agents
- Third-party tools integrated into a POC

Sandbox access should default to isolated credentials, scoped permissions, usage limits, and disposable resources.

The platform should make the unsafe path difficult or impossible rather than relying exclusively on documentation.

---

### 2.3 Constrained capability is a feature

The platform should expose a **finite catalog of supported resource types**.

Users should not initially have unlimited ability to provision arbitrary infrastructure.

A resource type should enter the catalog intentionally and have:

- A defined lifecycle
- Known security characteristics
- Known cost characteristics
- Telemetry support
- Provisioning and teardown behavior
- Clear ownership
- A documented contract

Extending the catalog should therefore be a deliberate product and engineering decision.

This creates a predictable sandbox environment while avoiding the complexity of attempting to build a miniature cloud provider.

---

### 2.4 Realistic enough to learn from

Although sandboxes are constrained, POCs should be able to behave sufficiently like real systems to answer useful questions.

This includes support for:

- Application traffic
- Synthetic workloads
- Logs
- Metrics
- Traces
- State
- Relational data
- External API interactions
- Agent interactions
- Infrastructure state

The system should allow users to emulate meaningful behavior without requiring real production-scale infrastructure or workloads.

**The default assumption is that POC load is synthetic and bounded.**

---

## 3. Scope

### 3.1 In Scope

The initial platform should provide the foundational capabilities required to create and operate disposable POC environments.

#### Sandbox lifecycle

Users should be able to:

- Create a sandbox
- Identify a sandbox
- Inspect its current state
- Start and stop supported resources
- Retrieve resources associated with a sandbox
- Destroy a sandbox
- Automatically expire idle sandboxes

The lifecycle should be accessible through a **CLI-first experience**.

---

#### Resource catalog

The platform should maintain a finite set of supported resource types.

Examples may eventually include:

- Application/runtime environment
- Database
- Object storage
- Queue/eventing resource
- API/mock service
- Agent
- Telemetry infrastructure
- Synthetic workload generator

The initial catalog should remain intentionally small.

Each resource type should have an explicit contract describing:

- Inputs
- Outputs
- Dependencies
- Credentials
- Lifecycle
- Limits
- Telemetry
- Cost characteristics
- Teardown behavior

---

#### Sandbox tenancy

A sandbox should provide a clear tenancy boundary.

The directory and metadata model should make it easy to answer:

> **Who owns this sandbox, what does it contain, what is it allowed to access, and what will be deleted with it?**

A sandbox should have an identifiable owner and unique sandbox identifier.

A conceptual hierarchy is:

```text
Sandbox
├── Application
├── Agents
├── Resources
├── External Integrations
├── Telemetry
└── State / Metadata
```

This tenancy model should be reflected consistently across:

- Directory structure
- Infrastructure
- Credentials
- Metadata
- Telemetry
- Resource lifecycle
- Agent interactions

---

## 4. Agent Model

Agents are a first-class consumer of the platform.

However, the platform must distinguish between different types of agent interaction.

### 4.1 In-application agents

These agents operate as part of a POC application.

Examples:

```text
User → Application → Agent → Sandbox Resources
```

An application agent may have access to application-specific state or tools, but should only receive the permissions necessary for that function.

---

### 4.2 Builder agents

Builder agents operate on the sandbox itself.

Examples include agents that:

- Create resources
- Modify application code
- Configure infrastructure
- Inspect telemetry
- Debug a POC
- Generate Terraform
- Integrate external tools

A builder agent should interact with the same sandbox contracts available to other platform clients rather than bypassing the platform.

---

### 4.3 Human interaction

Humans may interact with the sandbox directly through the CLI and eventually through UI experiences.

The platform should maintain a clean boundary between:

```text
Human
   │
   ▼
Platform Interface
   │
   ├── Application
   ├── Agent
   └── Resource
```

The identity and permissions of these actors should remain distinguishable.

---

### 4.4 Agent security boundary

No agent should receive unrestricted credentials.

Agents should operate through:

- Scoped credentials
- Short-lived credentials
- Sandbox-specific identity
- Explicit tool contracts
- Resource-level permissions
- Usage limits

The platform should favor **tool-mediated access** over direct credential exposure.

---

## 5. External API and Third-Party Integration Model

The sandbox should support experimentation with free external APIs and third-party services.

External integrations are expected to be an important part of POCs.

### Free services

Free external APIs may be used subject to:

- Published provider limits
- Sandbox-level request controls
- Reasonable abuse protections

### Paid services

Paid APIs or services must have explicit usage controls.

The platform should support:

- Request limits
- Token/credit limits where available
- Budget limits
- Time-based limits
- Per-sandbox usage tracking

A paid external service should never be introduced into the sandbox without a defined spending boundary.

The platform should provide enough metadata to determine:

> Which sandbox caused this external usage?

---

## 6. Infrastructure as Code

Infrastructure as code should be supported where it provides reproducibility and explicit state management.

Terraform is a candidate implementation mechanism.

The platform should support a model where:

```text
Sandbox Definition
       ↓
Infrastructure State
       ↓
Provisioned Resources
       ↓
Telemetry / Metadata
```

Terraform should not necessarily become the public abstraction presented to every user.

The platform may eventually abstract infrastructure management behind its own resource contract.

The important product requirement is:

> **A sandbox should be reproducible and its expected state should be explicit.**

Terraform, another IaC system, or platform-native state management may implement that requirement.

The selection of the underlying mechanism should be addressed in a separate architecture decision record.

---

## 7. Metadata and Supporting Data

The platform should maintain a supporting data layer.

At minimum, the system should be able to represent:

- Sandbox metadata
- Ownership
- Resource inventory
- Resource relationships
- Lifecycle state
- Agent identities
- Application identities
- External integrations
- Usage information
- Correlation identifiers
- Telemetry references

A relational database should be considered for this system of record.

The platform may also provide access to application data for POCs.

These concepts should remain distinct:

```text
Platform Metadata
        +
Application Data
        +
Telemetry
```

They may share underlying infrastructure where appropriate, but their contracts and ownership should remain clear.

A platform such as Supabase may eventually provide some or all of this supporting capability. Its selection should be handled through a separate ADR rather than embedded in this PRD.

---

## 8. Telemetry

Telemetry is a supporting capability rather than the primary product.

POCs should be observable by default.

The platform should make it possible to collect and correlate:

- Logs
- Metrics
- Traces
- Resource lifecycle events
- Agent activity
- API activity
- Synthetic workload activity
- Sandbox-level events

Telemetry should be associated with sandbox and resource identifiers so that activity can be traced back to its originating POC.

For example:

```text
Sandbox ID
   ↓
Application
   ↓
Agent
   ↓
External API
   ↓
Telemetry
```

The initial user interface may remain CLI-first.

A UI can be added later where visual exploration of telemetry, resource relationships, or sandbox state provides a materially better experience.

---

## 9. Synthetic Workloads and Infrastructure Emulation

The platform should support POCs that need realistic infrastructure behavior without creating real production-scale load.

Examples include:

- Generating synthetic application requests
- Producing representative logs
- Simulating event streams
- Creating database activity
- Testing telemetry pipelines
- Emulating service-to-service traffic

Workload generation must be bounded.

The initial platform should optimize for **behavioral realism rather than scale**.

A POC should be able to demonstrate:

> "What would this look like?"

without necessarily being capable of doing:

> "What would this do at production scale?"

---

## 10. Separation of Functional and Consumption Layers

The platform should distinguish between:

#### Functional layer

The capabilities provided by the sandbox:

- Resources
- APIs
- Agents
- Telemetry
- Data
- Lifecycle management

#### Consumption layer

The things interacting with those capabilities:

- Humans
- Applications
- Agents
- Third-party tools
- External services

This distinction is important because the sandbox should provide stable contracts independent of the specific client consuming them.

For example:

```text
                 ┌── Human / CLI
                 │
Platform Contract├── Application
                 │
                 ├── Agent
                 │
                 └── Third-party Tool
                         │
                         ▼
                Sandbox Resources
```

This should allow new agents and tools to be introduced without redesigning the underlying sandbox.

---

## 11. Non-Goals

The following are explicitly outside the initial scope.

### Production hosting

The platform will not provide an alternative production hosting environment.

It is not intended to host production workloads or production-critical applications.

### Unlimited infrastructure provisioning

The platform will not initially expose arbitrary cloud infrastructure.

Users select from the supported resource catalog.

### Production credentials

The platform will not expose production credentials, production secrets, or unrestricted production identities to POCs, agents, or third-party tools.

### Production-scale load testing

The initial platform will not provide unrestricted load generation against real systems.

Synthetic and bounded workloads are the default.

### Long-running environments

The platform is not intended to create permanent environments.

Idle resources should expire, with an initial target of approximately one hour.

### Full cloud management

The platform will not attempt to reproduce the capabilities of AWS, Azure, GCP, or another cloud provider.

### General-purpose developer platform

The platform is not intended to replace an organization's primary internal developer platform.

Its purpose is experimentation, not standard enterprise application delivery.

### Unlimited third-party integrations

The platform will not support arbitrary external integrations without review.

External integrations require an explicit contract and appropriate security and cost controls.

### Autonomous unrestricted agents

Agents will not receive unrestricted access to infrastructure or credentials.

Agent actions must occur within sandbox-defined boundaries.

### UI-first experience

A rich graphical interface is not required for the initial release.

The initial interaction model will be CLI-first, with UI experiences introduced where they materially improve observability or exploration.

---

## 12. Core Product Principles

The initial platform should be evaluated against the following principles:

#### 1. Disposable by default

A sandbox should be expected to disappear.

#### 2. Safe by default

The platform should prevent accidental access to production resources.

#### 3. Constrained by design

A finite resource catalog is preferable to unlimited infrastructure access.

#### 4. Observable by default

POCs should generate enough telemetry to understand their behavior.

#### 5. Reproducible

A useful POC should be possible to recreate from its declared state.

#### 6. Contract-driven

Resources, agents, applications, and integrations should interact through explicit contracts.

#### 7. Agent-ready

Agents should be treated as first-class consumers without being granted unrestricted authority.

#### 8. Cost-aware

The platform should make the cost boundary of experimentation explicit, particularly for paid third-party services.

#### 9. CLI-first

The fastest path from idea to running POC should be the command line.

#### 10. Small core, intentional extension

The platform should begin with a minimal set of capabilities and expand deliberately.

---

## 13. Initial Success Criteria

The initial version should demonstrate that a user or agent can:

1. Create a sandbox from the CLI.
2. Provision a small set of supported resources.
3. Deploy or run a POC application.
4. Attach an agent to the sandbox.
5. Give the agent scoped access to sandbox capabilities.
6. Consume a free external API.
7. Consume a paid API subject to an explicit usage cap.
8. Generate bounded synthetic activity.
9. View or retrieve correlated telemetry.
10. Inspect all resources belonging to a sandbox.
11. Recreate the sandbox from its declared state.
12. Allow an idle sandbox to expire automatically.
13. Tear down the entire sandbox and its associated resources.

A successful POC should leave behind enough metadata to understand what existed, who/what interacted with it, and what happened during its lifetime.

---

## 14. Architectural Decisions Deferred

The following should be captured as separate ADRs rather than prematurely locked into this PRD:

- Supporting data platform / database selection
- Supabase adoption versus platform-native services
- Terraform versus platform-native resource orchestration
- Identity and credential implementation
- Agent execution model
- Agent tool protocol / contract
- Telemetry architecture
- Resource provisioning architecture
- Sandbox isolation boundary
- External API cost enforcement mechanism
- CLI implementation
- Future UI architecture

The PRD should define **what guarantees the platform provides** while ADRs define **how those guarantees are implemented**.

---

## 15. Initial Product Boundary

The simplest expression of the platform boundary is:

```text
                    SANDBOX PLATFORM

 ┌───────────────────────────────────────────────────┐
 │                                                   │
 │  Human       Application       Agent              │
 │    │              │              │                │
 │    └──────────────┼──────────────┘                │
 │                   ▼                               │
 │            Platform Contracts                     │
 │                   │                               │
 │       ┌───────────┼───────────┐                   │
 │       ▼           ▼           ▼                   │
 │   Resources    Metadata    Telemetry               │
 │       │           │           │                   │
 │       └───────────┼───────────┘                   │
 │                   ▼                               │
 │            Sandbox Boundary                       │
 │                                                   │
 └───────────────────────────────────────────────────┘
                     │
             Controlled External
                Integrations
```

The platform's job is not to make every experiment possible.

Its job is to make a **safe, reproducible, observable subset of experiments extremely easy**.

That boundary is the central product constraint and should guide subsequent architecture and resource-catalog decisions.
