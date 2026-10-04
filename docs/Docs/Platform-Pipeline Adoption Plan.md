# Platform-pipeline access and Sandtrap CI adoption plan

Continues the **Pipeline defaults review** plan after multi-repo access landed. The inaccessible prior chat left Phase 0–1 in progress; this document records status, accepted decisions, and the backlog before/after the thin-caller lands.

**Companion review (classification matrix):** [Platform-Pipeline CI Split Review.md](Platform-Pipeline%20CI%20Split%20Review.md)

---

## Plan status (from prior session)

| ID | Item | Status |
|----|------|--------|
| `unlock-access` | Grant Cursor GitHub App + multi-repo Cloud env for `sandtrap` + `platform-pipeline` | **Done** (both repos readable in this environment) |
| `inventory-platform` | Inventory consumer guide, reusable workflows, inputs, extension points | **Done** — see review §1 |
| `inventory-sandtrap` | Finalize Sandtrap CI from `test.yml` + branch-protection docs | **Done** — see review §2 |
| `classify-matrix` | Produce move/keep/add matrix | **Done** — see review §3–4 |
| `adoption-sketch` | Sketch thin caller + local domain jobs | **Done** — see review §5; refined below |

Original Phase 0 blockers (WSL-only path, Cursor App 404 on `platform-pipeline`) are cleared for Cloud Agents on the multi-repo env. Actions “accessible from other repositories” remains a separate admin concern for runtime `uses:` and is still a prerequisite for the adoption PR.

---

## Accepted decisions (pre-merge callouts)

These supersede soft suggestions in the first draft of the review where they conflict.

| Decision | Detail |
|----------|--------|
| **Go toolchain** | Align on **Go 1.24** everywhere: Sandtrap module (`go 1.24`), thin-caller `go-version: "1.24.x"`, and platform-pipeline workflow defaults (`1.24.x`, not `1.23.x`). |
| **Lint at first adoption** | Sandtrap caller sets `enable-lint: false`. Do **not** turn on `ci / lint` until a dedicated backlog item lands `.golangci.yml` (or equivalent) and clears findings. |
| **Domain job IDs** | Keep `unit`, `catalog`, `controller`, `postgres-integration` **stable**. Any rename/remove is an explicit later task with branch-protection + docs updates — not part of v1 adoption. |
| **Actions `build-image`** | **Additive only** until maintainer `sandtrap-ops image publish` is deliberately retired. Dual publish paths are OK temporarily. |
| **PP version pin** | Consumers must not pin `@main`. platform-pipeline owns a release task: tag `v1.0.0` + float `v1` after Layer-2 merges. |

---

## Target shape (v1 adoption — still deferred until PP `v1` exists)

```text
sandtrap/.github/workflows/
├── pipeline.yml   # thin caller → platform-pipeline ci + security
└── test.yml       # KEEP: unit / catalog / controller / postgres-integration
```

Phase-1 caller contract (authoritative sketch):

```yaml
jobs:
  ci:
    uses: stbulmer/platform-pipeline/.github/workflows/ci.yml@v1
    with:
      language: go
      go-version: "1.24.x"
      enable-lint: false          # backlog: enable after lint baseline
      enable-unit-test: false     # Sandtrap `unit` job remains authoritative
      # enable-build defaults true

  security:
    uses: stbulmer/platform-pipeline/.github/workflows/security.yml@v1
    with:
      language: go
      enable-iac: true
      iac-directory: "infra"
```

Extension contract: shared checks come from PP stable names (`ci / build`, `security / …`); Sandtrap-required domain checks keep today’s job IDs so stacked PRs and future rulesets do not break.

**Out of scope for v1:** replacing Argo CD / host bootstrap with GHA CD; retiring `sandtrap-ops` image publish; renaming domain jobs.

---

## Backlog (ordered work after the review merges)

Track these as follow-up issues/PRs. Do not block the review doc on implementation.

### B1 — platform-pipeline: pin / release `v1` (upstream)

**Repo:** `stbulmer/platform-pipeline`  
**Why:** Sandtrap (and other consumers) cannot adopt without a pin; `@main` is forbidden for production callers.

