<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="docs/images/hero-light.svg">
    <img src="docs/images/hero-dark.svg" width="100%" alt="XrayKeeper: your own VPN on your own server">
  </picture>
</h1>

<p align="center">
  <a href="https://github.com/agentram/xraykeeper/stargazers"><img src="https://img.shields.io/github/stars/agentram/xraykeeper?style=flat&logo=github&color=4c7dff" alt="GitHub stars"></a>
  <a href="https://github.com/agentram/xraykeeper/actions/workflows/ci.yml"><img src="https://github.com/agentram/xraykeeper/actions/workflows/ci.yml/badge.svg?event=pull_request" alt="Go Quality"></a>
  <a href="https://github.com/agentram/xraykeeper/actions/workflows/security.yml"><img src="https://github.com/agentram/xraykeeper/actions/workflows/security.yml/badge.svg" alt="Security"></a>
  <a href="https://github.com/agentram/xraykeeper/releases/latest"><img src="https://img.shields.io/github/v/release/agentram/xraykeeper?color=4c7dff" alt="Latest release"></a>
  <a href="https://x.com/OVPN_project"><img src="https://img.shields.io/badge/news-@OVPN__project-111a30?logo=x" alt="News on X"></a>
  <a href="https://github.com/agentram/xraykeeper/commits/main"><img src="https://img.shields.io/github/last-commit/agentram/xraykeeper?color=2fd98b" alt="Last commit"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-4c7dff" alt="License: Apache-2.0"></a>
</p>

