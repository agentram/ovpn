# High Availability Proxy Topology

Put one entry server in front of several VPN servers. If one of them fails, new connections go to another.

## Goal

Add a preset-driven `proxy` entrypoint in front of existing foreign `vpn` servers without breaking current direct users.
The first built-in preset is Russia (`ru`), but server names should be your own generic names.

Resulting behavior:

- current direct users on existing `vpn` servers keep working unchanged
- new or migrated users can receive one proxy link
- destinations matched by the active proxy preset exit directly from the proxy
- all other destinations are relayed through foreign backend `vpn` servers
- backend failure is handled by local HAProxy failover on the proxy node

## What the proxy host is

The proxy host is a normal `xraykeeper` server record with:

- `role=proxy`
- `proxy_preset=<country-preset>`
- one public domain for client entry
- one or more attached backend `vpn` servers

The proxy host does not replace existing backends.
It is an extra entrypoint layered on top of them.

The proxy's client entrypoint can use `vless-xhttp-reality` next to REALITY, or `vless-xhttp-tls` next to the TLS profile, without further setup. `hysteria2` and `vless-xhttp-vlessenc` are not supported there. It can also use `vless-tcp-tls-selfsni-web` with its own domain, certificate and fallback site; follow the [self-SNI setup](transports.md#tls-profile). The proxy-to-backend connection still uses REALITY on `443/tcp`, so attached VPN backends must retain `vless-reality-tcp-vision`.

## How the proxy host is bootstrapped

Host bootstrap remains the same as for regular VPN nodes.

Ansible owns only:

- base OS preparation
- Docker / Compose
- SSH hardening
- firewall / fail2ban / host security

`xraykeeper` owns:

- runtime config rendering
- Xray config
- HAProxy config
- monitoring bundle
- deploy / doctor / user state

