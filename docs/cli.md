# Command guide

This guide covers daily work with the `xraykeeper` command: servers, users, statistics and diagnostics.
For the first installation, follow the [quick start](../README.md#quick-start). When something does not work, start with [troubleshooting](troubleshooting.md). `./xraykeeper <command> --help` shows every flag.

The examples run `./xraykeeper` from the source folder. If you installed the binary in your `PATH`, use `xraykeeper`.

## Operating model

- Local desired state lives under `~/.xraykeeper` by default.
- `server add` changes only local state.
- `server init` and `deploy` render runtime files and apply them to the remote host over SSH.
- User mutations (`add`, `rm`, `enable`, `disable`, expiry, quota) apply to all enabled VPN servers by default.
- Read/link/diagnostic commands are server-scoped because they inspect one deployed runtime.
- Remote mutating endpoints on `xraykeeper-agent` require the deployed bearer token; the CLI reads it over SSH from the remote `.env` with `sudo -n`.
- The SSH user must be `root` or have passwordless `sudo`. `root` works on a server without the `sudo` program: `xraykeeper` then keeps a small stand-in at `/usr/local/lib/xraykeeper/sudo`, which only its own commands use and `server cleanup` removes.

Global flags:

```bash
./xraykeeper --data-dir ~/.xraykeeper <command>
./xraykeeper --dry-run <command>
./xraykeeper --log-level debug <command>
./xraykeeper --debug <command>
```

Use `--dry-run` for previews: it changes neither servers nor local state. User changes, `deploy`, `server cleanup`, `server set-host` and `server remove` print what they would do; a command with no preview stops with an error. A dry run writes nothing under the data directory: it reads a snapshot of the workspace, upgraded in a temporary copy when the schema is older, and stops if there is no workspace yet.
Use `--debug` only for operator-side CLI troubleshooting; targeted per-user debug is a different feature and does not enable global debug logging.
`--verbose` and `--debug` also print one `progress:` line per step to stderr, with its duration and retries.

The SSH calls of one command share one connection per server through OpenSSH connection multiplexing; the private control socket is removed when the command ends. Set `XRAYKEEPER_SSH_MULTIPLEX=off` to open a connection per call.

## Daily command map

| Task | Command |
| --- | --- |
| Check CLI version | `./xraykeeper version` |
| Go from an empty server to the first QR code | `./xraykeeper setup` |
| Register host | `./xraykeeper server add ...` |
| Check a server before the installation | `./xraykeeper server test <server>` |
| First deploy | `./xraykeeper server init <server>` |
| Set REALITY client policy | `./xraykeeper server set-reality-min-client-version <server> <x.y.z\|default>` |
| Check the REALITY target from both ends | `./xraykeeper server reality check <server> [--target <host>]` |
| Find another REALITY target | `./xraykeeper server reality suggest <server>` |
| Correct the country flag of client profiles | `./xraykeeper server set-country <server> <auto\|code\|none>` |
| Give a server a domain, or another one | `./xraykeeper server set-domain <server> <domain>` |
| Normal deploy | `./xraykeeper deploy <server>` |
| See which servers are behind this release | `./xraykeeper update` |
| Update servers, with a backup and automatic rollback | `./xraykeeper update apply <server>` or `--all` |
| Full health check | `./xraykeeper doctor <server>` |
| Check client HTTPS traffic | `./xraykeeper user probe --server <server> --username <user> --json` |
| Compare the profiles of a server: works or not, delay, speed | `./xraykeeper user probe --server <server> --username <user> --all-profiles` |
| Export a multi-server subscription | `./xraykeeper user subscription export --username <user> --out ./subscription.txt` |
| Include recent logs in doctor | `./xraykeeper doctor <server> --include-logs --tail 100` |
| Compose status | `./xraykeeper server status <server>` |
| Service logs | `./xraykeeper server logs <server> --service xray --tail 200` |
| Restart runtime | `./xraykeeper restart <server>` |
| Show the settings of a server: Telegram bot, security profile, diagnostics, images | `./xraykeeper server settings <server>` |
| Save such a setting for the next deploys | `./xraykeeper server set-settings <server> <NAME>=<value>` |
| Backup runtime | `./xraykeeper server backup <server>` |
| Verify and update SSH settings | `./xraykeeper server set-ssh <server> --ssh-user <user> --ssh-identity <path>` |
| List backups and their reasons | `./xraykeeper server backup list <server>` |
| Restore runtime | `./xraykeeper server restore <server> --remote-path /opt/xraykeeper-backups/<archive>.tgz` |
| Save servers, users and keys to one encrypted file | `./xraykeeper workspace export <folder>` ([guide](workspace-copy.md)) |
| Restore them on another computer | `./xraykeeper workspace import <file>` |
| Rebuild the records of a server when the computer is lost | `./xraykeeper server adopt --host <server-ip>` ([guide](workspace-copy.md#without-a-copy)) |
| Go on from this computer after a change from another one | `./xraykeeper server take-over <server>` |
| Cleanup runtime | `./xraykeeper server cleanup <server> --confirm CLEANUP` |
| Install again after the provider reinstalled the server | [Reinstalled server](upgrades.md#reinstalled-server) |
| Take a server out of use, or back into use | `./xraykeeper server disable <server>`, `./xraykeeper server enable <server>` |
| Move a server to a new address | `./xraykeeper server set-host <server> --host <new-address> --trust-fingerprint <SHA256:...>` |
| Remove a server from local state | `./xraykeeper server remove <server> --confirm <server>` |

## Server lifecycle

`setup` runs the commands below one after another and asks for what it needs. It confirms the host key first, uses an SSH key that works or installs a new one with the password you type once, replaces the default REALITY target if the server cannot reach it, and tests the first person's access. Run it again after an interruption: it skips what is done. [Your first server](first-server.md) shows its flags and the separate steps.

Register a normal VPN host:

```bash
./xraykeeper server add \
  --name <server> \
  --host <server-ip-or-hostname> \
  --domain <client-domain> \
  --ssh-user root \
  --ssh-port 22 \
  --ssh-identity ~/.ssh/id_rsa
```

Useful server flags:

- `--role vpn|proxy`: runtime role, default `vpn`
- `--proxy-preset ru|cn`: routing preset for proxy role
- `--ssh-known-hosts <path>`: known hosts file
- `--ssh-strict-host-key=false`: disable strict host key checking for temporary labs only
- `--reality-min-client-version <x.y.z|default>`: override the REALITY client version policy; otherwise inherit from the first enabled server of the same role
- `--reality-server-name`, `--reality-target`: REALITY camouflage target settings
- `--reality-private-key`, `--reality-public-key`, `--reality-short-id`: reuse known REALITY material instead of generating it

First deploy:

```bash
./xraykeeper server test <server>
./xraykeeper server init <server>
./xraykeeper doctor <server>
./xraykeeper server status <server>
```

`server test` changes nothing on the server. Each line of its report is `PASS`, `WARN`, `FAIL` or `SKIP`, with a hint about what to do. `--json` prints the same report for programs; its checks have a stable `id`. `server init` runs the same checks first: a `FAIL` stops it before it changes the server, a `WARN` does not.

| Check | `WARN` | `FAIL` |
| --- | --- | --- |
| Administrator rights | | neither `root` nor passwordless `sudo` |
| Operating system | not Debian 12+ or Ubuntu 22.04+ | no `apt-get` to install Docker with, or not Linux |
| Processor | | not x86-64 or ARM64, or not the type set in `XRAYKEEPER_AGENT_GOARCH` |
| Free memory with swap | under 400 MiB | under 150 MiB |
| Free disk space | under 3 GiB | under 1 GiB, or 500 MiB if Docker is installed |
| Docker | no compose plugin | installed, but does not run |
| System programs | | `flock`, `sha256sum` or `tar` is missing, or `curl` where Docker is installed |
| Port 443, the ports of the enabled profiles and the local agent port | | used by another program |
| Clock | differs from this computer by more than 90 seconds | by more than an hour |

On a server that already runs XrayKeeper its own ports count as free, and the limits for memory and disk space are lower.

Normal deploy after config/user/runtime changes:

```bash
./xraykeeper deploy <server>
./xraykeeper doctor <server>
```

Inspect logs:

```bash
./xraykeeper server logs <server> --tail 200
./xraykeeper server logs <server> --service xray --tail 200
./xraykeeper server logs <server> --service xraykeeper-agent --tail 200
./xraykeeper server logs <server> --service xraykeeper-agent --tail 100 --follow
```

Supported service names include `xray`, `xraykeeper-agent`, `prometheus`, `alertmanager`, `grafana`, `node-exporter`, `cadvisor`, and `xraykeeper-telegram-bot`.

Back up before risky work:

```bash
./xraykeeper server backup <server>
./xraykeeper server backup list <server>
```

Cleanup is destructive and requires an explicit token:

```bash
./xraykeeper --dry-run server cleanup <server>
./xraykeeper server cleanup <server> --confirm CLEANUP
```

Cleanup defaults are conservative:

- keeps remote backups
- removes xraykeeper Docker volumes
- includes monitoring cleanup if present
- takes the server out of use; `server init` takes it back
- does not remove local metadata; `--remove-local` still works but is deprecated in favour of `server remove`

### Take a server out of use

```bash
./xraykeeper server disable <server>
./xraykeeper server enable <server>
./xraykeeper deploy <server>
```

`disable` only changes local state: user changes and subscriptions skip the server. While it runs, it keeps serving the users it has, also those you remove later, so run `server cleanup` when you can reach it. Stop subscription delivery on the server and detach it from its HA entry first.

`enable` gives the server the users of the other servers in use, with their access, end dates and traffic limits. The deploy applies them. Users that you removed meanwhile do not return. When the server has other users that no server in use has, the command stops and names them: repeat it with `--extra-users keep` to give them access on every server after its next deploy, or with `--extra-users remove` to delete them.

### Move a server to a new address

`set-host` keeps the server's keys, profiles, domain and users. Client links use the domain, so they stay the same; point the domain's DNS record at the new address.

```bash
./xraykeeper server inspect --host <new-address>
./xraykeeper --dry-run server set-host <server> --host <new-address>
./xraykeeper server set-host <server> --host <new-address> --trust-fingerprint <SHA256:...>
./xraykeeper server init <server>
```

`server init` installs the runtime on the new host with the stored keys and users; traffic counters stay on the old host, so every user starts from zero. Add `--ssh-port` to `set-host` when the new host uses another SSH port. If the server delivers subscriptions and they cannot be copied to the new host, `init` stops before it installs the runtime there; repeat it, or add `--allow-empty-delivery`.

If the domain is the old address itself, `--move-domain` is required and every user must refresh the subscription.

### Check the REALITY target

```bash
./xraykeeper server reality check <server>
./xraykeeper server reality check <server> --target www.example.com
./xraykeeper server reality suggest <server>
```

`check` looks at one site from the server and from this computer, and fails when the site cannot be used. `suggest` compares the current target with known sites and prints the command that would change it. Both change nothing and accept `--json`. `--server-name` checks another SNI than the host of the target. See [how to choose a target](transports.md#check-a-target-and-choose-another-one).

### Get a TLS certificate

```bash
./xraykeeper server certificate <server>
```

The TLS profile, Hysteria2 and subscriptions from a server need a certificate for the domain of the server. The command gets it from Let's Encrypt, and the server renews it. Port `80/tcp` must be open. Run it again at any time: it changes nothing while the certificate is good. A certificate from Ansible stays as it is. See [certificate](transports.md#certificate).

### Serve subscriptions from a server

```bash
./xraykeeper server delivery <server> --enable
./xraykeeper deploy <server>
```

The server needs the [TLS profile](transports.md#tls-profile) and a domain. `./xraykeeper doctor <server>` then also checks that delivery answers over HTTPS. See [client subscriptions](subscriptions.md).

Tell all users whom to ask and what is planned:

```bash
./xraykeeper subscription set-info --support-url https://t.me/example --announce "Maintenance on Sunday"
```

### Remove a server from local state

`remove` never contacts the server, so it works when the host is gone. It shows affected users, subscriptions and HA attachments, creates a local backup and removes the record.

```bash
./xraykeeper --dry-run server remove <server>
./xraykeeper server remove <server> --confirm <server>
```

Users whose name and UUID exist only on the removed server are deleted with it. To keep them, add and deploy the replacement server first: deploy copies every user with the same credentials. Run `server cleanup` before `remove` while the old host is still reachable.

## User lifecycle

Create a user on all enabled VPN servers:

```bash
./xraykeeper user add --username alice
```

Create with expiry and metadata:

```bash
./xraykeeper user add \
  --username alice \
  --email alice@global \
  --expiry 2026-12-31 \
  --notes "family phone" \
  --tags family,ios
```

When `--email` is omitted, the stable identity is `username@global`.

Xray ignores letter case, so `alice` and `Alice` are one user for it. `user add` refuses a name or an email that differs from an existing one only in case.
The email field is used by Xray stats and diagnostics, so keep it stable across servers.

Show and list users on one server:

```bash
./xraykeeper user list --server <server>
./xraykeeper user show --server <server> --username alice
```

Generate the client credential:

```bash
./xraykeeper user link --server <server> --username alice
./xraykeeper user link --server <server> --username alice --qr=false
./xraykeeper user link --server <server> --username alice --qr-file ~/Desktop/alice.png
./xraykeeper user link --server <server> --username alice --profile vless-reality-tcp-vision
./xraykeeper user link --server <server> --username alice --profile vless-reality-tcp-vision --fingerprint chrome
./xraykeeper user qr --server <server> --username alice --profile vless-reality-tcp-vision --fingerprint safari --spider-x /assets/alice.js --out ~/Desktop/alice-reality-safari.png
./xraykeeper user qr --server <server> --username alice --profile vless-reality-tcp-vision --legacy-reality --out ~/Desktop/alice-reality-legacy.png
./xraykeeper user link --server <server> --username alice --profile vless-tcp-tls-selfsni-web
./xraykeeper user qr --server <server> --username alice --profile vless-xhttp-vlessenc --out ~/Downloads/alice-vlessenc.png
./xraykeeper user export --server <server> --username alice --all-profiles --out ~/Downloads
./xraykeeper user export --server <server> --username alice --profile vless-reality-tcp-vision --fingerprints firefox,safari,chrome --out ~/Downloads
```

The `vless://` link and QR code are secrets.
Anyone who has them can use that profile until you disable or remove the user.

`user export --format xray-checker` writes private JSON client configurations instead of links and QR codes. `user probe` checks HTTPS traffic through the same client parameters from the operator machine. Both require an active user and an enabled profile. See [traffic probes and Xray Checker](probes.md) for commands and monitoring setup.

For one file or stable URL containing the user's active nodes, see [client subscriptions](subscriptions.md). `user subscription publish` prepares delivery snapshots; `subscription serve` and `subscription revoke` work without opening the local control database. Delivery-token revocation and VPN-user revocation are separate operations.

New REALITY/TLS links use `fp=firefox` by default. Existing imported client profiles are not changed.
Use `--fingerprint` when you need a specific supported client fingerprint. Use `--spider-x` only for REALITY profiles; if omitted, xraykeeper generates a stable per-user path.
Use `--legacy-reality` to reproduce the older REALITY client shape (`fp=chrome`, no `spx`) while troubleshooting client compatibility.
The self-SNI profile uses normal TLS SNI and fallback routing, so `--spider-x` is rejected for `vless-tcp-tls-selfsni-web`.

Enable, disable, or remove:

```bash
./xraykeeper user disable --username alice
./xraykeeper user enable --username alice
./xraykeeper user rm --username alice
```

Expiry:

```bash
./xraykeeper user expiry-set --username alice --date 2026-12-31
./xraykeeper user expiry-clear --username alice
```

Expiry is date-only and remains valid through the end of that UTC day.

Quota:

```bash
./xraykeeper user quota-set --username alice --monthly-gb 300
./xraykeeper user quota-set --username alice --monthly-bytes 322122547200
./xraykeeper user quota-set --username alice --enabled=false
./xraykeeper user quota-reset --username alice
```

`--monthly-gb` uses `1024^3` bytes per GB.
`quota-reset` clears a quota block and re-adds the user to runtime access.

Top traffic consumers:

```bash
./xraykeeper user top --server <server>
./xraykeeper user top --server <server> --limit 20
```

When you add a new enabled VPN server, users are materialized from canonical local state during deploy.
You should not need a separate sync command for normal multi-server operation.

### When a server does not answer

A user change is saved for all servers first and then applied to each of them. If a server cannot be reached, the command ends with an error that names the servers that still wait. Finish the change when the server is back, in any of these ways:

- run the same command again (for `user add`, deploy the server instead);
- run `./xraykeeper deploy <server>`;
- change any user: the server then applies everything that waits.

Until then that server serves its old users. Other users can be changed meanwhile, and a deploy never brings back a removed or disabled user. `./xraykeeper doctor <server>` warns while changes wait.

If the server is gone for good, use `server disable` or `server remove`.

## Transport Profiles

A profile is a connection method. Every server starts with `vless-reality-tcp-vision`.

```bash
./xraykeeper server profile list <server>
./xraykeeper server profile enable <server> vless-xhttp-vlessenc
./xraykeeper server profile switch <server> <profile>
./xraykeeper server profile disable <server> <profile>
```

- These commands change only the saved configuration. Run `./xraykeeper deploy <server>` and `./xraykeeper doctor <server>` after them.
- `list` says what each profile is for, its port and the apps that can use it.
- `enable` says whether the port is open on the server and how people get the profile. The first profile that is new in 2.3.0 [closes the workspace to older versions](transports.md#profiles).
- `switch` selects the primary profile, which `user link` uses without `--profile`. Links that you already sent do not change.
- `disable` refuses the primary profile. Old links of a disabled profile stop working after the next deploy.
- `user link`, `user qr` and `user export` refuse a profile that is not enabled and print the commands that enable it.

Newer apps, except XrayKeeper Tunnel, refuse `vless-xhttp-plain`; use `vless-xhttp-vlessenc` instead. Some profiles need an open port or a certificate first. Read [transport profiles](transports.md) before you enable one.

## Traffic stats

Show current remote totals from `xraykeeper-agent`:

```bash
./xraykeeper stats --server <server>
./xraykeeper stats --server <server> --json
```

Below the per-user totals, the command shows usage per transport profile for the current UTC day:
bytes today and since the counters were enabled, accepted and blocked connections, and distinct active users.
The profile table holds aggregates only: no client addresses, destinations or user identifiers.
Bytes come from Xray inbound counters; connections and active users come from the access log, so they read `n/a` when connection diagnostics are `off`.
A server deployed with an older release reports the profile usage as unavailable until the next `xraykeeper deploy <server>`.

Collect remote totals into local SQLite:

```bash
./xraykeeper stats sync --server <server>
```

Show daily local traffic:

```bash
./xraykeeper stats user --server <server> --date 2026-06-06
```

If a local SQLite command briefly fails with `database is locked`, rerun it after the other CLI command finishes.

## Connection diagnostics

Connection diagnostics answer support questions without enabling global debug logs:

- did the server see this user recently?
- are connections accepted or rejected?
- is traffic coming from one approximate network or many?
- are there IPv6 destination attempts?
- which destination ports are most common?
- during a short support window, what destinations did this one user attempt?

Diagnostics are enabled by default with the [setting](upgrades.md#settings-of-a-server) `CONNECTION_DIAGNOSTICS=basic`.
That is an intentional support tradeoff: the operator gets per-user connection metadata for troubleshooting, but no payloads, URLs, full source IPs, real UUIDs, or raw lines are stored in SQLite.
Disable before deploy if needed:

```bash
./xraykeeper server set-settings <server> CONNECTION_DIAGNOSTICS=off
./xraykeeper deploy <server>
```

Default storage model:

- raw Xray access log is scratch data under `/opt/xraykeeper/logs`
- raw access log is capped at `30 MiB`
- raw access log is not backed up
- SQLite stores aggregates by default
- targeted debug stores only events for active debug sessions

What is stored by default:

- user email and username mapping from local/runtime policy
- last seen timestamp
- accepted/rejected connection counts
- destination family counts (`domain`, `ipv4`, `ipv6`, `unknown`)
- top destination ports
- approximate source network buckets (`IPv4 /24`, `IPv6 /56`) hashed in storage
- IPv6 destination attempt counts

What is not stored by default:

- payloads
- URLs
- full source IPs
- real UUIDs in diagnostics tables
- raw access-log lines in SQLite

Approximate source networks are not exact devices.
One phone moving between Wi-Fi and LTE may appear as multiple source networks, and several devices behind one NAT may appear as one source network.
For exact accountability, issue separate users/profiles per person or device.

### Quick diagnose

Use `diagnose` first:

```bash
./xraykeeper user diagnose --server <server> --username alice --since 24h
```

JSON output is useful for scripts or attaching evidence to an issue:

```bash
./xraykeeper user diagnose --server <server> --username alice --since 24h --json
```

Read the output as:

- `enabled/effective/expired/quota_blocked`: local/runtime access state
- `quota`: rolling 30d usage versus limit
- `traffic`: 1h/6h/24h/30d usage from existing stats
- `last_seen`: whether the server has recently seen this user
- `accepted/rejected`: whether Xray accepted connections for this user
- `approx_source_networks`: rough signal for shared profiles or network churn
- `top_ports`: common destination ports, usually `443` for HTTPS-like traffic
- `ipv6_destinations`: a hint when client apps prefer IPv6 destinations

If `last_seen` is empty and counts are zero, the server probably does not see the profile at all.
Check the selected profile, link/QR, domain, client network, and server reachability.

If accepted counts increase but one app does not work, the VPN profile is reaching the server.
Move to targeted debug for that user and ask them to reproduce the app issue.

### Targeted debug workflow

Start a short debug session:

```bash
./xraykeeper user debug start --server <server> --username alice --duration 15m
```

List active sessions:

```bash
./xraykeeper user debug list --server <server>
./xraykeeper user debug list --server <server> --json
```

Ask the user to reproduce the issue during the window, then inspect events:

```bash
./xraykeeper user debug show --server <server> --username alice --since 15m
./xraykeeper user debug show --server <server> --username alice --since 15m --json
```

Stop early when finished:

```bash
./xraykeeper user debug stop --server <server> --username alice
```

Duration defaults to `15m` and is capped at `24h`.
Use the shortest useful window.
Stopping a debug session removes that user's captured debug events immediately.
The aggregate counters remain available for normal diagnostics.

Targeted debug captures:

- timestamp
- result (`accepted` or `rejected`)
- user email
- masked source network
- destination host/IP when present in the Xray access log
- destination port
- destination family

It does not enable global Xray debug logging and does not capture payloads.

### Routing and IPv6 notes

Rendered Xray routing uses `domainStrategy=AsIs`.
This keeps domain destinations visible to routing and diagnostics instead of resolving every domain during route matching.

For normal `vpn` servers this mainly affects diagnostics readability.
For `proxy` servers it means:

- explicit `geosite` and domain-suffix direct rules still match domain destinations
- `geoip:*` direct rules match IP-literal destinations
- domain destinations not matched by the preset's domain rules fall through to the foreign pool

The freedom outbound prefers IPv4 for domain resolution.
The minimal security profile blocks IPv6-literal destinations by default.
This keeps IPv4-only VPS hosts from accepting client-preferred IPv6 targets that cannot be routed and would otherwise look like a connected-but-stalled VPN.

For step-by-step support, see [troubleshooting](troubleshooting.md).

## Monitoring commands

Start/stop the optional monitoring stack:

```bash
./xraykeeper server monitor up <server>
./xraykeeper server monitor status <server>
./xraykeeper server monitor down <server>
```

Telegram setup:

```bash
XRAYKEEPER_TELEGRAM_BOT_TOKEN=<token> \
./xraykeeper server monitor telegram-setup <server> \
  --owner-user-id <owner-user-id>
```

Useful Telegram setup flags:

- `--token <token>` or `XRAYKEEPER_TELEGRAM_BOT_TOKEN`
- `--notify-chat-ids <ids>`
- `--owner-user-id <id>`
- `--monitor-up=false`
- `--test-notify=false`

The Telegram bot is read-only by default.
Owner-only recovery actions require the setting `TELEGRAM_ADMIN_TOKEN`.

See [`monitoring.md`](monitoring.md) for dashboards, alerts, and Telegram behavior.

## HA proxy commands

Register a proxy:

```bash
./xraykeeper server add \
  --name <proxy> \
  --role proxy \
  --proxy-preset ru \
  --host <proxy-ip> \
  --domain <proxy-domain> \
  --ssh-user root \
  --ssh-port 22
```

Attach and inspect backends:

```bash
./xraykeeper server backend attach --proxy <proxy> --backend <vpn-server> --priority 100
./xraykeeper server backend list --proxy <proxy>
./xraykeeper server backend detach --proxy <proxy> --backend <vpn-server>
```

After changing proxy backend attachments, run `./xraykeeper server ha-apply <proxy>`, or deploy the affected backend and proxy:

```bash
./xraykeeper deploy <vpn-server>
./xraykeeper deploy <proxy>
./xraykeeper doctor <proxy>
```

A detached backend keeps the pool service user until the proxy is deployed without it; deploy the backend again after the proxy to remove the user. See [`ha.md`](ha.md) for the full proxy model.

## Config validation

```bash
./xraykeeper config render --server <server>
./xraykeeper config validate --server <server>
```

`render` prints the Xray JSON. `validate` checks it on your computer and, when Docker is running, with the pinned Xray image. The expected result is `config valid`. Use it before a risky deploy.

Validation reads local geodata with your own user and group. If access is denied, check the owner and permissions of the files. `XRAYKEEPER_PROXY_GEOSITE_PATH` and `XRAYKEEPER_PROXY_GEOIP_PATH` select other geodata files.

## Advanced local-state repair

`user reconcile` exists as a hidden repair command for unusual local-state drift.
It is not part of normal server onboarding and should not be used as a routine sync step.

Normal behavior:

- user mutations apply to all enabled VPN servers
- deploy materializes canonical users onto a newly added server
- link/read/diagnostic commands remain server-scoped

Use reconcile only if `~/.xraykeeper` has drifted after manual SQLite edits, an old migration, or a failed repair and you have already inspected the local state.
It copies local user rows from one server record to another server record, is dry-run by default, and does not change the live remote runtime until you deploy the affected server.

```bash
./xraykeeper user reconcile --from-server <known-good-server> --to-server <target-server>
./xraykeeper user reconcile --from-server <known-good-server> --to-server <target-server> --apply
./xraykeeper deploy <target-server>
```
