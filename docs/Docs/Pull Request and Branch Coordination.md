# Pull Request and Branch Coordination

How maintainers and agents land work on `sandtrap` without stepping on each other. Product/ops procedures stay in the [Maintainer Runbook](Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md); this note is only about GitHub flow.

## Goals

- Keep `master` always green and linear enough to bisect.
- Make parallel PRs cheap to rebase and review.
- Prefer one concern per PR so agents and humans can serialize merges safely.

## Branch and PR conventions

| Kind | Pattern | Notes |
| --- | --- | --- |
| Cursor agents | `cursor/<short-topic>-xxxx` | One agent task → one branch → one PR |
| Other agents | `codex/<short-topic>` (or similar) | Same rule: no multi-topic dumps |
| Human features | `feature/<short-topic>` | Prefer small vertical slices |
| Chores | `chore/<short-topic>` | Docs, skills, repo hygiene |

- Open as **draft** until CI is green, then mark ready.
- Prefer **squash merge** into `master` (repo setting once enabled).
- After merge, delete the head branch (enable “Automatically delete head branches”).
- Do not force-push `master`. Rewrite agent feature branches only when updating against `master`.

## Parallel PR rules

1. **Non-overlapping paths first.** Docs/skills can land beside code PRs when they do not touch the same files.
2. **After every merge to `master`,** update remaining open PRs (`Update branch` / rebase) before merging the next one.
3. **Dependent work:** open PR B against PR A’s branch (stacked). After A merges, retarget B to `master` and rebase.
4. **One writer per hot path.** Do not start a second agent on `internal/`, `migrations/`, or `infra/` while another PR already owns those paths unless the second is explicitly stacked or narrowly scoped.
5. **Conflict ownership.** Whoever merges first owns telling the other PR to rebase; do not merge a stale PR that failed the “up to date with master” check.

## Recommended labels

Create these under **Issues → Labels** (once). Use them on every PR:

| Label | Use |
| --- | --- |
| `area:docs` | Docs vault, README, skills |
| `area:cli` | `cmd/`, CLI UX |
| `area:controller` | Controller / lifecycle / Kubernetes glue |
| `area:infra` | OpenTofu, Helm, deploy manifests, scripts |
| `area:db` | Migrations, roles, Postgres contracts |
| `area:ci` | Workflows, repo process |
| `risk:migration` | Schema or privilege changes |
| `risk:host` | Host bootstrap, K3s, backup/restore |
| `blocked` | Waiting on another PR, decision, or environment |
| `ready` | CI green, conflicts resolved, OK to squash-merge |

## Required CI (once branch protection is on)

Workflow: `.github/workflows/test.yml`

Required status checks to configure on `master`:

- `unit`
- `catalog` — fixture / `internal/catalog` domain
- `controller` — controller / Kubernetes / CLI domain
- `postgres-integration`

Job names are the check names GitHub shows. Renaming jobs breaks the protection rule until you update Settings. Domain jobs always run so stacked PRs each get a named check (catalog-focused PRs still run `controller`, and vice versa; failures stay visible).

## Maintainer checklist before merging

1. PR template filled (scope, coordination, tests, risk).
2. Labels set; `blocked` cleared.
3. Both required checks green.
4. Branch up to date with `master`.
5. No unresolved review threads.
6. Squash-merge; confirm head branch deleted.

## Stale branch cleanup

Merged PR heads should disappear automatically after “delete head branches” is enabled. Periodically:

```bash
git fetch --prune origin
git branch -r --merged origin/master
```

For squash-merged agent branches that linger, delete by name after confirming the PR is merged:

```bash
git push origin --delete <branch>
```

## GitHub Settings (manual)

Agents cannot change repository Settings with the usual integration token. Apply these in the GitHub UI on `stbulmer/sandtrap`.

### A. Pull request merge hygiene

**Settings → General → Pull Requests**

| Setting | Value |
| --- | --- |
| Allow merge commits | Off (optional but preferred) |
| Allow squash merging | On — default title: PR title |
| Allow rebase merging | Off (optional but preferred) |
| Always suggest updating pull request branches | On |
| Allow auto-merge | On |
| Automatically delete head branches | On |

Leave “Allow suggestions from Copilot / Allow auto-merge” only if those controls appear and you want them; auto-merge is the useful one for agent PRs after CI is green.

### B. Branch protection on `master`

**Settings → Branches → Add branch protection rule**

- Branch name pattern: `master`
- Require a pull request before merging: **On**
  - Required approvals: **0** while solo (or leave unchecked if the UI allows PR-required without approvals)
  - Dismiss stale pull request approvals when new commits are pushed: On if you use approvals later
- Require status checks to pass before merging: **On**
  - Require branches to be up to date before merging: **On**
  - Status checks to add: `unit`, `catalog`, `controller`, `postgres-integration`
    - Tip: open any PR once so the checks appear in the search box, then add them here
- Require conversation resolution before merging: **On**
- Do not allow bypassing the above settings: On if you want no admin bypass (solo maintainers often leave bypass available for emergencies)
- Restrict who can push to matching branches: optional; yourself only
- Allow force pushes: **Off**
- Allow deletions: **Off**

Private Free repositories use **classic branch protection**. Repository **rulesets** need GitHub Pro (or a public repo). Skip rulesets until you upgrade.

### C. Labels

**Issues → Labels → New label** — create the table in [Recommended labels](#recommended-labels).

### D. Optional later

| Upgrade | When |
| --- | --- |
| GitHub Pro + rulesets | Path-based rules, clearer bypass lists |
| CODEOWNERS | Second human reviewer exists |
| Environments | Real deploy workflows need approval gates |
| Signed commits / linear history | Stronger audit needs |