Recommended order ([commands](#step-by-step-rollout)):

1. Add the proxy host to Ansible inventory under `proxy_servers`.
2. Run Ansible bootstrap and security playbooks.
3. Register the host in local `xraykeeper` state with `--role proxy --proxy-preset <preset>`.
4. Attach at least one backend and deploy that backend.
5. Initialize the proxy and validate it.

## What runs on the proxy host

After `xraykeeper deploy <proxy>`, the proxy host runs:

- `xray`
  - public client inbound on `443/tcp`
  - split routing logic
  - direct egress for preset-local routes
  - `foreign-pool` relay outbound for all non-local routes
- `haproxy`
  - local TCP failover layer for foreign backends
  - Prometheus metrics on `:8404/metrics`
- `xraykeeper-agent`
  - runtime/API health and local metrics
- optional monitoring stack:
  - `prometheus`
  - `alertmanager`
  - `grafana`
  - `node-exporter`
  - `cadvisor`
  - `xraykeeper-telegram-bot`

Additional proxy-only runtime files:

- `/opt/xraykeeper/haproxy/haproxy.cfg`
- `/opt/xraykeeper/geodata/geosite.dat`
- `/opt/xraykeeper/geodata/geoip.dat`

## Traffic flow

### Preset-local traffic

Client -> proxy Xray -> `direct`

Traffic matched by the active proxy preset does not traverse foreign backends.

### Foreign traffic

Client -> proxy Xray -> `foreign-pool` -> local HAProxy -> selected foreign backend -> remote internet

If one backend fails, HAProxy routes new connections to another healthy backend.

HAProxy checks every backend every 5 seconds. Until it notices that one is gone, a new connection sent
there waits up to 2 seconds and then goes to another backend. With one backend lost and another one
working, new connections are slower for a few seconds but do not fail.
Connections that were already open through the lost backend are not moved. If the server vanished
without closing them, an app can wait up to 2 minutes before it connects again.
Entry servers installed by XrayKeeper 1.23.0 or older get this with their next `xraykeeper deploy`.

If all foreign backends fail, foreign traffic fails closed.
It is not sent directly from the proxy country.

## Proxy presets

Proxy behavior is selected by `proxy_preset`.
If it is omitted, `xraykeeper` defaults proxy nodes to `ru` for backward compatibility with the first HA implementation.

Current built-in presets:

- `ru`
  - direct domains: `geosite:ru-available-only-inside`, `.ru`, `.su`, `.xn--p1ai`
  - direct IPs: `geoip:ru`, `geoip:private`
  - geodata defaults: runetfreedom geosite/geoip feeds
- `cn`
  - alias: `china`
  - direct domains: `geosite:cn`, `.cn`, `.xn--fiqs8s`, `.xn--fiqz9s`, `.xn--55qx5d`, `.xn--io0a7i`
  - direct IPs: `geoip:cn`, `geoip:private`
  - geodata defaults: Loyalsoldier `v2ray-rules-dat` geosite/geoip release feeds

Future presets can be added without changing the `proxy` role model itself.

## How presets determine local destinations

The proxy uses Xray split-routing rules in this order:

- country geosite data for the selected preset
- explicit country domain suffixes for the selected preset
- country GeoIP data for the selected preset
- `geoip:private`

Anything matched by those rules is sent to `direct` on the proxy.
All remaining user traffic is sent to `foreign-pool`, which is the local HAProxy-backed relay to foreign VPN servers.

This means routing is based on a mix of:

- Xray geosite data for known country-local services
- explicit country domain suffixes
- country IP geo matches
- local/private address ranges

If a destination does not match those rules, it is treated as foreign.

Routing uses Xray `domainStrategy=AsIs`.
That keeps domain names available to domain/geosite rules and diagnostics, but it also means GeoIP direct rules are evaluated for IP-literal destinations rather than by resolving unmatched domains during route matching.
For proxy presets, make sure important country-local services are covered by `geosite` data or explicit domain suffix rules; otherwise unmatched domain destinations fall through to the foreign pool.

## Existing users and compatibility

Existing users continue working because:

- current `vpn` runtime path is unchanged
- `proxy` is additive and opt-in
- existing user links remain valid
- existing `vpn` servers are not converted into proxy nodes

Operationally this means:

- no disruption for users who stay on direct backend links
- HA becomes available only for users moved to the proxy entrypoint
- old links remain the rollback path during migration

## Step-by-step rollout

1. Prepare the proxy host with Ansible:

```bash
cd ansible
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/bootstrap.yml --limit <proxy-host>
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/security.yml --limit <proxy-host>
```

2. Register the proxy in local state:
Use `--proxy-preset cn` for China-local direct routing.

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

3. Attach one backend first:

```bash
./xraykeeper server backend attach --proxy <proxy> --backend <vpn-backend-1>
```

The first attach lazily provisions the shared backend relay identity if the backend does not have one yet.

4. Deploy the attached backend first:

```bash
./xraykeeper config validate --server <vpn-backend-1>
./xraykeeper deploy <vpn-backend-1>
./xraykeeper doctor <vpn-backend-1>
```

5. Initialize, validate, and deploy the proxy:

```bash
./xraykeeper server init <proxy>
./xraykeeper config validate --server <proxy>
./xraykeeper deploy <proxy>
./xraykeeper doctor <proxy>
```

`server init <proxy>` requires at least one attached backend because proxy rendering needs a backend pool.
Deploying the backend before the proxy makes the backend relay identity live before client traffic reaches the proxy.

6. Start monitoring:

```bash
./xraykeeper server monitor up <proxy>
./xraykeeper server monitor status <proxy>
```

If a fresh host hits public registry pull limits, preload the monitoring images from another xraykeeper host or redeploy with explicit image overrides before starting monitoring.
The HA design does not require Docker Hub specifically; it only requires that the configured image references are reachable on the proxy host.

7. Verify:

- `haproxy` is running
- Prometheus scrapes `haproxy`
- Grafana shows `xraykeeper Proxy HA Overview`
- Telegram bot shows `haproxy` in Services on the proxy
- preset-local routes exit directly
- foreign routes use the attached backend

8. Attach additional backends one by one:

```bash
./xraykeeper server backend attach --proxy <proxy> --backend <vpn-backend-2>
./xraykeeper server ha-apply <proxy>
./xraykeeper doctor <proxy>
```

9. Pilot proxy links with a small user set.

10. Migrate existing users in batches only after the proxy path is stable.

## Monitoring expectations on the proxy

Proxy monitoring adds:

- HAProxy scrape target in Prometheus
- backend pool alerts
- HAProxy container alerts
- proxy dashboard: `xraykeeper Proxy HA Overview`
- Telegram bot HAProxy service visibility and restart action

## Failure model

HA covers the backends only. The proxy host itself is a single point of failure.

If the proxy host dies:

- direct users on existing backends still work
- proxy users lose service until the proxy host is restored

## Troubleshooting

### Client connects but sites load forever

This usually means the client-to-proxy leg is working, but the proxy-to-backend leg is broken.

Check in this order:

1. Proxy Xray logs:

```bash
./xraykeeper server logs <proxy> --service xray --tail 200
```

Expected: `vless-reality -> foreign-pool` for the affected user.

2. HAProxy counters on the proxy:

```bash
./xraykeeper server logs <proxy> --service haproxy --tail 200
```

And in Grafana / Prometheus:

- `haproxy_backend_sessions_total`
- `haproxy_server_sessions_total`

Expected: counters increase while the user retries traffic.

3. Backend Xray logs:

```bash
./xraykeeper server logs <vpn-backend> --service xray --tail 200
```

Expected: traffic from the proxy is accepted by `proxy-service@cluster`.

If the backend logs `invalid request user id`, the backend was not redeployed with the current proxy service identity.
Redeploy the backend first, then redeploy the proxy if needed.

4. Backend doctor check:

```bash
./xraykeeper doctor <vpn-backend>
```

The backend doctor verifies that the live runtime config contains `proxy-service@cluster` when that backend is attached to a proxy.

## Commands you will use most

```bash
./xraykeeper server backend list --proxy <proxy>
./xraykeeper config validate --server <proxy>
./xraykeeper deploy <proxy>
./xraykeeper doctor <proxy> --include-logs
./xraykeeper server logs <proxy> --service haproxy --tail 200
./xraykeeper server monitor status <proxy>
```

## Apply and verify the pool

Back up and apply the attached backends and proxy as one reviewed operation:

```bash
xraykeeper server ha-apply <proxy>
```

It backs up and applies attached backends before the proxy, stops on a failed
dependency, and verifies that HAProxy sees every expected backend as available.
A partial or interrupted application requires a new reviewed plan. If one of the
servers was [changed from another computer](first-server.md#changes-from-an-older-copy),
nothing is applied to any of them.

To remove a backend, detach it and run `ha-apply` again. The proxy is applied
first, then the removed backend. A removed backend keeps the pool service user
until the proxy stops routing to it, so the order of manual deploys does not
break connections. When no backend is left, `ha-apply` applies the proxy with an
empty pool: it drops traffic that it would send to the pool and keeps direct
routes. A plain `xraykeeper deploy <proxy>` still refuses a proxy without backends.

After upgrading to 1.18.4, run `ha-apply` once for each proxy before deploying a
detached backend: earlier versions did not record which backends a proxy routes
to. Use the same Core version in Desk and the CLI.

The CLI reads the authenticated agent `/ha/status` endpoint through the existing
SSH transport. The agent fetches the internal HAProxy Prometheus endpoint; no
additional public port is opened. Stable node labels avoid confusing desired
pool order with the deployed order. Old agents/configs show unknown readings
until updated and applied.

HAProxy uses round-robin TCP forwarding among available backends. Attachment
priority orders the list and application steps; it does not select an exclusive
primary backend. TCP pool health does not prove a user's VLESS authentication
or HTTPS access. The user check matrix reports that separately. Backend HA does
not provide redundancy for the entry server itself.
