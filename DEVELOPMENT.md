# Development guide

How XrayKeeper Core is built, for people who change its code. To install and run a server, start with the [README](README.md).

## Architecture summary

`xraykeeper` is a local Go CLI control plane for Xray (`VLESS + REALITY`) servers.

Core model:

- local desired state: SQLite in `~/.xraykeeper/xraykeeper.db`
- remote runtime: Docker Compose in `/opt/xraykeeper`
- control channel: SSH/SCP only
- runtime sidecar: `xraykeeper-agent` for health, stats, quota, and runtime operations
- optional monitoring stack: Prometheus, Alertmanager, Grafana, node_exporter, cAdvisor, `xraykeeper-telegram-bot`

```mermaid
flowchart LR
  subgraph local["Operator's computer"]
    cli["xraykeeper CLI<br/>cmd/xraykeeper"]
    db[("SQLite<br/>~/.xraykeeper/xraykeeper.db")]
    ansible["Ansible<br/>optional host setup"]
  end
  subgraph host["VPN host: Docker Compose in /opt/xraykeeper"]
    xray["Xray<br/>443/tcp"]
    agent["xraykeeper-agent<br/>loopback only"]
    monitoring["Monitoring<br/>optional"]
  end
  clients["Clients"]
  cli --- db
  cli -->|"SSH: render, upload, apply"| host
  ansible -->|"packages, firewall, SSH"| host
  agent -->|"users, quotas, statistics"| xray
  monitoring -->|metrics| agent
  clients -->|VLESS| xray
```

An optional entry server adds HAProxy in front of several VPN hosts. See [high availability](docs/ha.md).

## Responsibility split

- `ansible/`: host bootstrap and security baseline
- `cmd/xraykeeper` + `internal/cli`: runtime lifecycle and operator workflows
- `cmd/xraykeeper-agent`: runtime API and metrics collector, subscription delivery, certificate renewal
- `cmd/xraykeeper-telegram-bot`: monitoring and operator audit interface

## Repository map

```text
cmd/xraykeeper, cmd/xraykeeper-agent, cmd/xraykeeper-telegram-bot   programs
internal/cli                                                        commands
internal/deploy, ssh, backup, doctor                                work on a server
internal/certificate                                                TLS certificate, runs on the server
internal/xraycfg, xrayapi, haproxy, ha                              Xray and HAProxy configuration
internal/model, store, stats, subscription                          users, state, quotas, subscriptions
internal/machine, operations, deskmonitor                           protocol and background work for Desk
internal/probe, observation, integrations                           connection checks
ansible/                                                            optional host setup
docs/                                                               documentation and the project site
tests/                                                              end-to-end and CI checks
```

Runtime image defaults are centralized in `internal/defaults/images.go`.
Example env files are checked against that source in tests.

## Runtime shape

Base runtime:

- `xray` (public `443/tcp`)
- `xraykeeper-agent` (loopback host bind only)

Monitoring runtime is separate (`docker-compose.monitoring.yml`) and optional.

Security-sensitive defaults:

- Xray API is internal-only.
- `xraykeeper-agent` host endpoint is loopback-bound.
- `xraykeeper-telegram-bot` defaults to owner-only access for sensitive actions.
- structured logging redacts secret-like key/value payloads and `vless://` links.
- backup retention is automatic.

## High-impact areas

- SSH command construction and quoting
- runtime API operations vs full deploy behavior
- quota synchronization and blocked-user state transitions
- Telegram callback flow and owner-only controls
- deploy sequencing and preflight safety checks
- cleanup sequencing and confirmation guards
- avoiding secret leakage in logs and command traces

## Invariants

- SSH execution path and host-key behavior
- runtime/config consistency between DB, render, and deploy
- rolling 30d quota behavior and unblock flows
- `xraykeeper-agent` HTTP API compatibility
- cleanup boundary: runtime cleanup must not remove host-level policy or packages

## Validation commands

```bash
./scripts/repo_hygiene_check.sh
./scripts/validate_github_templates.sh
go test ./...

cd ansible
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/example/hosts.yml playbooks/bootstrap.yml --syntax-check
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/example/hosts.yml playbooks/security.yml --syntax-check
```

## Embedded runtime files

`make build` puts the Linux `xraykeeper-agent` and `xraykeeper-telegram-bot` binaries inside the `xraykeeper` executable. After the build, `xraykeeper` needs neither Go nor the source folder. Set `XRAYKEEPER_REPO_ROOT` only for a development build without these files, or to deploy to an architecture that is not embedded:

```bash
export XRAYKEEPER_REPO_ROOT=/absolute/path/to/xraykeeper
xraykeeper deploy <server>
```

## Documentation

The [documentation index](docs/README.md) lists all pages. The project site shows some files from `docs/`, so keep their names when you edit them. Put reference material in `docs/`, not in the README.

## Release files

`make release-files` builds the archives of a release into `dist/`: one per system with the CLI, the license and the notices of every library inside, `.deb` and `.rpm` files for Linux, and `checksums.txt`. The release workflow builds the same files, tries each one on its own system and publishes them together with a short version of the changelog entry. A published release cannot be changed, so a mistake needs a new version. The [Homebrew and Scoop packages](https://github.com/agentram/homebrew-tap) follow a new release by themselves within a day.

The packaging stops when a library under the GPL or the AGPL gets into the program. Its terms would then cover the whole archive.