**Run your own VPN on your own server.** XrayKeeper installs [Xray](https://github.com/XTLS/Xray-core) (VLESS + REALITY) on a Linux host over SSH, gives each person a link or QR code, and helps you check, back up and restore the server.

Xray is the VPN server program. VLESS is its protocol, and REALITY makes the traffic look like a visit to an ordinary HTTPS site.

There is no web panel to expose and no account to create: servers, users and keys are kept on your computer.

[Quick start](#quick-start) · [Documentation](docs/README.md) · [Client setup](docs/clients.md) · [Project site](https://agentram.github.io/xraykeeper/) · [Release 2.0.0](https://github.com/agentram/xraykeeper/releases/tag/2.0.0)

## How it works

```mermaid
flowchart LR
  you["Your computer<br/>XrayKeeper Core or XrayKeeper Desk"] -->|"1. installs over SSH"| server["Your server"]
  you -.->|"2. QR code or link"| phone["Phone or computer<br/>with a VPN app"]
  phone -->|"3. VPN"| server
  server --> net["Internet"]
```

The list of servers, users and keys stays on your computer in `~/.xraykeeper`.

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/images/quick-start-light.svg">
  <img src="docs/images/quick-start-dark.svg" alt="Terminal: add a server, install it, check it, add a user and get a link with a QR code">
</picture>

*From an empty server to a QR code, with sample names and shortened output.*

## Is it for you?

**Choose XrayKeeper if** you want:

- your own Xray servers without a web panel that the internet can reach;
- one place for all servers and users: the command line, or [XrayKeeper Desk](https://github.com/agentram/xraykeeper-desk) if you prefer a window;
- [several connection profiles](docs/transports.md), so you can switch when a network blocks one: VLESS with REALITY, TLS on your own domain, or encrypted XHTTP;
- checks that test a real person's access, and backups that bring a lost server back.

**Limits:** there is no speed limit per person, and the state is on one computer: back up `~/.xraykeeper`.

## The XrayKeeper projects

| Project | What it is for |
| --- | --- |
| **XrayKeeper Core** (this repository) | The command line and everything that runs on the server |
| **[XrayKeeper Desk](https://github.com/agentram/xraykeeper-desk)** ([try it in the browser](https://agentram.github.io/xraykeeper/demo/)) | The same work in a desktop app for macOS, Windows and Linux, with Core built in |
| **[XrayKeeper Tunnel for Android](https://github.com/agentram/xraykeeper-android)** ([see the demo](https://agentram.github.io/xraykeeper/demo/#phones)) | Phone app: scan a code and connect ([download the APK](https://github.com/agentram/xraykeeper-android/releases/latest/download/xraykeeper-tunnel-android.apk)). A version for iPhone is in development |

You need only Core. Your users can keep their VPN app: XrayKeeper creates standard VLESS links and [subscriptions](docs/subscriptions.md) that any app with VLESS support accepts ([client guide](docs/clients.md)). A subscription is one link for all servers; the app refreshes the list by itself when you add or replace a server.

![XrayKeeper Desk overview with demo servers and users](docs/images/desk-overview.png)

*XrayKeeper Desk with demo data. It uses the same servers and users as the command line.*

## What you need

- A computer with macOS, Linux or Windows. Docker is not needed on it.
- A clean server with Debian `12+` or Ubuntu `22.04+` and SSH key access. The user must be `root` or have passwordless `sudo`.
- Port `443/tcp` free on the server and open in the firewall: allow incoming TCP 443 in the provider's panel, and run `sudo ufw allow 443/tcp` if the server uses `ufw`. If a network blocks this port, [another profile](docs/transports.md) uses its own.
- A domain name that points to the server. No domain yet? Use the IP address of the server in its place for a first try; [subscriptions](docs/subscriptions.md) and the [TLS profile](docs/transports.md) need a domain.

## Quick start

### 1. Get the command line

| Your computer | File |
| --- | --- |
| macOS, Apple silicon | [xraykeeper-macos-arm64.tar.gz](https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-macos-arm64.tar.gz) |
| macOS, Intel | [xraykeeper-macos-amd64.tar.gz](https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-macos-amd64.tar.gz) |
| Linux, x86-64 | [xraykeeper-linux-amd64.tar.gz](https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-linux-amd64.tar.gz) |
| Linux, ARM64 | [xraykeeper-linux-arm64.tar.gz](https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-linux-arm64.tar.gz) |
| Windows, x86-64 | [xraykeeper-windows-amd64.zip](https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-windows-amd64.zip) |

On macOS and Linux these commands download and unpack it. Put the name of your file in the second line:

```bash
mkdir -p xraykeeper-cli && cd xraykeeper-cli
curl -fL https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-macos-arm64.tar.gz | tar -xz
./xraykeeper version
```

On Windows, in PowerShell:

```powershell
mkdir -Force xraykeeper-cli; cd xraykeeper-cli
curl.exe -fLO https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-windows-amd64.zip
tar -xf xraykeeper-windows-amd64.zip
./xraykeeper version
```

The result is one program that needs nothing else on your computer except `ssh`, which all three systems have. In PowerShell, write the commands below on one line without `\`, and use `$HOME` instead of `~`.

The files are not signed by Apple or Microsoft: if the system refuses to open one, see [the program does not start](docs/troubleshooting.md#the-program-does-not-start). You can also [build it from source](docs/upgrades.md#build-from-source).

### 2. Check that you can reach the server

```bash
ssh -i <ssh-private-key> root@<server-ip>
```

No key yet? Run `ssh-keygen -t ed25519` and add the contents of `~/.ssh/id_ed25519.pub` in your provider's console; the private key is `~/.ssh/id_ed25519`. If the key has a passphrase, run `ssh-add ~/.ssh/id_ed25519` first, because XrayKeeper cannot ask for it. On Windows, start the agent first in PowerShell as administrator: `Set-Service ssh-agent -StartupType Automatic; Start-Service ssh-agent`.

On the first connection, compare the fingerprint with the one in your provider's console, accept it and log out. XrayKeeper refuses servers whose key is not known.

### 3. Install the server

Replace the values in angle brackets, for example `--name home --host 203.0.113.10 --domain vpn.example.com --ssh-identity ~/.ssh/id_ed25519`. The name is yours to choose; use the same one wherever you see `<server>`.

```bash
./xraykeeper server add \
  --name <server> \
  --host <server-ip> \
  --domain <domain> \
  --ssh-user root \
  --ssh-identity <ssh-private-key>

./xraykeeper server test <server>
./xraykeeper server init <server>
./xraykeeper doctor <server>
```

`server add` only saves the server on your computer. `server test` checks that XrayKeeper can be installed there and says what to fix. `server init` installs Docker if it is missing and starts the VPN. `doctor` checks the result: no line should say `FAIL`.

### 4. Create access for a person

```bash
./xraykeeper user add --username <user>
./xraykeeper user link --server <server> --username <user>
```

You get a personal `vless://` link and a QR code in the terminal. Both are secrets: anyone who has them can use the VPN as this person.

### 5. Connect

Scan the QR code or paste the link in a client app, connect and open any website. The [client guide](docs/clients.md) ([Russian](docs/clients-ru.md)) shows each step for iOS, Android, Windows and macOS.

You can also test the same access from your computer, without a client app:

```bash
./xraykeeper user probe --server <server> --username <user>
```

Something does not work? See [troubleshooting](docs/troubleshooting.md).

## What you can do

| Task | Start with | Details |
| --- | --- | --- |
| Limit traffic or set an end date | `xraykeeper user quota-set`, `xraykeeper user expiry-set` | [Users](docs/cli.md#user-lifecycle) |
| Give one link or code that keeps profiles up to date | `xraykeeper user subscription create` | [Subscriptions](docs/subscriptions.md) |
| Add a second way to connect for difficult networks | `xraykeeper server profile enable` | [Connection profiles](docs/transports.md) |
| Put one entry address in front of several servers | `xraykeeper server backend attach` | [High availability](docs/ha.md) |
| See graphs and get Telegram alerts | `xraykeeper server monitor up` | [Monitoring](docs/monitoring.md) |
| Find out why a person cannot connect | `xraykeeper user diagnose` | [Troubleshooting](docs/troubleshooting.md) |
| Update servers | `xraykeeper update` | [Update your servers](docs/upgrades.md#update-your-servers) |
| Back up, restore or remove a server | `xraykeeper server backup` | [Upgrades and recovery](docs/upgrades.md) |
| Move a server to a new address | `xraykeeper server set-host` | [Server lifecycle](docs/cli.md#move-a-server-to-a-new-address) |
| Harden a production host | Ansible playbooks | [Host setup](README.ansible.md) |

Many commands, such as `deploy` and user changes, accept `--dry-run` and show what they would do. A command without a preview stops and changes nothing.

## Good to know

- **Limits.** Each person gets 300 GB per server in a rolling 30-day window unless you set another limit.
- **Users are shared between servers.** `user add` creates the person on every enabled server. Links are made per server.
- **Blocked by default.** BitTorrent and public trackers do not work through the VPN. See the [security model](docs/security.md).
- **Back up your computer too.** `~/.xraykeeper` holds the keys and the user list. Without it you cannot manage your servers.
- **No profile is unblockable.** Keep a second profile ready if your network interferes with VPN traffic.

## Documentation

The [documentation index](docs/README.md) lists every guide, for operators and for developers. To work on the code, start with [development](DEVELOPMENT.md) and [contributing](CONTRIBUTING.md).

## Help and news

- Questions and ideas: [Discussions](https://github.com/agentram/xraykeeper/discussions)
- Bugs and feature requests: [Issues](https://github.com/agentram/xraykeeper/issues)
- Security problems: [report privately](SECURITY.md), not in a public Issue
- News: [@OVPN_project on X](https://x.com/OVPN_project)
- Support the project: [donation page](https://agentram.github.io/xraykeeper/donate/)

Remove links, QR codes, addresses and keys from anything you post.

## Stars

<a href="https://www.star-history.com/#agentram/xraykeeper&Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/chart?repos=agentram/xraykeeper&type=date&theme=dark">
    <img src="https://api.star-history.com/chart?repos=agentram/xraykeeper&type=date" width="600" alt="Star history of agentram/xraykeeper">
  </picture>
</a>

If XrayKeeper is useful to you, a star helps other people find it.

## License

XrayKeeper Core is licensed under the [Apache License 2.0](LICENSE), which permits commercial use under its terms. Third-party components keep their own licenses. Versions before 1.13.2 keep their original license. XrayKeeper Desk and XrayKeeper Tunnel use the same license.
