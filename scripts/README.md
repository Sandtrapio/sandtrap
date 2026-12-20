# `scripts/`

First-party maintainer Bash entrypoints were retired in [ADR 0003](../docs/architecture/adr/0003-migrate-ops-scripts-to-go.md) Phase 6.

Use Go only:

```bash
go run ./cmd/sandtrap-ops --help
```

Third-party installers under `infra/` (for example Helm/OpenTofu download scripts) are unrelated and remain out of scope for this directory.
