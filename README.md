# OVPN

[![Go Quality](https://github.com/agentram/ovpn/actions/workflows/ci.yml/badge.svg?event=pull_request)](https://github.com/agentram/ovpn/actions/workflows/ci.yml)
[![Security](https://github.com/agentram/ovpn/actions/workflows/security.yml/badge.svg)](https://github.com/agentram/ovpn/actions/workflows/security.yml)

**Run your own VPN on your own server.** OVPN installs [Xray](https://github.com/XTLS/Xray-core) (VLESS + REALITY) on a Linux host over SSH, gives each person a link or QR code, and helps you check, back up and restore the server.

There is no web panel to expose and no account to create: servers, users and keys are kept on your computer.

[Quick start](#quick-start) · [Documentation](docs/README.md) · [Client setup](docs/clients.md) · [Project site](https://agentram.github.io/ovpn/) · [Release 1.21.0](https://github.com/agentram/ovpn/releases/tag/1.21.0)

## How it works

```mermaid
flowchart LR
  subgraph you["Your computer"]
    core["OVPN Core<br/>(command line)"]
    desk["OVPN Desk<br/>(desktop app)"]
    state[("~/.ovpn<br/>servers, users, keys")]
  end
  server["Your server<br/>Xray in Docker"]
  subgraph people["People you share with"]
    phone["O Tunnel<br/>Android, iOS"]
    other["Other VLESS clients"]
  end
  core --- state
  desk --- state
  core -->|SSH| server
  desk -->|SSH| server
  phone -->|VPN| server
  other -->|VPN| server
```

| Project | What it is for |
| --- | --- |
| **OVPN Core** (this repository) | The command line and everything that runs on the server |
| [OVPN Desk](https://github.com/agentram/ovpn-desktop-manager) | The same work in a desktop app, with Core built in |
| [O Tunnel for Android](https://github.com/agentram/ovpn-android-client) | Phone app: scan a code and connect |
| [O Tunnel for iOS](https://github.com/agentram/ovpn-ios-client) | The same app for iPhone |

You need only Core and any compatible client. The other projects make daily use easier.

![OVPN Desk overview with demo servers and users](docs/images/desk-overview.png)

*OVPN Desk with demo data. It uses the same servers and users as the command line.*

## What you need

- A computer with Linux or macOS, Git, Make and Go `1.27.5+`. Core ships as source.
- A clean server with Debian `12+` or Ubuntu `22.04+` and SSH key access. The user must be `root` or have passwordless `sudo`.
- Port `443/tcp` free on the server and open in the firewall of the server and the provider.
- A domain name that points to the server. An IP address is enough for a first try, but [subscriptions](docs/subscriptions.md) and the [TLS profile](docs/transports.md) need a domain.

## Quick start

### 1. Build the command line

```bash
git clone --branch 1.21.0 --depth 1 https://github.com/agentram/ovpn.git
cd ovpn
make build
./ovpn version
```

The last command prints `1.21.0`. The result is one file, `ovpn`; Docker is not needed on your computer.

### 2. Check that you can reach the server

```bash
ssh -i <ssh-private-key> root@<server-ip>
```

On the first connection, compare the fingerprint with the one in your provider's console, accept it and log out. OVPN refuses servers whose key is not known.

### 3. Install the server

```bash
./ovpn server add \
  --name <server> \
  --host <server-ip> \
  --domain <domain> \
  --ssh-user root \
  --ssh-identity <ssh-private-key>

./ovpn server init <server>
./ovpn doctor <server>
```

`server add` only saves the server on your computer. `server init` installs Docker if it is missing and starts the VPN. `doctor` checks the result: no line should say `FAIL`.

### 4. Create access for a person

```bash
./ovpn user add --username <user>
./ovpn user link --server <server> --username <user>
```

You get a personal `vless://` link and a QR code in the terminal. Both are secrets: anyone who has them can use the VPN as this person.

### 5. Connect

Scan the QR code or paste the link in a client app, connect and open any website. The [client guide](docs/clients.md) ([Russian](docs/clients-ru.md)) shows each step for iOS, Android, Windows and macOS.

You can also test the same access from your computer, without a client app:

```bash
./ovpn user probe --server <server> --username <user>
```

Something does not work? See [troubleshooting](docs/troubleshooting.md).

## What you can do

| Task | Start with | Details |
| --- | --- | --- |
| Limit traffic or set an end date | `ovpn user quota-set`, `ovpn user expiry-set` | [Users](docs/cli.md#user-lifecycle) |
| Give one link or code that keeps profiles up to date | `ovpn user subscription create` | [Subscriptions](docs/subscriptions.md) |
| Add a second way to connect for difficult networks | `ovpn server profile enable` | [Transport profiles](docs/transports.md) |
| Put one entry address in front of several servers | `ovpn server backend attach` | [High availability](docs/ha.md) |
| See graphs and get Telegram alerts | `ovpn server monitor up` | [Monitoring](docs/monitoring.md) |
| Find out why a person cannot connect | `ovpn user diagnose` | [Troubleshooting](docs/troubleshooting.md) |
| Back up, restore, upgrade or remove a server | `ovpn server backup` | [Upgrades and recovery](docs/upgrades.md) |
| Move a server to a new address | `ovpn server set-host` | [Server lifecycle](docs/cli.md#move-a-server-to-a-new-address) |
| Harden a production host | Ansible playbooks | [Host setup](README.ansible.md) |

Add `--dry-run` to see what a command would do before you run it.

## Good to know

- **Limits.** Each person gets 300 GB per server in a rolling 30-day window unless you set another limit.
- **Users are shared between servers.** `user add` creates the person on every enabled server. Links are made per server.
- **Blocked by default.** BitTorrent and public trackers do not work through the VPN. See the [security model](docs/security.md).
- **Back up your computer too.** `~/.ovpn` holds the keys and the user list. Without it you cannot manage your servers.
- **No profile is unblockable.** Keep a second profile ready if your network interferes with VPN traffic.

## Documentation

The [documentation index](docs/README.md) lists every guide, for operators and for developers. The most used ones:

- [Command guide](docs/cli.md)
- [Troubleshooting](docs/troubleshooting.md)
- [Security model](docs/security.md)
- [Development](DEVELOPMENT.md) and [contributing](CONTRIBUTING.md)

## Help and news

- Questions and ideas: [Discussions](https://github.com/agentram/ovpn/discussions)
- Bugs and feature requests: [Issues](https://github.com/agentram/ovpn/issues)
- Security problems: [report privately](SECURITY.md), not in a public Issue
- News: [@OVPN_project on X](https://x.com/OVPN_project)
- Support the project: [donation page](https://agentram.github.io/ovpn/donate/)

Remove links, QR codes, addresses and keys from anything you post.

## License

OVPN Core is licensed under the [Apache License 2.0](LICENSE), which permits commercial use under its terms. Third-party components keep their own licenses. Versions before 1.13.2 keep their original license. OVPN Desk and O Tunnel have a different, non-commercial license; see their repositories.
