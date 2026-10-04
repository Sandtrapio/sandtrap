# Platform-Pipeline / Sandtrap CI Split Review

Review of how Sandtrap should adopt `stbulmer/platform-pipeline` (Layer-2 reusable workflows) without losing Sandtrap-specific CI coverage.

**Status:** review + accepted pre-merge decisions; no Sandtrap workflow YAML in this PR.  
**Adoption / backlog plan:** [Platform-Pipeline Adoption Plan.md](Platform-Pipeline%20Adoption%20Plan.md) (continues the prior “Pipeline defaults review” session).

**Sources reviewed:**

| Source | Ref |
|--------|-----|
| platform-pipeline reusable workflows + consumer guide | branch `cursor/shared-reusable-workflows-73e4` / [PR #1](https://github.com/stbulmer/platform-pipeline/pull/1) @ `63c8317` (+ follow-up Go 1.24 default bump) |
| Sandtrap required CI | `.github/workflows/test.yml` on `master` |
| Sandtrap required-check policy | `docs/Docs/Pull Request and Branch Coordination.md` |
| Prior agent context | [bc-20b5e2a2](https://cursor.com/agents/bc-20b5e2a2-ab92-4879-9cb7-bdf0631126d4) (not accessible; plan rebuilt from the saved Pipeline defaults review + repo state) |

---

## 1. platform-pipeline inventory

### 1.1 Consumer guide contract (`docs/CONSUMER_GUIDE.md`)

App repos keep **thin callers** that remotely `uses:` workflows in `stbulmer/platform-pipeline`, pinned to `@v1` (or stricter tag/SHA). Callers must not copy scanner/CI implementation YAML.

Prerequisites called out by the guide:

1. Private-repo Actions access from consumers to `platform-pipeline`
2. GitHub Actions enabled on the consumer
3. CodeQL / Advanced Security features where SARIF upload is desired
4. Version pin (`@v1` recommended initially)

Stable check names (caller job IDs must stay `ci`, `security`, `release`):

| Check | Caller job | Called job |
|-------|------------|------------|
| `ci / lint` | `ci` | `lint` |
| `ci / build` | `ci` | `build` |
| `ci / unit-test` | `ci` | `unit-test` |
| `security / dependencies` | `security` | `dependencies` |
| `security / sast` | `security` | `sast` |
| `security / iac` | `security` | `iac` |
| `release / artifact` | `release` | `artifact` |

### 1.2 Reusable workflows (Layer 2)

| Workflow | `workflow_call` | Jobs | What it runs (Go path) | Secrets / outputs |
|----------|-----------------|------|------------------------|-------------------|
| `ci.yml` | yes | `lint`, `build`, `unit-test` | golangci-lint; `go build ./...`; `go test ./...` (overridable via `*-command`) | none |
| `security.yml` | yes | `dependencies`, `sast`, `iac` | Trivy fs vulns + secrets; CodeQL; Checkov | none required; `security-events: write` inside jobs |
| `build-image.yml` | yes | `build` | Buildx build/push, SBOM, attestations | optional registry secrets; outputs `image-digest`, `image-tags` |
| `deploy.yml` | yes | `deploy` | Environment-gated shell `deploy-command` + digest promotion | optional `DEPLOY_CREDENTIALS` |
| `release.yml` | yes | `artifact` | Package `dist/`, SBOM, optional GitHub Release | contents write on caller |
| `self-validate.yml` | **no** (push/PR on platform-pipeline only) | `lint-workflows` | Contract/docs/SHA-pin checks for this repo | n/a |

Notable input knobs for Sandtrap:

- `language: go`, `go-version: "1.24.x"` (**aligned**: Sandtrap module `go 1.24`; PP defaults must be `1.24.x`)
- `enable-lint` / `enable-build` / `enable-unit-test` — v1 caller: **`enable-lint: false`**, `enable-unit-test: false`, build on
- `lint-command` / `build-command` / `test-command` overrides
- `enable-iac` + `iac-directory` (Sandtrap has `infra/`, `deploy/`)

### 1.3 Explicit non-goals of platform-pipeline today

- No GitHub Actions **service containers** (cannot host Sandtrap’s Postgres integration job as-is)
- No domain-job composition (catalog / controller package matrices)
- No ops coverage gate / `go test -race` specialization
- No multi-module fixture `go test` under `fixtures/*`
- Workflows alone do **not** enforce merge policy (rulesets are Layer 3)

---

## 2. Sandtrap `test.yml` inventory

Workflow: `.github/workflows/test.yml`  
Triggers: `push` (`master`/`main`), `pull_request`, `workflow_dispatch`  
Documented required checks (once branch protection is on): `unit`, `catalog`, `controller`, `postgres-integration`

| Job | Purpose | Steps / coverage |
|-----|---------|------------------|
| `unit` | Broad unit + ops quality bar | `go test ./...`; `go test -race ./internal/ops/... ./cmd/sandtrap-ops/...`; ops coverprofile + `go run ./cmd/check-ops-coverage`; fixture module tests under `fixtures/http-api` and `fixtures/dependency-emulator` |
| `catalog` | Fixture / catalog domain check | `go test ./internal/catalog/...` (skip-tolerant if missing); fixture module tests; JSON parse of both `fixtures/*/catalog.json` |
| `controller` | Controller / K8s / CLI domain | `go test` on `internal/controller`, `internal/kubernetes`, `internal/controllerclient`, `cmd/sandtrap`; race on controller + kubernetes packages |
| `postgres-integration` | DB integration | `services.postgres` (`postgres:17`); `SANDTRAP_TEST_POSTGRES=…`; serial `go test -p 1 ./internal/migration/ ./internal/metadata/ -run 'Integration\|PostgresIntegration'` |

Gaps vs platform-pipeline baseline (Sandtrap does **not** currently run in Actions):

- golangci-lint / dedicated lint job
- explicit `go build ./...` job (compile is only implicit via tests)
- Trivy dependency + secret scan
- CodeQL SAST
- Checkov IaC scan
- GHCR image build/push + SBOM as a CI job (image publish today is maintainer/`sandtrap-ops` oriented)
- Tag-driven release packaging workflow

---

## 3. Classification (overlap)

Legend: **Covered by PP** = platform-pipeline can replace or supply; **Sandtrap-only** = must stay local (or needs a new PP capability); **Additive** = PP provides net-new coverage Sandtrap lacks.

| Sandtrap concern | Closest PP surface | Classification | Notes |
|------------------|--------------------|----------------|-------|
| `go test ./...` | `ci.yml` → `unit-test` default | **Partial / Coverable** | Default PP command matches the first `unit` step only |
| Ops race + coverage gate | — | **Sandtrap-only** | Not expressible without `test-command` override **and** accepting a single check name (`ci / unit-test`) |
| Fixture module tests in `unit` | — | **Sandtrap-only** (or override) | Separate modules under `fixtures/` |
| `catalog` domain job | — | **Sandtrap-only** | Named check required for stacked PRs |
| `controller` domain job | — | **Sandtrap-only** | Named check + race subset |
| `postgres-integration` | — | **Sandtrap-only** | Needs Postgres service container; PP `ci.yml` has no services |
| Lint | `ci.yml` → `lint` | **Additive (deferred)** | Caller ships with `enable-lint: false`; enable after backlog clears findings |
| Build | `ci.yml` → `build` | **Additive** | Cheap compile gate; shared Go **1.24.x** |
| Dependency / secret scan | `security.yml` → `dependencies` | **Additive** | May need allowlists / `fail-on-findings` tuning |
| SAST | `security.yml` → `sast` | **Additive** | Requires CodeQL / security features |
| IaC scan | `security.yml` → `iac` | **Additive** | Point `iac-directory` at `infra` and/or `deploy` (or run twice later) |
| Controller image to GHCR | `build-image.yml` | **Additive (later)** | Overlaps maintainer `sandtrap-ops image publish`; digest promotion aligns with catalog admission |
| Deploy / promote | `deploy.yml` | **Keep local semantics** | Sandtrap deploy is Argo CD / host bootstrap, not a generic `./scripts/deploy.sh` |
| Release artifacts | `release.yml` | **Optional later** | Multi-binary (`cmd/sandtrap`, `cmd/sandtrap-ops`, …) needs `package-command` |
| PP self-validate | `self-validate.yml` | **Keep in PP** | Not a Sandtrap caller concern |

---

## 4. Move / Keep / Add matrix

Actions are relative to **Sandtrap’s GitHub Actions surface** after adoption.

| Item | Decision | Owner after split | Rationale |
|------|----------|-------------------|-----------|
| Shared build (+ lint later) / baseline unit | **ADD** (call PP `ci.yml`) | platform-pipeline implementation; Sandtrap thin caller | v1: build on, **lint off**, unit stays local; lint enablement is backlog |
| Ops race + ops coverage + fixture tests | **KEEP** in Sandtrap | Sandtrap local job(s) | ADR 0003 quality bar; not a generic Go default |
| `catalog` named domain check | **KEEP** in Sandtrap | Sandtrap `test.yml` (or renamed local workflow) | Stacked-PR visibility; product-domain |
| `controller` named domain check | **KEEP** in Sandtrap | Sandtrap | Same |
| `postgres-integration` | **KEEP** in Sandtrap | Sandtrap | Service container + serial migration/metadata contract |
| Security scanners | **ADD** (call PP `security.yml`) | platform-pipeline | Baseline pipeline contract stages 4–7 |
| GHCR image build in Actions | **ADD later (additive)** | PP `build-image.yml` + Sandtrap caller | Run beside `sandtrap-ops image publish` until ops path is **deliberately** retired |
| Environment deploy via PP | **KEEP** Sandtrap GitOps/ops | Sandtrap | PP `deploy.yml` is a thin shell runner; Sandtrap’s path is Argo CD / `sandtrap-ops` |
| Release packaging | **ADD later (optional)** | PP `release.yml` with custom `package-command` | Only if tag releases should be CI-driven |
| Duplicate full CI YAML copy in Sandtrap | **DO NOT ADD** | — | Consumer guide anti-pattern |
| Pin `@main` of platform-pipeline in production | **DO NOT** | — | Pin `@v1` / immutable tag after PP release |
| New PP capability: optional service containers / compose | **ADD to PP (future)** | platform-pipeline | Only if multiple apps need Postgres (or similar) integration via shared CI |
| New PP capability: “extra test matrix” reusable | **ADD to PP (future, low priority)** | platform-pipeline | Prefer keeping domain jobs in Sandtrap unless a second consumer needs the same shape |
| `self-validate.yml` | **KEEP** in PP | platform-pipeline | Repo-local contract CI |

### Recommended ownership summary

- **Move into shared execution (via caller, not by relocating Sandtrap YAML into PP):** build, security scanners; lint only after backlog baseline.
- **Keep in Sandtrap (product CI; stable job IDs):** `unit`, `catalog`, `controller`, `postgres-integration`, ops race/coverage, fixture catalog JSON gates.
- **Add later:** lint on; Dependabot; additive GHCR `build-image`; optional release; PP `v1` pin/release (upstream).

---

## 5. Thin-caller adoption sketch

### 5.0 Prerequisites (blocking)

1. Merge platform-pipeline [PR #1](https://github.com/stbulmer/platform-pipeline/pull/1) with **Go default `1.24.x`**.
2. **PP release task:** publish `v1.0.0` + floating `v1` per upstream `docs/VERSIONING.md` (consumers pin this; never `@main`).
3. Grant private Actions access so `stbulmer/sandtrap` can `uses: stbulmer/platform-pipeline/...`.
4. Decide CodeQL/Advanced Security availability before making `security / sast` required.

### 5.1 Target layout (phase 1 — PR validation)

```text
sandtrap/.github/workflows/
├── pipeline.yml   # NEW thin caller → platform-pipeline ci + security
└── test.yml       # KEEP domain + Sandtrap-specific unit extras
```

`pipeline.yml` sketch:

```yaml
name: pipeline

on:
  pull_request:
  push:
    branches: [master, main]
  workflow_dispatch:

permissions: {}

jobs:
  ci:
    uses: stbulmer/platform-pipeline/.github/workflows/ci.yml@v1
    with:
      language: go
      go-version: "1.24.x"       # same latest major as go.mod / PP default
      enable-lint: false         # backlog: enable after golangci baseline
      enable-unit-test: false    # Sandtrap `unit` job remains authoritative
      # enable-build defaults true

  security:
    uses: stbulmer/platform-pipeline/.github/workflows/security.yml@v1
    with:
      language: go
      enable-iac: true
      iac-directory: "infra"
      # First landing may use fail-on-findings: false until baselines exist
```

Retain `.github/workflows/test.yml` jobs:

| Job | Change in phase 1 |
|-----|-------------------|
| `unit` | **Keep** (ops race, coverage, fixtures, `go test ./...`) |
| `catalog` | **Keep** unchanged |
| `controller` | **Keep** unchanged |
| `postgres-integration` | **Keep** unchanged |

### 5.2 Phase 2 — optional unit consolidation

Only after phase 1 is green and check names are understood:

**Option A (preferred):** leave Sandtrap `unit` as the authoritative unit check; shared `ci` stays lint+build.  
**Option B:** set `enable-unit-test: true` with a `test-command` that embeds the full Sandtrap unit script (race + coverage + fixtures), then delete overlapping steps from local `unit` **or** drop the local `unit` job and update branch protection to require `ci / unit-test` instead of `unit`.

Do **not** replace `unit` with bare `go test ./...` — that regresses ADR 0003.

### 5.3 Phase 3 — image / release (optional)

```yaml
  build-image:
    needs: [ci, security]
    if: github.event_name == 'push' && github.ref == 'refs/heads/master'
    uses: stbulmer/platform-pipeline/.github/workflows/build-image.yml@v1
    with:
      image-name: ghcr.io/stbulmer/sandtrap  # confirm actual image name
      push: true
    secrets: inherit
    permissions:
      contents: read
      packages: write
      id-token: write
      attestations: write
```

Treat Actions `build-image` as **additive** until the ops publish path is retired on purpose (digest parity in Helm/catalog/admission). Prefer digest promotion over tag mutability (already a Sandtrap admission rule).

`deploy.yml` is a poor fit for Argo CD GitOps bring-up; leave deploy out of the thin caller unless a narrow “nudge sync” script is intentionally wrapped.

### 5.4 Branch protection / docs updates (with the adoption PR)

Update required checks from today’s names to the union of:

**Keep requiring**

- `unit` (unless phase 2 Option B lands)
- `catalog`
- `controller`
- `postgres-integration`

**Add requiring (after green baseline)**

- `ci / build`
- `ci / lint` — **only after** lint backlog enables it (starts off)
- `security / dependencies`
- `security / sast` (if CodeQL enabled)
- `security / iac` (once `infra`/`deploy` noise is tuned)

Also update:

- `docs/Docs/Pull Request and Branch Coordination.md` — Required CI section
- `.github/PULL_REQUEST_TEMPLATE.md` — test-plan checklist
- optionally add `examples/callers/pipeline.sandtrap.yml` upstream in platform-pipeline

### 5.5 Rollout sequence (implementation PRs — not this review)

Tracked with IDs in [Platform-Pipeline Adoption Plan.md](Platform-Pipeline%20Adoption%20Plan.md):

1. **Docs (this PR):** review + adoption/backlog plan.
2. **B1 — PP:** Go 1.24 defaults merge + **pin/release `v1`**.
3. **B2 — Sandtrap adoption:** `pipeline.yml` with `enable-lint: false`; keep `test.yml` IDs; soft-fail security if needed.
4. **B4 — Dependabot** (can parallelize): `.github/dependabot.yml` for gomod + github-actions (+ optional docker).
5. **B3 — Lint backlog:** `.golangci.yml`, clear findings, then `enable-lint: true` + required check.
6. **B5 — Additive `build-image`:** beside ops publish until deliberate retirement.
7. **B6 — Naming refactor:** only if required; keep job IDs stable until then.
8. **Protection/process:** expand required checks once green; update coordination guide + PR template.

---

## 6. Risks → decided mitigations

| Topic | Decision |
|-------|----------|
| Go version skew | **Align on 1.24** in Sandtrap caller and PP defaults |
| Lint noise / no config | **`enable-lint: false`** at first adoption; backlog B3 to enable |
| Checkov scope | Start with `iac-directory: infra`; expand later |
| Renaming `unit`/`catalog`/… | **Keep IDs stable**; backlog B6 for any deliberate rename with protection updates |
| Concurrent image publish | **`build-image` additive** until ops path retired deliberately (B5) |
| PP not tagged | **Backlog B1:** pin/release `v1` before Sandtrap caller |
| Prior chat inaccessible | Adoption plan + this review are the working baseline |

---

## 7. Decision checklist (for maintainers)

- [x] **KEEP** Sandtrap domain jobs (`unit`, `catalog`, `controller`, `postgres-integration`) with **stable job IDs**
- [x] **ADD** thin caller for PP `ci` (build on; **lint off**) + `security`
- [x] Go toolchain **1.24** aligned across Sandtrap + PP defaults
- [ ] Choose phase-2 unit strategy later: **Option A** (dual) vs **Option B** (consolidate) — default A
- [x] `build-image` / `release` / `deploy` deferred; image path additive only
- [ ] After PP **`v1` pin** (B1), open Sandtrap adoption PR (B2) using §5.1

---

## Related links

- Adoption / backlog plan: [Platform-Pipeline Adoption Plan.md](Platform-Pipeline%20Adoption%20Plan.md)
- platform-pipeline enforcement standard: `PIPELINE_ENFORCEMENT.md` (upstream)
- platform-pipeline consumer guide: `docs/CONSUMER_GUIDE.md` (upstream)
- Sandtrap ADR 0003 (ops coverage / race in CI): `docs/Docs/adr/0003-migrate-ops-scripts-to-go.md`
- Sandtrap PR coordination / required CI: `docs/Docs/Pull Request and Branch Coordination.md`
