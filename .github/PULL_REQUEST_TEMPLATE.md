## Summary

<!-- What changed and why. One or two sentences. -->

## Scope

- [ ] Docs / skills only
- [ ] Application / CLI / controller code
- [ ] Infra (OpenTofu, Helm, deploy manifests)
- [ ] Migrations / database roles
- [ ] CI / repo process

## Coordination

- Base branch: `master` (or stacked on: #____)
- Overlaps with open PRs / agents? <!-- none / list PR numbers or paths -->
- Merge order notes: <!-- e.g. land after #N; rebase before merge -->

## Test plan

- [ ] CI: `unit`, `catalog`, `controller`, `postgres-integration`
- [ ] `go test ./...`
- [ ] Web changes: CI `web / lint`, `web / build`, `web / unit-test` (and `e2e`)
- [ ] Domain focus (as applicable): `go test ./internal/catalog/...` or `go test ./internal/controller/... ./internal/kubernetes/...`
- [ ] `(cd fixtures/http-api && go test ./...)`
- [ ] Postgres integration path exercised (or N/A)
- [ ] Manual / host steps (or N/A): <!-- brief -->

## Risk

<!-- Low / medium / high — call out destructive ops, schema, secrets, host bootstrap. -->
