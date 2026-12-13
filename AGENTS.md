# sandtrap

Instructions for any coding agent working in this repository.

- Start with the [README](README.md) and the [Maintainer Runbook](docs/Docs/Maintainer%20Runbook%20%E2%80%94%20Control%20Plane%20and%20Telemetry.md).
- Work is tracked in Linear (`SB-` issues). Identify the issue you're working from and its acceptance criteria before starting; reference it in the branch name, commits, and PR.
- Decisions are recorded as ADRs in `docs/Docs/adr/`, each linking back to its Linear issue — use these as the source for why past infrastructure and architecture choices were made.
- If a comparison between competing approaches is requested, run it as a BB comparison workflow (parallel proposals from different models, then an independent review) rather than picking one unilaterally — see [ADR 0006](docs/Docs/adr/0006-private-railway-health-probes.md) for an example of a decision made this way.
- Branch and pull request rules — including review and live-deployment authorization boundaries — are in [Pull Request and Branch Coordination](docs/Docs/Pull%20Request%20and%20Branch%20Coordination.md).
