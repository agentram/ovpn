# Monitoring operations

For client-path HTTPS checks alongside runtime metrics, see [traffic probes and Xray Checker](probes.md).

Monitoring is optional and managed by `ovpn`.
Recommended host model is clean ovpn-only.

## Stack

- Prometheus
- Alertmanager
- Grafana
- node_exporter
- cAdvisor
- `ovpn-agent` metrics endpoint
- `ovpn-telegram-bot` (Alertmanager relay + operator audit/admin assistant)

## Dashboards

Default Grafana folder `ovpn` includes:

- `ovpn Host Overview`
- `ovpn Containers Overview`
- `ovpn Agent Overview`
- `ovpn User Statistics (Local Server)` (per-user traffic and quota state for the current server)

The proxy dashboard is included in generated monitoring bundles and is active only on proxy nodes:

- `ovpn Proxy HA Overview`

`ovpn Host Overview` and `ovpn Containers Overview` include capacity-oriented panels:

- memory available and inode usage
- root disk free forecast (`predict_linear`, 24h)
- CPU usage by core
- container memory percent of host by service
- top CPU services
- restart pressure (15m)

`ovpn User Statistics` uses per-user `email` labels from `ovpn-agent` metrics. Treat Grafana/Prometheus access as sensitive.
User identities are mirrored cluster-wide by CLI flows, but this dashboard remains local per server.
Expiry state is also exported per user and uses UTC end-of-day semantics.
Sparse operational panels such as runtime operations, quota events, anomaly signals, and DB errors show zero when no events occurred in the selected window.
Certificate panels show no configured certificate instead of treating the agent's sentinel value as an expired certificate.
If it is opened on a regular VPN host, the HAProxy scrape target is shown as not proxy and backend panels remain at zero.
Container presence cards use a two-minute cAdvisor freshness window and display `1` for present or `0` for missing.
Generated Grafana provisioning includes empty `alerting` and `plugins` directories so Grafana starts without missing-provisioning-directory noise.

Quota-related metrics are rolling-window semantics:

- `ovpn_agent_user_window_30d_usage_bytes`
- `ovpn_agent_user_window_30d_quota_bytes`
- `ovpn_agent_user_quota_percent`
- `ovpn_agent_user_quota_blocked`

The agent applies a traffic block again in every collection cycle, so a restart of Xray or of the server gives access back for one cycle at most. The notification comes only when a block starts or ends.

Expiry-related metrics:

- `ovpn_agent_user_expiry_timestamp_seconds`
- `ovpn_agent_user_expired`
- `ovpn_agent_user_effective_enabled`
- `ovpn_agent_user_days_until_expiry`
- `ovpn_agent_users_expiring_2d`
- `ovpn_agent_users_expired`

Expiry semantics:

- operator input is date-only (`YYYY-MM-DD`)
- a date remains valid through the end of that UTC day
- the stored cutoff is the next day at `00:00:00 UTC`
- expired users are removed from effective runtime access even if their manual `enabled` flag is still `true`
- after an unexpected cold restart, enforcement is restored by the next agent startup/collector pass

## Connection diagnostics

`ovpn-agent` keeps lightweight connection diagnostics from the Xray access log.
The default mode is `basic`; disable it with `OVPN_CONNECTION_DIAGNOSTICS=off` before deploy.
This default collects per-user connection metadata for support, so operators who do not want that posture should set it to `off` explicitly.

The raw access log is a bounded scratch file in the runtime log directory:

- max size: `30 MiB` by default (`OVPN_XRAY_ACCESS_LOG_MAX_BYTES`)
- no backup/export
- periodically truncated by `ovpn-agent`

The agent stores only aggregates by default: last seen, accepted/rejected counts, destination family counts, top destination ports, and hashed source-network buckets (`IPv4 /24`, `IPv6 /56`).
It does not store payloads, URLs, full source IPs, real UUIDs, or raw access-log lines in SQLite.
Source-network counts are troubleshooting hints, not exact device counts, especially when one user profile is shared across several people or devices.

Operator commands:

