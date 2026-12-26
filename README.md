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

**Run your own VPN on your own server.** XrayKeeper installs [Xray](https://github.com/XTLS/Xray-core) (VLESS + REALITY) on a Linux host over SSH, gives each person a link or QR code, and helps you check, back up and restore the server. One command takes you from an empty server to a working QR code.

Xray is the VPN server program. VLESS is its protocol, and REALITY makes the traffic look like a visit to an ordinary HTTPS site.

There is no web panel to expose and no account to create: servers, users and keys are kept on your computer.

[Quick start](#quick-start) · [Try it in the browser](https://agentram.github.io/xraykeeper/demo/) · [Documentation](docs/README.md) · [Client setup](docs/clients.md) · [Project site](https://agentram.github.io/xraykeeper/) · [Release 2.3.0](https://github.com/agentram/xraykeeper/releases/tag/2.3.0)

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/images/quick-start-light.svg">
  <img src="docs/images/quick-start-dark.svg" alt="Terminal: one command sets up a server, tests it and shows a QR code for the first person">
</picture>

*From an empty server to a QR code, with sample names and shortened output.*

## How it works

```mermaid
flowchart LR
  you["Your computer<br/>XrayKeeper Core or XrayKeeper Desk"] -->|"1. installs over SSH"| server["Your server"]
  you -.->|"2. QR code or link"| phone["Phone or computer<br/>with a VPN app"]
  phone -->|"3. VPN"| server
  server --> net["Internet"]
```

The list of servers, users and keys stays on your computer in `~/.xraykeeper`.

## Is it for you?

**Choose XrayKeeper if** you want:

- your own Xray servers without a web panel that the internet can reach;
- one place for all servers and users: the command line, or [XrayKeeper Desk](https://github.com/agentram/xraykeeper-desk) if you prefer a window;
- [several connection profiles](docs/transports.md), so you can switch when a network blocks one: VLESS with REALITY, TLS on your own domain, XHTTP, or Hysteria2;
- checks that test a real person's access, and backups that bring a lost server back.

**Limits:** there is no speed limit per person, and the state is on one computer: keep a [copy](docs/workspace-copy.md) in another place.

![XrayKeeper Desk overview with demo servers and users](docs/images/desk-overview.png)

*XrayKeeper Desk with demo data. It uses the same servers and users as the command line.*

## The XrayKeeper projects

| Project | What it is for |
| --- | --- |
| **XrayKeeper Core** (this repository) | The command line and everything that runs on the server |
| **[XrayKeeper Desk](https://github.com/agentram/xraykeeper-desk)** ([try it in the browser](https://agentram.github.io/xraykeeper/demo/)) | The same work in a desktop app for macOS, Windows and Linux, with Core built in |
| **[XrayKeeper Tunnel for Android](https://github.com/agentram/xraykeeper-android)** ([see the demo](https://agentram.github.io/xraykeeper/demo/#phones)) | Phone app: scan a code and connect ([download the APK](https://github.com/agentram/xraykeeper-android/releases/latest/download/xraykeeper-tunnel-android.apk)). A version for iPhone is in development |

You need only Core. Your users can keep their VPN app: XrayKeeper creates standard VLESS links and [subscriptions](docs/subscriptions.md) that any app with VLESS support accepts ([client guide](docs/clients.md)). A subscription is one link for all servers; the app refreshes the list by itself when you add or replace a server.

## What you need

- A computer with macOS, Linux or Windows. Docker is not needed on it.
- A clean server with Debian `12+` or Ubuntu `22.04+`, x86-64 or ARM64, and its `root` password or SSH key. The smallest plan of most providers is enough: see [choose a server](docs/first-server.md#choose-a-server).
- Port `443/tcp` open: allow incoming TCP 443 in the provider's panel if it has a firewall.
- A domain name is optional. [Subscriptions](docs/subscriptions.md) and the [TLS profile](docs/transports.md) need one; you can [add it later](docs/first-server.md#add-a-domain-later).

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

A package manager installs the same files and updates them later:

| System | Command |
| --- | --- |
| macOS, Linux with [Homebrew](https://brew.sh) | `brew install agentram/tap/xraykeeper` |
| Windows with [Scoop](https://scoop.sh) | `scoop bucket add xraykeeper https://github.com/agentram/homebrew-tap`, then `scoop install xraykeeper` |
| Debian, Ubuntu, Fedora, RHEL | download the `.deb` or `.rpm` file of the [latest release](https://github.com/agentram/xraykeeper/releases/latest) and install it with `sudo apt install ./FILE` or `sudo dnf install ./FILE` |

Installed this way, the program is `xraykeeper` without `./`.

The result is one program that needs nothing else on your computer except `ssh`, which all three systems have. 

The files are not signed by Apple or Microsoft: if the system refuses to open one, see [the program does not start](docs/troubleshooting.md#the-program-does-not-start). You can also [build it from source](docs/upgrades.md#build-from-source).

The [files can be verified](docs/first-server.md#verify-the-download) before you run them.

### 2. Set up the server

```bash
./xraykeeper setup
```

It asks for the address of the server and the name of the first person, then:

1. shows the fingerprint of the server, so you can compare it with the one in your provider's console;
2. logs in with your SSH key, or asks for the password once and installs a key;
3. checks the server, installs Docker if it is missing, and starts the VPN;
4. creates access for the first person and opens a site through it;
5. shows a personal `vless://` link and a QR code. Both are secrets: anyone who has them can use the VPN as this person.

It prints every command that it runs. You can stop it and start it again. Would you rather run each step yourself? See [step by step](docs/first-server.md#step-by-step).

### 3. Connect

Scan the QR code or paste the link in a client app, connect and open any website. The [client guide](docs/clients.md) ([Russian](docs/clients-ru.md)) shows each step for iOS, Android, Windows and macOS.

For the next person:

```bash
./xraykeeper user add --username <user>
./xraykeeper user link --server <server> --username <user>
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
| Keep an encrypted copy of servers, users and keys | `xraykeeper workspace export` | [Copy of the workspace](docs/workspace-copy.md) |
| Move a server to a new address | `xraykeeper server set-host` | [Server lifecycle](docs/cli.md#move-a-server-to-a-new-address) |
| Harden a production host | Ansible playbooks | [Host setup](README.ansible.md) |

Many commands, such as `deploy` and user changes, accept `--dry-run` and show what they would do. A command without a preview stops and changes nothing.

## Good to know

- **Limits.** Each person gets 300 GB per server in a rolling 30-day window unless you set another limit.
- **Users are shared between servers.** `user add` creates the person on every enabled server. Links are made per server.
- **Blocked by default.** BitTorrent and public trackers do not work through the VPN. See the [security model](docs/security.md).
- **Back up your computer too.** `~/.xraykeeper` holds the keys and the user list, and you cannot manage your servers without it. `xraykeeper workspace export` saves it to one encrypted file.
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
