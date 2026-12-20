---
name: docker-health-check
description: Check the local Sandtrap environment across Docker Desktop, WSL2, Kubernetes, Compose, and repository files, or safely remove a labeled disposable test container. Use for repeated Docker, WSL.exe, kubectl, content-reading, environment-diagnostic, and test-cleanup requests; do not use for arbitrary shell execution or production cleanup.
---

# Sandtrap Environment Check

Use the installed trusted helper at `C:\Users\bulme\.codex\bin\sandtrap-check.exe`. Its subcommands expose a fixed command surface so repeated checks can share narrow Codex approval rules. Do not use `go run`, a repository-local script, generic `wsl.exe`, or a PowerShell command string when the helper covers the request.

## Select a mode

- Docker health: `sandtrap-check.exe docker`. Add `--compose`, `--container <name-or-id>`, or `--logs` only when those details are requested. `--logs` requires a container and is bounded to 200 lines.
- WSL health: `sandtrap-check.exe wsl`.
- Kubernetes health: `sandtrap-check.exe kubernetes`. Add `--events` when recent `sandtrap-system` events are relevant.
- Repository content: `sandtrap-check.exe file <repo-relative-path>`. Use this for repeated content requests when ordinary sandboxed file access is unavailable or causes approval churn. It rejects absolute paths, traversal, symlinks, directories, and files larger than 1 MiB.
- Test cleanup: `sandtrap-check.exe cleanup [--force] <container>` only under the authorization rules below.

Run the minimum mode that answers the request. Batch related checks in one helper invocation instead of issuing equivalent commands with different flag ordering.

Treat a nonzero command result as evidence, not authorization to repair or clean up. Do not edit files, restart services, pull images, build images, create containers, or remove Docker objects unless the user separately requests that mutation.

For ordinary repository reads already permitted by the sandbox, prefer direct file access or `rg`. Do not request host escalation merely to run `Get-Content` on a repository file. Never solve a content prompt by allowing generic `pwsh.exe -Command`, `wsl.exe`, `bash`, or `cat` prefixes.

If the installed helper is missing, report that installation problem. Do not silently fall back to an equally privileged mutable script.

## Disposable test-container cleanup

Cleanup is permitted only when the user explicitly requests disposal or explicitly requests a test workflow whose expected cleanup includes disposal. Never infer cleanup permission from a request to check, inspect, diagnose, or verify.

Use only `sandtrap-check.exe cleanup [--force] <container>`. The helper resolves one container, verifies the exact label `com.sandtrap.disposable-test=true`, then removes that inspected container by immutable ID. It does not remove volumes, images, or networks. Use `--force` only when the authorized disposable test container is still running and must be stopped.

Never bypass the helper with `docker rm`, `docker container rm`, `docker compose down`, or a prune command. Refuse cleanup if the helper rejects the label or cannot inspect exactly one container. Do not add or change a label to make an existing container eligible.

Create eligible test containers with the label at creation time. Prefer Docker's `--rm` lifecycle for truly ephemeral tests when the test command itself is authorized.

## Reporting

Report:

- whether the Docker daemon is reachable;
- whether WSL and the K3s Kubernetes API are reachable when checked;
- unhealthy or failed commands with their exit codes;
- relevant container or Compose state;
- which repository-relative file was read;
- whether any mutation occurred; and
- for cleanup, the removed container name and immutable ID.

Do not dump unbounded logs or repeat secrets that appear in Docker configuration or output.