- [ ] Merge Layer-2 reusable workflows ([PR #1](https://github.com/stbulmer/platform-pipeline/pull/1) + Go 1.24 default bump)
- [ ] Tag annotated `v1.0.0` and float major tag `v1` per upstream `docs/VERSIONING.md`
- [ ] Confirm private Actions access for `sandtrap` (and other consumers)
- [ ] Record the pin string Sandtrap will use (`@v1` or `@v1.0.0`)

### B2 — Sandtrap: thin-caller adoption PR

**Repo:** `stbulmer/sandtrap`  
**Depends on:** B1

- [ ] Add `.github/workflows/pipeline.yml` per the sketch above (`go-version: "1.24.x"`, `enable-lint: false`, `enable-unit-test: false`)
- [ ] Leave `.github/workflows/test.yml` job IDs unchanged
- [ ] Soft-land security if needed (`fail-on-findings: false` until baselines exist)
- [ ] Do **not** expand branch-protection required checks until green
- [ ] Update PR template / coordination doc only when checks become required

### B3 — Sandtrap: enable lint and clear findings

**Repo:** `stbulmer/sandtrap`  
**Depends on:** B2 green with lint still off

- [ ] Add `.golangci.yml` (or agreed config) matching team standards
- [ ] Run golangci-lint locally / in a draft PR; fix or intentionally suppress issues
- [ ] Flip caller to `enable-lint: true`
- [ ] After sustained green, add `ci / lint` to required checks + docs

### B4 — Sandtrap: enable Dependabot (version bumps)

**Repo:** `stbulmer/sandtrap`  
**Why:** Easy bumps for Go modules, GitHub Actions, and (later) Docker base images — complementary to PP security scanners.

- [ ] Add `.github/dependabot.yml` covering at least:
  - `gomod` (root + fixture modules if desired)
  - `github-actions`
  - optional `docker` for root/`fixtures` Dockerfiles
- [ ] Choose weekly schedule + PR limits so agent/human review stays manageable
- [ ] Confirm Dependabot can open PRs against `master` with existing CI

### B5 — Sandtrap: Actions `build-image` additive path

**Repo:** `stbulmer/sandtrap` (+ PP already provides the workflow)  
**Depends on:** B1–B2; digest handoff design

- [ ] Add optional `build-image` job to `pipeline.yml` (push to `master` / tags only)
- [ ] Keep `sandtrap-ops image publish` as the maintainer path until digests in Helm/catalog match
- [ ] Explicit retirement checklist before deleting the ops publish path (compare digests, Argo sync, admission)

### B6 — Sandtrap: job-ID / naming refactor (deliberate only)

**Repo:** `stbulmer/sandtrap`  
**Trigger:** only if rulesets or PP naming force a rename — **not** for cosmetics

- [ ] Propose new IDs and mapping from `unit` / `catalog` / `controller` / `postgres-integration`
- [ ] Update `.github/workflows/test.yml`, branch protection / rulesets, coordination doc, PR template in **one** coordinated change
- [ ] Prefer dual-run or alias period if GitHub check renaming would strand open stacked PRs

### B7 — Optional later

- Consolidate unit into `ci / unit-test` via `test-command` (review Option B) — only if dual checks are costly
- IaC directory expand (`deploy/` in addition to `infra/`)
- `release.yml` with multi-binary `package-command`
- Upstream PP: optional service-container input if a second consumer needs Postgres-style integration
- CodeQL / Advanced Security enablement before requiring `security / sast`

---

## Rubric reminder (Phase 2)

Still the decision tests for any new check:

1. **Platform default** — generic across repos  
2. **Platform optional module** — toggled by input  
3. **Consumer / Sandtrap-only** — domain naming, fixtures, ops coverage, GitOps/host  
4. **Gap to upstream** — promote into PP when other projects need it  
5. **Gap to adopt** — turn on from PP without forking YAML  

---

## Execution order (when implementing)

1. ~~Phase 0 access~~ — done  
2. ~~Inventory + matrix + adoption sketch~~ — done (this PR’s docs)  
3. **Accept matrix** (maintainer) — checklist in the review doc  
4. **B1** PP Go 1.24 default + merge + **pin `v1`**  
5. **B2** Sandtrap thin caller (`enable-lint: false`)  
6. **B4** Dependabot (can parallelize with B2/B3)  
7. **B3** Lint enablement + clear findings  
8. **B5** Additive `build-image` when ready  
9. **B6** Naming refactor only if required  

---

## What this plan still does *not* do

- No Sandtrap workflow migration until B1 completes and the matrix stays accepted  
- No assumption that Actions consumer access equals Cursor App read access (both are required for different reasons; App access is done here)  
- No big-bang rename of domain jobs  
- No replacement of Argo CD / `sandtrap-ops` with GHA CD in v1  