```bash
./ovpn user diagnose --server <server> --username <user> --since 24h
./ovpn user diagnose --server <server> --username <user> --since 24h --json

./ovpn user debug start --server <server> --username <user> --duration 15m
./ovpn user debug list --server <server>
./ovpn user debug show --server <server> --username <user> --since 15m
./ovpn user debug stop --server <server> --username <user>
```

Targeted debug captures only events for the selected user while the short-lived session is active.
Duration defaults to `15m` and is capped at `24h`.
Stopping a debug session removes that user's captured debug events immediately; aggregate counters remain.
Use it for narrow support windows, for example when a user says the client is connected but one app does not load.

See [`cli.md`](cli.md) for the full `user diagnose` and `user debug` workflow, including how to list active debug sessions and interpret source-network counts.

Prometheus receives only low-cardinality connection metrics:

- `ovpn_agent_user_connection_last_seen_timestamp_seconds`
- `ovpn_agent_user_recent_connections`
- `ovpn_agent_user_recent_source_networks`
- `ovpn_agent_user_recent_ipv6_destinations`
- `ovpn_agent_connection_events_total`
- `ovpn_agent_connection_parse_errors_total`
- `ovpn_agent_connection_tailer_errors_total`

## Alert profile (balanced default)

Default alerts cover:

- host resource pressure (CPU, memory, low memory available, disk, inodes, disk-fill forecast)
- conntrack pressure (`OVPNConntrackTableHigh`, `OVPNConntrackTableCritical`) and missing conntrack metrics
- container presence/restart bursts and cAdvisor OOM events
- service pressure (`xray` high CPU, `prometheus` high memory, `grafana` high memory)
- agent health, collector runtime errors, cert expiry
- user expiry warning (`OVPNUserExpirySoon`) when an effectively enabled user is within the next 2 days of expiry
- bot health (`OVPNTelegramBotDown`, `OVPNTelegramBotPollingStale`, `OVPNTelegramBotSendFailures`)

Prometheus keeps up to `10d` of samples with a `512MB` TSDB size cap and WAL compression enabled.
Alertmanager starts with `--data.retention=168h` so weekly user-expiry repeats fit within retention.

Conntrack metrics are written every `60s` by a tiny host-side systemd timer into node-exporter's textfile collector. This avoids relying on container namespace conntrack counters and keeps node-exporter inside the private monitoring network.

Proxy nodes add:

- HAProxy metrics scrape
- HAProxy container presence alert
- foreign backend pool down alert
- backend health flapping alert

Bot metrics exported by `ovpn-telegram-bot`:

- `ovpn_telegram_bot_poll_last_success_timestamp_seconds`
- `ovpn_telegram_bot_poll_failures_total`
- `ovpn_telegram_bot_poll_failures_consecutive`
- `ovpn_telegram_bot_send_last_success_timestamp_seconds`
- `ovpn_telegram_bot_send_failures_total`
- `ovpn_telegram_bot_send_failures_consecutive`
- `ovpn_telegram_bot_watchdog_unhealthy`

## Telegram architecture

- Alert flow: `Alertmanager -> webhook -> ovpn-telegram-bot -> Telegram`
- Change events:
  - `ovpn` CLI sends runtime operation events to bot `/notify`
  - `ovpn-agent` sends quota block/unblock events to bot `/notify`
- Audit model:
  - Telegram bot uses long polling (`getUpdates`)
  - Bot `/health` is now real liveness/readiness, not a static `200 OK`
  - Bot `/metrics` is scraped by Prometheus
  - Button taps are handled via `callback_query` + `answerCallbackQuery`
  - Default mode is read-only audit (`Status`, `Services`, `Doctor`, `Users`, `Traffic`, `Quota`)
  - Optional owner-only mutating actions (`/restart`, `/heal`) are enabled only when `monitoring/secrets/telegram_admin_token` is non-empty
  - Mutating actions use Docker socket access from bot container and require two-step confirmation in chat
  - Bot reads only internal endpoints (`ovpn-agent`, `prometheus`, `alertmanager`, `grafana`, `node-exporter`, `cadvisor`, optional `haproxy`)
  - No public Telegram webhook endpoint is exposed
  - Bot surfaces local server traffic/quota view; global user identity mirroring is handled by CLI/state layer
  - `/users` shows expiry date and state (`no-exp`, `expiring`, `expired`)
  - `/doctor` includes `expiring_2d` and `expired` counts
  - Optional `User link` generation fails open: broken link config disables only that feature and does not stop alert delivery
  - Polling stale state is exposed through bot health/metrics while the process stays alive, so temporary Telegram API outages do not create a restart loop

