# Testing strategy

This project uses fast unit tests with mocked orchestration boundaries.

## Coverage areas

- Xray config rendering and validation (`internal/xraycfg`)
- model validation (`internal/model`)
- deploy orchestration sequencing (`internal/deploy`)
- SSH command and copy behavior (`internal/ssh`)
- stats and quota logic (`internal/stats`)
- local and remote SQLite stores (`internal/store/local`, `internal/store/remote`)
- CLI behavior and flag validation (`internal/cli`)
- logging redaction and sensitive output filtering (`internal/logx`)

## Out of scope for unit tests

- real SSH sessions
- real remote hosts
- real Docker daemon interactions
- real Xray runtime processes

Use the integration suites below and operator rollout checks for these boundaries.

## Local test commands

```bash
go test ./...
go test -covermode=atomic -coverprofile=coverage.out ./...
go tool cover -func=coverage.out
make test-race
```

Makefile shortcuts:

```bash
make test
make test-cover
make test-race
```

The race target disables `checkptr` only for the pinned Xray VLESS package, whose Vision implementation inspects TLS connections through reflect-based pointer access. Race instrumentation remains enabled, including the native client traffic tests. Built-in probes reject XHTTP; its pinned client implementation has an upstream race in the stream reader. XHTTP client configurations can still be exported for a separate checker process.

## CI expectations

- Before merge, `ci.yml` runs build, vet, unit tests with coverage, lint, config checks,
  the fast end-to-end checks and the Ansible checks. Nothing reruns after merge.
- `release-candidate.yml` runs the Docker matrix (file permissions, client core compatibility,
  HA failover) once per release candidate: add the `release-candidate` label to the pull
  request or start it by hand. It records evidence for the tested tree.
- A release reuses that evidence when the released tree is the same; otherwise the release
  workflow runs the Docker matrix before publishing.
- Uploaded artifacts hold coverage and counters only. `scripts/check_artifacts.py` fails the
  build when an artifact or release archive contains runner paths, host names or addresses
  (`make artifact-check-test` tests the check itself).


## End-to-end checks

Run `make e2e-cli` for the local workspace, access lifecycle, subscription
delivery and observer, `make e2e-tools` for the pinned Checker and Knife
integrations, and `make e2e-ha` for HAProxy failover and recovery.
These checks use temporary state. GitHub Actions runs `make e2e-tools` before merge and
`make e2e-ha` in the release-candidate workflow.
