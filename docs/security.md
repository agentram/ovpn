# Security model

What XrayKeeper opens, blocks and stores, and how to keep it safe.

## Scope

Recommended host model:

- Xray (`VLESS + REALITY`) on `443/tcp`
- Optional XHTTP fallback profile on `13179/tcp`
- Optional VLESS Encryption + XHTTP profile on `13180/tcp`
- Optional XHTTP + REALITY profile on `443/tcp`, or on `8443/tcp` next to the TLS profile
- Optional XHTTP + TLS profile on a secret path of the TLS profile; [a CDN in front](transports.md#through-a-cdn) can see user IDs and destinations
- Optional Hysteria2 profile on `443/udp`, with the certificate of the domain
- Optional self-SNI HTTPS camouflage profile on `443/tcp`, with a real certificate and an internal static fallback site
- SSH control plane on `22/tcp`
- Ansible for host baseline and hardening
- `xraykeeper` for runtime lifecycle
- No external reverse proxy, and no certificate in the recommended REALITY flow

## Threat-surface baseline

Public surface should stay minimal:

- Xray transport port (`443/tcp`)
- Optional HTTP challenge port (`80/tcp`) for the certificate of the TLS profile and Hysteria2; something answers there only during a check
- Optional Hysteria2 port (`443/udp`) when that profile is enabled
- Optional XHTTP + REALITY port (`8443/tcp`) when that profile is enabled next to the TLS profile
- Optional XHTTP fallback port (`13179/tcp`) when that profile is enabled
- Optional VLESS Encryption + XHTTP port (`13180/tcp`) when that profile is enabled
- SSH (`22/tcp`)

Internal-only surfaces:

- Xray API
- `xraykeeper-agent` HTTP endpoint
- Monitoring internals unless explicitly tunneled
- Alertmanager -> `xraykeeper-telegram-bot` webhook path (internal Docker network)

## REALITY hardening guidance

Follow official Xray guidance:

- Use strict, explicit `serverNames`.
- Use a realistic, stable `reality_target`.
- Treat fallback as anti-active-probing/shared-port behavior.
- Understand failed auth traffic is forwarded to `target`.
- Treat `fp` and `spiderX` as client-link hardening knobs; they do not require server-side target rotation.

Operational rules:

- Do not use wildcard-style server names.
- Avoid placeholder `reality_target` values.
- Check a target with `xraykeeper server reality check <server>`; avoid one behind a CDN that anybody can join, because strangers could use the server as a relay.
- Keep `reality_server_name` aligned with a certificate name served by `reality_target`.
- Rotate `reality_target` / `serverNames` only as an operator change: update config, deploy, then issue new REALITY links.
- Keep `SECURITY_PROFILE=minimal` unless you need emergency rollback.
- Minimal profile adds protocol/domain blocking and threat DNS resolvers.
- Keep fallback rate limits disabled by default.
- Enable fallback limits only for explicit abuse control.

Settings of the minimal profile, saved with [`server set-settings`](upgrades.md#settings-of-a-server):

- `SECURITY_PROFILE=minimal|off` (default `minimal`)
- `THREAT_DNS_SERVERS` (default `9.9.9.9,149.112.112.112`)

Minimal profile runtime controls include:

- `protocol: ["bittorrent"] -> outboundTag: "block"`
- `domain: ["geosite:category-public-tracker"] -> outboundTag: "block"`
- Xray `dns.servers` with threat resolvers
- IPv6-literal destinations (`::/0`) -> `outboundTag: "block"` so IPv4-only VPS hosts fail fast instead of timing out on client-preferred IPv6 targets

Rendered routing uses `domainStrategy=AsIs`, so IP-literal destinations remain visible to routing and diagnostics.
The default freedom outbound prefers IPv4 for domain resolution, and IPv6-literal destinations are blocked by default in the minimal profile.
This is intentional for small IPv4-only VPS hosts where mobile clients may otherwise connect successfully but hang on IPv6 targets that the host cannot route.

If Xray image validation fails because geosite resources are missing:

```bash
./xraykeeper server set-settings <server> SECURITY_PROFILE=off
./xraykeeper deploy <server>
```

Optional settings of the fallback rate limit:

- `REALITY_LIMIT_FALLBACK_UPLOAD_AFTER_BYTES`
- `REALITY_LIMIT_FALLBACK_UPLOAD_BYTES_PER_SEC`
- `REALITY_LIMIT_FALLBACK_UPLOAD_BURST_BYTES_PER_SEC`
- `REALITY_LIMIT_FALLBACK_DOWNLOAD_AFTER_BYTES`
- `REALITY_LIMIT_FALLBACK_DOWNLOAD_BYTES_PER_SEC`
- `REALITY_LIMIT_FALLBACK_DOWNLOAD_BURST_BYTES_PER_SEC`

Note: Xray docs warn fallback rate limits may be fingerprintable. Use intentionally.

## Optional self-SNI HTTPS fallback

The `vless-tcp-tls-selfsni-web` profile is an explicit operator choice for hosts where a normal HTTPS response on the VPN domain is useful.
It differs from REALITY:

- REALITY uses an external `reality_target` for failed-auth behavior.
- self-SNI uses a real certificate for the server domain and Xray's VLESS TCP/TLS fallback.
- Xray remains the only public listener on `443/tcp`.
- The fallback web service is an internal Docker sidecar (`xraykeeper-web`) exposed only inside the Compose network.

`xraykeeper server certificate` gets the certificate and the server renews it, see [certificate](transports.md#certificate):

- The private key and the account key of the authority are made on the server and stay there. Backups on the server (`/opt/xraykeeper-backups`, for root only) contain them; backups on your computer do not.
- Xray may read the certificate and its key, but not the account key: `/opt/xraykeeper/certs/renewal` is for root alone.
- The agent sees the same directory, read-only, to report when the certificate ends.
- The container `xraykeeper-certificate` uses the network of the host with one right, to open port 80. It answers only the question of the authority, only during a check.
- The authority publishes the domain in public certificate logs. No email address is sent.

The Ansible role can do this instead. When `xraykeeper_camouflage_enabled: true`, the Ansible security role includes the separate `camouflage.yml` task file and prepares:

- `/opt/xraykeeper/certs` for the runtime certificate/key copy
- `/opt/xraykeeper/camouflage-site` for a boring static site
- certbot issuance/renewal for the configured domain
- a renewal deploy hook that refreshes the runtime cert files and recreates the Xray container
- `80/tcp` firewall access for HTTP-01 certificate validation

For Ansible, set these values in `host_vars/<server-hostname>.yml` before switching a server to `vless-tcp-tls-selfsni-web`:

```yaml
xraykeeper_camouflage_enabled: true
xraykeeper_camouflage_domain: vpn-a.example.net
xraykeeper_camouflage_cert_email: ops@example.net
```

Set `xraykeeper_camouflage_cert_email` in production inventory when possible. Without it, certbot can register the certificate without an email address, but Let's Encrypt cannot send expiry or renewal-failure notices.

The `80/tcp` rule stays open while camouflage is enabled because unattended `certbot renew --standalone` needs the HTTP-01 challenge port later, not only during first issuance. Nothing in xraykeeper listens on `80/tcp` between renewals.

If `xraykeeper_manage_firewall: false`, Ansible does not manage host firewall rules.
In that case, open `80/tcp` through your separate firewall process before certificate issuance.

Keep the fallback site ordinary. Do not put VPN branding, operator notes, hidden diagnostics, tokens, or user-specific content on it.
The goal is a normal HTTPS response for accidental traffic and simple probes, not a public control surface.

The profile conflicts with `vless-reality-tcp-vision` because both use `443/tcp`.
Ansible only prepares certificates, firewall access, and the fallback site; it does not enable the Xray profile by itself. To switch and verify, follow [TLS profile](transports.md#tls-profile).

Users need new links only when they switch to this profile.

## Optional VLESS Encryption + XHTTP

`vless-xhttp-vlessenc` is the encrypted XHTTP fallback on `13180/tcp`. It uses Xray's VLESS Encryption key agreement and replay protection, but it is not a replacement for testing the transport against the client networks that matter to you.

Before enabling it, allow `13180/tcp` through the host firewall using the same Ansible inventory used for the host baseline:

```yaml
xraykeeper_firewall_extra_tcp_ports:
  - 13180
```

Then follow [enable and test](transports.md#enable-and-test).

The generated client link contains an `encryption` value. The matching server `decryption` value stays in the local workspace, encrypted when a [secret key](#encrypt-the-server-keys) is set, and must never be sent to users, logged, or pasted into a client. The confirmed clients are XrayKeeper Tunnel and Mihomo; treat other clients as unconfirmed until they have passed an import and traffic test. Do not combine this VLESS Encryption setting with the self-SNI profile because its TLS fallback path requires a normal VLESS inbound without `decryption`.

## SSH and host hardening defaults

- Keep SSH on `22` in the recommended flow.
- Prefer key-only auth. `setup` can log in with a password once, only to the server whose fingerprint you confirmed. It keeps the password in memory until the key is installed, and never writes, logs or passes it to another program. It does not switch password logins off on the server.
- Keep root access policy explicit and controlled by inventory.
- Use fail2ban/UFW through Ansible policy, not ad-hoc commands.
- Recommended host is clean xraykeeper-only; Ansible should not remove unrelated services unless explicitly declared in inventory.
- SSH agent forwarding is disabled by default (`xraykeeper_ssh_allow_agent_forwarding: false`).
- Obsolete public firewall allows can be removed with `xraykeeper_firewall_remove_tcp_ports`.
- Explicitly declared apt source files and packages can be removed with `xraykeeper_remove_apt_source_files` and `xraykeeper_purge_packages`; keep these lists empty unless a host needs cleanup.
- Existing runtime secrets and backup archives are locked down when present; missing files are ignored so fresh hosts still bootstrap cleanly. The Xray config is installed as `root:<xray-gid> 0640`, so the Xray container can read it without making the REALITY private key and client UUIDs world-readable.
- Docker daemon defaults enable live-restore and json-file log rotation.
- Docker daemon defaults are merged into existing `/etc/docker/daemon.json` content so unrelated daemon settings are preserved.
- The optional XrayKeeper MOTD summarizes host role, domain, deploy root, VPN port, monitoring tunnel policy, and the no-auto-reboot policy.
- Journald limits are enforced by default (`xraykeeper_journald_system_max_use=200M`, `xraykeeper_journald_runtime_max_use=100M`).
- Swapfile is enabled by default (`xraykeeper_enable_swapfile: true`, `xraykeeper_swapfile_size_mb: 2048`, `xraykeeper_swapfile_swappiness: 10`). Host maintenance resizes an existing swapfile to the configured size; when growing an active swapfile it uses a temporary swapfile first so memory pressure does not make `swapoff` fail.
- Conntrack is tuned for VPN/NAT workloads by default (`xraykeeper_conntrack_max=65536`, `xraykeeper_conntrack_tcp_timeout_established=86400`) to avoid packet drops when many short-lived connections are active. The security role also loads `nf_conntrack` during boot so these sysctl values are applied reliably after restarts. A host-side timer writes conntrack usage into node-exporter's textfile collector every 60 seconds.

Use `playbooks/bootstrap.yml` for fresh hosts. Use `playbooks/host-maintenance.yml` for already-deployed hosts when you need to apply host baseline changes without rewriting `/opt/xraykeeper` runtime scaffolding.

## Unattended upgrades policy

Ansible enables unattended upgrades with a conservative host-maintenance policy:

- Ubuntu security and ESM security updates are automatic.
- Normal Ubuntu `-updates` are manual unless `xraykeeper_unattended_enable_ubuntu_updates=true`.
- Docker repository packages remain manual maintenance because upgrades may restart container runtime components.
- Automatic reboot is disabled unless `xraykeeper_unattended_auto_reboot=true`.
- Host-specific package blacklists can be set with `xraykeeper_unattended_package_blacklist`.

Defaults:

```yaml
xraykeeper_enable_unattended_upgrades: true
xraykeeper_unattended_enable_ubuntu_updates: false
xraykeeper_unattended_auto_reboot: false
xraykeeper_unattended_auto_reboot_with_users: false
xraykeeper_unattended_auto_reboot_time: "03:30"
xraykeeper_unattended_package_blacklist: []
```

Pending MOTD updates can still appear for normal Ubuntu updates, Docker packages, held packages, or a reboot required by an already-installed kernel. Treat those as manual maintenance signals, not as unattended-upgrades failure.

Ansible does not reboot hosts by default. Reboots remain an explicit operator maintenance action.

## Optional Tor exit-node host profile

Ansible can optionally block Tor exit IPs at host level for `443/tcp` only.

Defaults:

- `xraykeeper_block_tor_exit_nodes: false`
- `xraykeeper_tor_exit_block_port: 443`
- `xraykeeper_tor_exit_list_url: https://check.torproject.org/torbulkexitlist`
- `xraykeeper_tor_update_schedule: daily`

Implementation behavior:

- daily systemd timer refreshes list
- atomic update through `ipset` temp set + `swap`
- fail-open: fetch/parse errors do not wipe existing set/rules
- scope is limited to INPUT `tcp/443` to avoid collateral impact on other ports/services

Disable path removes timer/service/rule/set.

## Loopback conflict policy

`xraykeeper-agent` binds loopback host port `19000` by default.

If occupied, deploy with a different loopback port:

```bash
./xraykeeper server set-settings <server> AGENT_HOST_PORT=19005
./xraykeeper deploy <server>
```

`xraykeeper-telegram-bot` binds loopback host port `19001` by default for local event relay.
If occupied, set a different value:

```bash
./xraykeeper server set-settings <server> TELEGRAM_BOT_HOST_PORT=19002
./xraykeeper deploy <server>
```

## Capacity and retention defaults

- Backup archives: at most `21` on each server and `21` in the workspace; see [which backups are kept](upgrades.md#which-backups-are-kept).
- Remote pre-deploy snapshots (`xraykeeper-*`): keep latest `7`.
- Prometheus data: see [monitoring runtime defaults](monitoring.md#start-and-check), sized for hosts with 1 GB of memory.

## Telegram bot boundaries

- Use file-backed secret token (`monitoring/secrets/telegram_bot_token`).
- Restrict operator access with owner-only policy (`TELEGRAM_OWNER_USER_ID`).
- The bot is read-only by default and never runs shell commands.
- `/restart` and `/heal` work only when you set an admin token. They are owner-only and ask for a second confirmation. The token gives the bot container access to the Docker socket.
- Full VLESS links are owner-only:
  - `TELEGRAM_OWNER_USER_ID`
  - value must be exactly one numeric Telegram user ID
  - non-owner users receive deny response for `User link`
- Link generation config is auto-generated by deploy into `monitoring/telegram-bot/link-config.json`.
- Bot may send operator guide PDFs via `sendDocument`:
  - `TELEGRAM_CLIENTS_PDF_PATH` (English, default generated `clients.pdf`)
  - `TELEGRAM_CLIENTS_RU_PDF_PATH` (Russian, default generated `clients-ru.pdf`)
  - build both with `make docs-pdf` before deploy
- Never log or return token/private keys/password-like values.

## Secrets and state handling

Optional [subscription delivery](subscriptions.md) exposes prepared client bundles through per-subscription tokens. Give the delivery account only those bundles and TLS files, without control state or SSH keys. Tokens in URLs and bundle contents are credentials; suppress subscription paths in reverse-proxy logs. Delivery-token revocation stops downloads, while VPN-user disable/removal revokes credentials already imported by clients.

- The [local workspace](#local-workspace) holds the keys and user IDs of all servers.
- The operations journal (`~/.xraykeeper/operations/`) is encrypted with a key kept next to it. Credentials passed with an operation request, such as the Telegram bot token, stay in memory and are never written to it; a plan with such a value can only be started by the process that created it. Plan snapshots keep fingerprints instead of server private keys, but they still hold user records, so protect the journal like `xraykeeper.db`.
- A [copy of the workspace](workspace-copy.md) is encrypted with a password (Argon2id and ChaCha20-Poly1305), and a changed or cut file does not open. It holds everything, also SSH keys if you include them, so its password must be strong. The password is never an argument of a command and is never logged.
- While a copy is made and checked, its parts are not encrypted in `~/.xraykeeper/work`, next to the same data. While a copy is restored, they are in a private folder next to `~/.xraykeeper`, and with `--dry-run` in the folder for temporary files. All are removed at the end, also after Ctrl-C. After a crash the next export removes its folder, and the next import removes one that is older than a day.
- Remote runtime (`/opt/xraykeeper`) contains runtime secrets/config.
- Backups may contain secrets and must be treated as sensitive.
- Deploy keeps `/opt/xraykeeper/.env` at `0600` for the deploying account, keeps Xray config at `root:<xray-gid> 0640`, and treats remote backups/snapshots as sensitive because they may contain runtime secrets.
- Keep inventory secrets in `ansible-vault`.
- Logs redact `vless://` and `hysteria2://` links and common secret-like inline values (`password`, `token`, `private_key`), but avoid logging secrets intentionally.

## Local workspace

XrayKeeper keeps its state on the computer that runs it, in `~/.xraykeeper` or the folder of `--data-dir`:

| Path | What it holds |
|---|---|
| `xraykeeper.db` | servers, their private keys, users with their IDs, quotas, deploy history, [settings](upgrades.md#settings-of-a-server) with the tokens of the Telegram bot |
| `backups/` | archives of this folder, as sensitive as the folder itself |
| `operations/` | the encrypted journal of changes and its key |
| `delivery/` | subscription bundles, setup codes, device activations, and the support contact and announcement |
| `secrets/` | the token of `xraykeeper-agent` |
| `ssh/` | the SSH key that `setup` made when the server had only a password |
| `observations/` | results of connection checks |
| `known_hosts` | host keys that you confirmed |
| `secret.key` | the optional key described below |

A user ID is a credential: whoever has it can connect as that user.

On macOS and Linux only your account can open the folder (`0700`, files `0600`). The next command
after an update also closes a workspace from an earlier version. XrayKeeper does not change parent
folders, the targets of links or other files that you keep there. If the file system does not allow
the change, XrayKeeper prints a warning and works on. Give `--data-dir` a folder of its own, because other
accounts lose access to it. On Windows the access rules of your user profile protect the folder.

The database records which version of XrayKeeper may use it. When a later version changes it in a way that
yours would damage, yours stops and names the version that it needs. Releases before 1.24.0 do not
check this, so update the command line and XrayKeeper Desk together.

### Encrypt the server keys

By default the private keys of the servers and their settings are plain text in `xraykeeper.db`, and XrayKeeper prints a warning
when it saves them. Set a secret key to encrypt them:

```bash
(umask 077; openssl rand -hex 32 > ~/.xraykeeper/secret.key)
```

The variable `XRAYKEEPER_SECRET_KEY` with such a value works too and goes before the file. XrayKeeper Desk does
not see the variables of your terminal, so use the file if you use both. XrayKeeper reads the file from
`~/.xraykeeper` also with another `--data-dir`.

- The key encrypts the REALITY private key, both VLESS Encryption values and the settings of each server. A saved
  server and its settings are encrypted when a command such as `server set-xray-version` or
  `server set-settings` saves them again.
  Older backups keep the plain text.
- The key does not encrypt user IDs, server addresses, subscriptions or anything on the servers. Use
  the disk encryption of your system for these.
- A backup of the workspace includes `secret.key` if the file is there. It does not include
  `XRAYKEEPER_SECRET_KEY`. A [copy of the workspace](workspace-copy.md) includes the key in both cases.

**Keep a copy of the key in a password manager.** Without it XrayKeeper cannot read the encrypted servers,
also from a backup. Commands stop with `sensitive field is encrypted but no key is configured`, or
with `decrypt sensitive field` when the key is a different one. The key cannot be reset, and XrayKeeper has
no command yet that changes it.

The servers and their users keep working when the key is lost. Each server has its own private key in
`/opt/xraykeeper/xray/config.json`, and [`server adopt`](workspace-copy.md#without-a-copy) reads it
from there into a new workspace. With a new private key every user needs a new link.

## Quota enforcement model

- Quota window is rolling last `30d`.
- Default quota is `300 GB` when per-user limit is unset and quota is enabled.
- User is blocked when `usage >= quota` and unblocked automatically when usage drops below quota window threshold.
- Per-user speed limiting is intentionally out of scope in this stage.

## Security validation checklist

```bash
./xraykeeper doctor <server>
./xraykeeper server status <server>
./xraykeeper server logs <server> --service xray --tail 200
./xraykeeper server logs <server> --service xraykeeper-agent --tail 200
```

## Official references

- Xray transport: https://xtls.github.io/en/config/transport.html
- Xray fallback: https://xtls.github.io/en/config/features/fallback.html
- Xray inbound: https://xtls.github.io/en/config/inbound.html