```text
Telegram <-> ovpn-telegram-bot (long polling)
                  |
                  +-> ovpn-agent (/health, /stats/*, /quota/*, /quota/policies)
                  +-> Prometheus (/-/healthy)
                  +-> Alertmanager (/-/healthy)
                  +-> Grafana (/api/health)
                  +-> node_exporter (/metrics)
                  +-> cAdvisor (/healthz)
                  +-> optional HAProxy (/metrics on proxy nodes)
                  +-> Docker API (/var/run/docker.sock, optional)
                  +-> local clients.pdf + clients-ru.pdf (Guide PDF sendDocument, generated from docs/clients*.md)
```

## Start and check

```bash
./ovpn deploy <server>
./ovpn server monitor up <server>
./ovpn server monitor status <server>
```

If a fresh host cannot pull the monitoring images because of public-registry rate limits, preload the required images from an existing ovpn host or redeploy with explicit image overrides before running `ovpn server monitor up`.

Monitoring runtime defaults:

- Prometheus scrape/evaluation interval: `60s`
- Prometheus retention: `10d` with a `512MB` size cap
- Prometheus WAL compression: enabled
- cAdvisor housekeeping: `60s` (max `5m`)
- Critical host memory guard: `MemAvailable < 64MiB` for `2m`
- Container OOM events: alerted from cAdvisor
- Grafana background reporting and update checks: disabled
- Host memory and transient collector warnings use longer windows before firing, but still send resolved Telegram notifications.

If `monitoring/secrets/telegram_bot_token` is empty, `ovpn server monitor up` now starts the monitoring stack with `ovpn-telegram-bot` scaled to `0` (no restart loop).

Security note: enabling `telegram_admin_token` grants the bot container controlled Docker restart capability via `/var/run/docker.sock`. Keep owner account and token protected.

## Telegram setup

### 1. Create a bot with BotFather

Open Telegram and start a chat with [@BotFather](https://t.me/BotFather):

```
/newbot
```

Follow the prompts — choose a display name (e.g. `My VPN Server`) and a username (e.g. `my_vpn_server_bot`).
BotFather replies with the bot token:

```
1234567890:ABCDefGhIJKlmNoPQRsTUvwXyZ-example123
```

Keep one bot per VPN server so alerts and interactive commands are scoped to that server only.

To retrieve a token for an existing bot: `/mybots` → select the bot → **API Token**.

### 2. Find your Telegram user ID (owner-user-id)

Open a chat with [@RawDataBot](https://t.me/RawDataBot) and send any message.
It replies with a JSON dump — your numeric user ID is in `message.from.id`:

```json
{
  "message": {
    "from": {
      "id": 123456789,
      ...
    }
  }
}
```

Use that number as `--owner-user-id`. The owner ID controls who can run read-only audit commands (user list, diagnostics, link lookup) from the bot chat.

### 3. Run one-shot setup

```bash
OVPN_TELEGRAM_BOT_TOKEN=<token> \
./ovpn server monitor telegram-setup <server> \
  --owner-user-id <your-numeric-id>
```

This uploads the token, deploys the runtime bundle, starts the monitoring stack, and sends a test notification confirming the bot is connected.

### 4. Manual setup (alternative to one-shot)

Write the token directly to the host and set environment variables before deploying:

```bash
ssh <ssh-user>@<server-ip> 'install -m 600 /dev/null /opt/ovpn/monitoring/secrets/telegram_bot_token'
ssh <ssh-user>@<server-ip> 'cat > /opt/ovpn/monitoring/secrets/telegram_bot_token'
```

```bash
export OVPN_TELEGRAM_OWNER_USER_ID=<owner-user-id>  # recommended
export OVPN_TELEGRAM_NOTIFY_CHAT_IDS=<chat-id-1>

# Optional: enable owner-only /restart and /heal actions.
# export OVPN_TELEGRAM_ADMIN_TOKEN=<long-random-secret>

# Optional when using non-default bot host port:
# export OVPN_TELEGRAM_NOTIFY_URL=http://127.0.0.1:19002/notify
```

Then re-deploy and restart monitoring:

```bash
./ovpn deploy <server>
./ovpn server monitor down <server>
./ovpn server monitor up <server>
```

Owner id fallback behavior:

- If `OVPN_TELEGRAM_OWNER_USER_ID` is empty during deploy, `ovpn` writes owner id from the first `OVPN_TELEGRAM_NOTIFY_CHAT_IDS` entry.
- Recommended: keep `OVPN_TELEGRAM_OWNER_USER_ID` explicit for predictable access control.
- If the link config file is missing or invalid after deploy, the bot still starts in alerting and audit mode and marks `User link` as disabled.

Official release binaries embed the Linux `ovpn-telegram-bot` runtime binary. A normal setup does not require a sidecar binary, local Go toolchain, or source checkout. `OVPN_REPO_ROOT` is only needed for development builds without embedded runtime assets or unsupported runtime architectures.

## Telegram menu and commands

Main reply keyboard:

- `Home`
- `Status`
- `Doctor`
- `Services`
- `Users`
- `Traffic`
- `Quota`
- `Help`

Inline submenus:

- Services:
  - `Overview`
  - `Doctor`
  - per-service drilldowns (`Agent`, `Xray`, `Prometheus`, `Alertmanager`, `Grafana`, `Node Exporter`, `cAdvisor`, `Bot Self`, optional `HAProxy`)
  - owner recovery buttons (`Heal Unhealthy`, `Restart ...`) when admin token is configured
- Users:
  - `Refresh`
  - `Top`
  - `User link`
  - `Back`
- Traffic:
  - `Totals`
  - `Top 10`
  - `Today`
  - `Back`
- Quota:
  - `Summary`
  - `Over 80%`
  - `Over 95%`
  - `Blocked`
  - `Back`

Slash command fallback:

- `/start`, `/menu`
- `/status`
- `/services`
- `/doctor`
- `/users`
  - shows local quota/traffic plus mirrored expiry state
- `/traffic`
- `/quota`
- `/restart <service>`
- `/heal`
- `/guide` sends English and Russian client PDF guides when both assets are present
- `/help`
- `/cancel`

`User link` policy:

- Full `vless://...` output is owner-only (`OVPN_TELEGRAM_OWNER_USER_ID`).
- Bot accepts username or full email for lookup.
- Bot reads user status from `GET /users/status` and quota policy from `GET /quota/policies`.
- Link generation uses auto-generated `monitoring/telegram-bot/link-config.json` from server deploy data.
- The bot sends the text link first and then a QR image for mobile import; both contain the full client credential and must be treated as secrets.
- Mutating actions are owner-only, require two-step confirmation, and are enabled only with `telegram_admin_token`.
- `/users`, `/traffic`, `/quota` report local server data; user identities are mirrored globally by `ovpn user` workflows.
- Expiry alerts are sent by Prometheus/Alertmanager/Telegram and repeat per normal alerting rules until resolved.

## Stop monitoring

```bash
./ovpn server monitor down <server>
```

## Access Grafana safely

```bash
ssh -L 3000:127.0.0.1:3000 <ssh-user>@<server-ip>
```

Then open `http://127.0.0.1:3000`.

## Logs

```bash
./ovpn server logs <server> --service prometheus --tail 200
./ovpn server logs <server> --service alertmanager --tail 200
./ovpn server logs <server> --service ovpn-telegram-bot --tail 200
./ovpn server logs <server> --service grafana --tail 200
./ovpn server logs <server> --service ovpn-agent --tail 200
```

## Image pin overrides

If you need custom image tags, set overrides before `ovpn deploy`:

- `OVPN_PROMETHEUS_IMAGE`
- `OVPN_ALERTMANAGER_IMAGE`
- `OVPN_GRAFANA_IMAGE`
- `OVPN_NODE_EXPORTER_IMAGE`
- `OVPN_CADVISOR_IMAGE`
- `OVPN_TELEGRAM_BOT_IMAGE`
