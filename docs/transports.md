# Connection profiles

`xraykeeper` keeps the original TCP/REALITY profile for compatibility:

```text
vless-reality-tcp-vision = VLESS / TCP / REALITY / xtls-rprx-vision on 443/tcp
```

That profile is widely supported by current clients and existing links keep working. It is still one traffic shape, though, and in degraded networks it has not been the most reliable option.

Transport profiles make that explicit: keep the default compatibility profile live, enable one fallback profile, test it with a small set of users, and switch the server primary profile only if the tradeoff is acceptable. In current field tests, self-SNI TLS and plain XHTTP have been the most reliable fallback shapes on some degraded paths. Plain XHTTP is not transport-encrypted by itself.

## Profiles

| Profile | Status | Port | Use case |
| --- | --- | ---: | --- |
| `vless-reality-tcp-vision` | default | `443/tcp` | VLESS + REALITY. Works with the most clients. |
| `vless-tcp-tls-selfsni-web` | camouflage | `443/tcp` | TLS with a real certificate and an ordinary web page for other visitors. Cannot run next to REALITY: both need `443/tcp`. |
| `vless-xhttp-reality` | fallback | `443/tcp` | XHTTP behind REALITY, on the same port and with the same keys. Needs no domain. [Next to the TLS profile](#xhttp--reality) it uses `8443/tcp`. |
| `vless-xhttp-tls` | fallback | `443/tcp` | XHTTP on a secret path [next to the TLS profile](#xhttp--tls), on the same port and domain. Can go through a CDN. |
| `hysteria2` | fallback | `443/udp` | QUIC with a certificate for your domain. For networks that lose packets or slow down TCP. |
| `vless-xhttp-vlessenc` | fallback | `13180/tcp` | XHTTP with VLESS Encryption: forward secrecy and replay protection. Not a defence against traffic analysis by itself. |
| `vless-xhttp-plain` | fallback | `13179/tcp` | XHTTP without transport security. Works in XrayKeeper Tunnel; [newer apps refuse it](#plain-xhttp). The last fallback. |

The former `vless-reality-xhttp` and `vless-ws-tls-web` profiles are removed from the supported profile set. When an old local database contains one of those names, `xraykeeper` drops it while normalizing the server record; it is not listed, rendered, or available for new links. No manual cleanup command is required.

Before you turn on `vless-xhttp-reality`, `vless-xhttp-tls` or `hysteria2` for the first time:

- **No way back for the workspace.** After that it opens only in XrayKeeper 2.3.0 or later, also when the profile
  is off again. Older command lines and XrayKeeper Desk refuse it, so update them on every computer that uses it.
- **Deploy first.** Run `deploy` for the server with XrayKeeper 2.3.0 before you turn the profile on. The agent of
  an earlier version does not know the profile, and changes of users and limits can fail until the next deploy.
- **Apps.** XrayKeeper Tunnel for Android knows these profiles from version 0.7.0. The iPhone app does not know them.

After you change the profiles, users can be added and removed as before: until the deploy the server goes on with
the profiles that it runs. When XrayKeeper cannot find out which ones, it only takes access away and asks for a deploy.

### XHTTP + REALITY

Some networks look for long TCP connections to one site and slow them down. XHTTP splits the traffic into
ordinary HTTP/2 requests, and REALITY hides them as before.

```bash
./xraykeeper server profile enable <server> vless-xhttp-reality
./xraykeeper deploy <server>
```

- Next to `vless-reality-tcp-vision` both share `443/tcp`, the keys and the target site. Links that people have
  stay the same, and no other port is needed.
- Next to the TLS profile it uses `8443/tcp`: open this port first. When you switch between REALITY and TLS, the
  port changes. Links for this profile then stop working; managed subscriptions update themselves.
- It works on an HA entry too.

### XHTTP + TLS

This profile works only next to the [TLS profile](#tls-profile). It shares the port, the domain and the certificate:

```bash
./xraykeeper server profile enable <server> vless-xhttp-tls
./xraykeeper deploy <server>
```

- XHTTP runs on a secret path. On every other path visitors see the ordinary page, over HTTP/1.1 and HTTP/2.
- Links for the TLS profile stay the same and keep working.
- The path comes from the REALITY key of the server, so it changes with that key. When you switch the server
  back to REALITY, this profile goes off with the TLS profile.
- It works on an HA entry too.

#### Through a CDN

When a network blocks the address of your server, a CDN can stand in front: people connect to the CDN, and the CDN
connects to the server. Only this profile can go through a CDN. The others need a direct connection.

1. Create a second name at the CDN, for example `cdn.example.net`, that goes to your server over HTTPS on port 443.
   Keep `vpn.example.net` pointed straight at the server: the other profiles and the certificate need it.
2. The server has a certificate for `vpn.example.net`. If the CDN has a setting for the name that it asks the server
   for, put `vpn.example.net` there. Without it the CDN must accept a certificate with another name.
3. Turn caching off for this name, and any check that shows visitors a page before it lets them in.
4. Make a link and replace the domain in two places, after `@` and after `sni=`:

```bash
./xraykeeper user link --server <server> --username <user> --profile vless-xhttp-tls
```

```text
vless://<id>@cdn.example.net:443?security=tls&...&sni=cdn.example.net&alpn=h2#name
```

Subscriptions list the direct link only, so send this one by itself.

The CDN opens the encryption between the app and your server. It can see:

- the address of each person, the time and the amount of traffic;
- the user ID and the names of the sites that a person opens. Whoever has the user ID can use the access;
- plain HTTP pages. Pages over HTTPS stay closed to it.

So use a CDN that you trust, and only for people who cannot connect directly. Read its terms too: some CDNs do not
allow such traffic or limit it. The server sees the addresses of the CDN in place of the people, so
[source networks](cli.md#connection-diagnostics) in the diagnostics say nothing about them. Limits, end dates and counters work as before.

### Hysteria2

Hysteria2 runs over UDP, so it works next to any profile on `443/tcp`. It needs a domain and a certificate for it,
the same as the TLS profile, but the TLS profile itself can stay off.

The server needs Xray 26.12.22 or later. An older one keeps the open connections of a person whom you remove, so
XrayKeeper refuses the profile there. `xraykeeper update apply <server>` updates it.

1. Open `443/udp` in the panel of the provider and in the firewall of the server
   (`ufw allow 443/udp`, or `xraykeeper_firewall_extra_udp_ports` with Ansible). Keep `80/tcp` open for the certificate.
2. Get the certificate, unless the server has one, and turn the profile on:

```bash
./xraykeeper server certificate <server>
./xraykeeper server profile enable <server> hysteria2
./xraykeeper deploy <server>
```

- Visitors without a key see the page of the TLS profile, or a plain page when that profile is off.
- Xray reads a renewed certificate within an hour, and connections stay open.
- Limits, end dates and counters work as for the other profiles. A person who loses access is disconnected at
  once. When access comes back, an app that stayed connected has to connect again.
- Some networks block UDP completely. Keep a profile on TCP next to it.
- An HA entry does not support it.

Earlier versions of XrayKeeper Tunnel for Android than 0.7.0 and the iPhone app get a list without Hysteria2. With managed subscriptions, deploy the
server that delivers them with this version first; until then the lists leave Hysteria2 out.

### Plain XHTTP

Since July 2026, apps on Xray refuse VLESS without TLS or VLESS Encryption to a public address, so
`vless-xhttp-plain` works only in XrayKeeper Tunnel and in apps with an older core. Use
`vless-xhttp-vlessenc` instead: it has the same shape and is encrypted.

- A new managed subscription link leaves the profile out when the server offers another one. XrayKeeper Tunnel
  gets it with a setup code. Add `--plain-xhttp` to `user subscription create` or `issue` to list it.
- Subscriptions created before this change and links that people already use stay as they are.
- `doctor` gives a hint while the plain profile is on and the encrypted one is off.

An HA proxy does not support `vless-xhttp-vlessenc`; use `vless-tcp-tls-selfsni-web` or REALITY there.

### Notes

The fallback profiles are not magic. They give you controlled A/B testing and faster rotation when a network path degrades.
The `vless-xhttp-plain` profile deliberately has `security=none`, `path=/`, and no REALITY parameters because it matches simple XHTTP profiles seen working in the field. That means Xray does not add REALITY/TLS transport security on this profile. HTTPS destinations inside the tunnel are still protected by HTTPS, but the VLESS/XHTTP transport itself is not protected like the REALITY profiles. Use it only when that tradeoff is acceptable, and keep monitoring whether it remains reliable for your users.

The `vless-tcp-tls-selfsni-web` profile is different from both REALITY and plain XHTTP. It uses a real certificate for the same domain that clients connect to. Xray owns public `443/tcp`, valid VLESS clients pass through the TLS inbound, and ordinary or invalid HTTPS traffic falls back to an internal `xraykeeper-web` static site. This improves probing behavior because `https://<domain>/` returns a normal page, but it is not a guarantee that the traffic shape cannot be classified.

`vless-xhttp-vlessenc` uses XHTTP `mode=auto` and Xray's `mlkem768x25519plus.native` VLESS Encryption mode. The server-side decryption value and client-side encryption value are different secrets. xraykeeper generates them once per VPN cluster, stores them encrypted in local state, and includes only the client value in links and QR codes. Generation runs over SSH on the selected server with its pinned Xray Docker image, so the operator workstation does not need Docker. Do not copy a server-side decryption value into a client or support request.

## Enable and Test

List profiles:

```bash
./xraykeeper server profile list <server>
```

Enable an extra profile, here VLESS Encryption + XHTTP. Open its port through the host baseline first:

```yaml
# ansible/inventories/production/host_vars/<server-hostname>.yml
xraykeeper_firewall_extra_tcp_ports:
  - 13180
```

```bash
cd ansible
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/host-maintenance.yml --limit <server-hostname>
cd ..

./xraykeeper server profile enable <server> vless-xhttp-vlessenc
./xraykeeper deploy <server>
./xraykeeper doctor <server>
```

Then [compare the profiles](probes.md#compare-the-profiles) from your computer: which ones work, their delay and speed.

```bash
./xraykeeper user probe --server <server> --username <user> --all-profiles
```

`vless-xhttp-vlessenc` is confirmed with XrayKeeper Tunnel and Mihomo. Treat Streisand, Happ, and Hiddify as unconfirmed until they import the link and pass real traffic tests with the installed client version.

### TLS profile

The TLS profile owns `443/tcp`, so switch to it instead of enabling it next to TCP/REALITY. Links with REALITY to this server stop working; managed subscriptions update themselves.

This works for both `vpn` and `proxy` servers. On a proxy, use its own domain and certificate; preset routing and HAProxy failover stay in place. Attached VPN backends must keep `vless-reality-tcp-vision` enabled on `443/tcp`: the TLS profile changes only the client-to-proxy connection.

1. Create an `A` record that points the domain to the server, and save it with `./xraykeeper server set-domain <server> <domain>`.
2. Allow incoming `80/tcp` and `443/tcp`, in the panel of the provider and in the firewall of the server. Keep port 80 open: each renewal needs it.
3. Get the certificate, then switch:

```bash
./xraykeeper server certificate <server>
./xraykeeper server profile switch <server> vless-tcp-tls-selfsni-web
./xraykeeper deploy <server>
./xraykeeper doctor <server>

# Ordinary visitors see a normal page.
curl --fail --show-error https://<domain>/
```

### Certificate

`server certificate` asks once whether you accept the terms of [Let's Encrypt](https://letsencrypt.org/repository/). In a script, say it with `--accept-terms`. The command also works before `server init`.

- The server makes the private key itself, in `/opt/xraykeeper/certs`. The key never leaves the server.
- The service `xraykeeper-certificate` renews the certificate when a third of its time is left, 30 days for a certificate of 90 days. It starts with the next `deploy`. Xray reads the new file within an hour, and connections stay open.
- Port 80 is in use only for the seconds of a check. If another program holds it, the command says so and changes nothing.
- When a renewal fails, the old certificate stays in use and the server tries again after 6 hours, or later if the authority asks for it, but at least every 2 days. `doctor` shows the cause, and warns before the certificate ends.
- A new domain needs a new certificate. `server set-domain` tells you to go back to REALITY first; then run `server certificate` and switch again.
- `--replace` gets a new certificate with a new key, for example when somebody else could read the old key. The old certificate is not revoked: whoever has its key can use it until it ends. Backups and `.previous` files on the server keep old keys too, so delete them after a leak.
- If another program puts its own certificate in place, XrayKeeper leaves it alone from then on, and `doctor` says so.
- `--directory <url>` uses another ACME authority, and `--directory-ca <file>` adds its root certificate if it is private.

A certificate that came from Ansible stays as it is, and certbot renews it as before. To let XrayKeeper take over, delete the renewal of certbot and replace the certificate. The old files stay next to the new ones with the ending `.previous`:

```bash
ssh <ssh-user>@<server-ip> sudo certbot delete --cert-name <domain>
./xraykeeper server certificate <server> --replace
./xraykeeper deploy <server>
```

Then remove `xraykeeper_camouflage_enabled` from the inventory, or the next playbook run brings certbot back.

[Restoring a backup](upgrades.md#rollback-runbook) from before that keeps the new certificate, because it is valid longer. If the certificate from Ansible is the longer one, it comes back; run the takeover again, or let certbot renew it.

To go back to REALITY, run `server profile switch <server> vless-reality-tcp-vision` and `deploy`. The renewal stops, and the certificate stays on the server until you need it again.

### Certificate with Ansible

The Ansible security role can prepare the certificate, the firewall and the web page instead. Port 80 must be free for certbot. For a proxy, keep the host in the inventory's `proxy_servers` group and put these settings in its private host vars:

```yaml
# ansible/inventories/production/host_vars/<server-hostname>.yml
xraykeeper_camouflage_enabled: true
xraykeeper_camouflage_domain: vpn-a.example.net
xraykeeper_camouflage_cert_email: ops@example.net
```

```bash
cd ansible
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/security.yml --limit <server-hostname>
cd ..
```

Then switch the profile and deploy as above. `server init` preserves the certificate directory's `root:65532` ownership.
If an earlier init reset it, rerun the security playbook to restore the
`0750` directory and `0640` private key, then retry `server init` or `deploy`.

### Links for one profile

Generate a profile-specific link:

```bash
./xraykeeper user link --server <server> --username alice --profile vless-reality-tcp-vision
./xraykeeper user qr --server <server> --username alice --profile vless-tcp-tls-selfsni-web --out ~/Downloads/alice-tls.png
./xraykeeper user qr --server <server> --username alice --profile vless-xhttp-vlessenc --out ~/Downloads/alice-vlessenc.png
```

REALITY and TLS links default to `fp=firefox`. Existing profiles already imported by users do not change.
Operators can still generate explicit variants:

```bash
./xraykeeper user link --server <server> --username alice --profile vless-reality-tcp-vision --fingerprint chrome
./xraykeeper user qr --server <server> --username alice --profile vless-reality-tcp-vision --fingerprint safari --spider-x /assets/alice.js --out ~/Downloads/alice-safari.png
./xraykeeper user export --server <server> --username alice --profile vless-reality-tcp-vision --fingerprints firefox,safari,chrome --out ~/Downloads
```

REALITY links accept `firefox`, `chrome`, `safari` and `random`. Xray 26.9.8 and later refuses other fingerprints on a REALITY server, because they do not always send a post-quantum key. TLS links accept all values.

`--spider-x` is only for REALITY profiles. If omitted, xraykeeper generates a stable per-user path, so re-running link export does not create a different client profile each time.
If you want the client spider to start from the target site's root or from a known real path, pass it explicitly, for example `--spider-x /`.
For compatibility checks with older imported REALITY profiles, use `--legacy-reality`; it generates the previous client shape with `fp=chrome` and no `spx`:

```bash
./xraykeeper user qr --server <server> --username alice --profile vless-reality-tcp-vision --legacy-reality --out ~/Downloads/alice-reality-legacy.png
```

Profile-specific client fields:

| profile | `--fingerprint` | `--spider-x` | SNI source |
| --- | --- | --- | --- |
| `vless-reality-tcp-vision` | yes | yes | `reality_server_name` |
| `vless-tcp-tls-selfsni-web` | yes | no | server domain |
| `vless-xhttp-reality` | yes | yes | `reality_server_name` |
| `vless-xhttp-tls` | yes | no | server domain |
| `hysteria2` | no | no | server domain |
| `vless-xhttp-plain` | no | no | none |
| `vless-xhttp-vlessenc` | no | no | none |

Passing an unsupported field fails before xraykeeper prints a link or writes a QR code.
For example, `--spider-x` with `vless-tcp-tls-selfsni-web` fails because self-SNI uses normal TLS and fallback routing, not REALITY spidering.

Export all enabled profiles for a user:

```bash
./xraykeeper user export --server <server> --username alice --all-profiles --out ~/Downloads
```

Optionally switch the default profile used by `user link` when no `--profile` is passed:

```bash
./xraykeeper server profile switch <server> vless-xhttp-vlessenc
./xraykeeper deploy <server>
```

Do this only after testing with real clients. Switching the primary profile does not change already issued links; it only changes future link generation when `--profile` is omitted.

Keep the old profile enabled during testing.
After users have migrated, disable a non-primary profile and redeploy:

```bash
./xraykeeper server profile disable <server> vless-reality-tcp-vision
./xraykeeper deploy <server>
./xraykeeper doctor <server>
```

`disable` updates local desired state only. Old links for that profile keep working until the next successful deploy removes the Xray inbound.
The CLI refuses to disable the current primary profile; switch primary first, deploy, verify, then disable the old profile.

Link and QR commands fail early when a requested profile is unknown or disabled. That is intentional: they should not print a secret that cannot work on the selected server. The removed profile names are reported as unsupported.

## REALITY Target And SNI

`reality_target` and `reality_server_name` are server-side settings stored per server. Do not rotate them casually:

- `reality_server_name` must be covered by the TLS certificate presented by `reality_target`.
- The target should be stable, reachable from the VPN host, and behave like a normal high-traffic HTTPS service.
- Region-specific or “domestic” targets can make one network better and another worse; test them deliberately.
- Changing target/SNI requires updating server config, running `xraykeeper deploy`, and issuing fresh REALITY links.

### Check a target and choose another one

Visitors without a valid key, scanners included, are passed on to the target site, and every new
client connection reaches it too. When the site changes its TLS settings or is blocked, nobody can
connect. Check it from both ends, because the server and your users see different networks:

```bash
xraykeeper server reality check <server>
xraykeeper server reality check <server> --target www.example.com
xraykeeper server reality suggest <server>
```

The commands change nothing. They look at the site from the server over SSH and from your computer,
directly and without a proxy. Turn your own VPN off first, or the result shows the network behind it.
Only the checked sites are contacted.

| Check | A good target |
| --- | --- |
| TLS | offers TLS 1.3 |
| Key exchange | answers with X25519 or X25519MLKEM768. Only the client must send a post-quantum key; the site does not have to support it |
| HTTP/2 | offers it, like most large sites |
| Certificate | is valid for `reality_server_name` |
| Redirect | keeps visitors on the same host |
| Network | is not behind a CDN that anybody can join, such as Cloudflare: strangers could reach their own sites through your server |

`PROBLEM` means that the site must not be used, `WARNING` that it works but the server may stand out.
`NOT CHECKED` is never a good result: usually `openssl` is missing on the server. `curl` there is
needed only for the redirect, the network and the time.

`suggest` checks the current target and a short built-in list of large company sites with visitors
from many countries. Banks, authorities, hospitals and volunteer projects are left out, because
your fallback traffic goes to the target. Some of the sites use Akamai, which serves only its
paying customers. A site is suggested only when both ends see no problem; the first one is the site
that answers the server fastest, because a near site looks natural. The list is a start: a site in the
network or country of the server can be better, so check your own idea with `--target`.

The command to apply the suggestion is printed at the end. `xraykeeper doctor <server>` repeats the TLS
part of the check from the server and warns when the target stops working.

### Change the target

Targets do not have to be identical across a multi-server setup. The REALITY key
and short ID remain cluster identity parameters, while target/SNI can be changed
on one test server without blocking its deployment:

```bash
xraykeeper server set-reality-target <server> www.trip.com
xraykeeper deploy <server>
```

The command changes local desired state until `deploy` is run. Generate new
links after deployment; existing links keep their previous target/SNI values.

Client-side `--fingerprint` and `--spider-x` variants are safer levers because they change only newly generated links.

## Xray Version And REALITY Failures

An Xray image upgrade and a REALITY target change are different operations.
Test a new image on an unused server first. Check `doctor`, the Xray startup
log, and at least one client from each network that matters before changing
the repository default. Keep the previous image tag available for rollback.

The server and client versions also matter. A newer Xray release can warn or
enforce a minimum client version, so an image upgrade must be checked against
the client applications already used by people. An image-only upgrade should
not require new links, but changing the target, SNI, keys, short ID, flow, or
transport does.

Check the target from both ends when investigating a REALITY failure:

```bash
xraykeeper server reality check <server>
```

The target must be reachable from the VPN host and its certificate must cover
the configured SNI. This check validates the target; it does not
prove that an ISP will pass the client handshake. Community reports describe
middleboxes dropping fragmented or unusually large ClientHello packets, and
regional filtering can produce the same symptom as a broken server. Treat
those reports as hypotheses and compare server logs, client diagnostics, and a
known-good network.

`spiderX` is only the initial path used after a REALITY handshake. It cannot
repair a handshake that fails before authentication, and changing it alone is
not a reliable way to address operator filtering.

The current repository default is intentionally kept on the stable upstream
Xray pin. Prerelease images can be tested per server with
`server set-xray-version`, but should not be rolled out globally without a
compatibility review. See `docs/upgrades.md` for the backup, deploy,
validation, and rollback sequence.

## REALITY Client Version Policy

By default the server sets no minimum version. It still needs a client that sends a post-quantum
key; see [old client apps](upgrades.md#old-client-apps). Xray 26.7.28 and some earlier versions
refuse clients that report an old version, including some based on sing-box. On such a server
update Xray, or set the minimum explicitly:

```bash
xraykeeper server backup <server>
xraykeeper server set-reality-min-client-version <server> 1.0.0
xraykeeper deploy <server>
xraykeeper doctor <server>
```

Existing links remain valid. The setting survives init, redeploy, updates and user changes; new
servers inherit it from the first enabled server of the same role unless
`server add --reality-min-client-version <x.y.z|default>` is supplied. `default` removes it.
A minimum that refuses old clients keeps out TLS fingerprints that are easier to identify.

The setting affects only REALITY, on VPN servers and entries. It does not fix an unreachable target,
an unsupported transport or network filtering.

## Client Compatibility

REALITY TCP/Vision and TCP/TLS self-SNI HTTPS traffic are regression-tested with the pinned Xray,
sing-box and Mihomo versions, using Chrome and Firefox fingerprints with the explicit `1.0.0`
minimum for REALITY. Run `make client-compatibility` with Docker to repeat the matrix. These are
core-level tests using generated link values; GUI import, system VPN mode and individual device
builds need separate checks.

Client support differs by transport and version:

- TCP + REALITY + vision is the compatibility baseline.
- XHTTP is newer. Test the exact client and version before sending it broadly. sing-box and apps based on it do not
  support XHTTP.
- XHTTP + REALITY and XHTTP + TLS are tested with Xray and Mihomo 1.19.35.
- Hysteria2 is tested with Xray, sing-box 1.14.11 and Mihomo 1.19.35. The oldest tested Xray is 26.3.27.
- Plain XHTTP works in XrayKeeper Tunnel. Apps on Xray released since July 2026 import it but refuse to connect.
- VLESS Encryption + XHTTP requires a client implementation that supports the generated `encryption` parameter. XrayKeeper Tunnel and Mihomo are confirmed; other clients are not yet confirmed.
- TCP/TLS self-SNI needs a real certificate and a client that supports VLESS TCP TLS with vision flow. It is useful when you want the domain to answer like an ordinary HTTPS endpoint.
- WS/TLS with a real web front is a separate implementation step, not just another link parameter.

When a user reports “connected, but nothing loads”, compare profiles instead of guessing:

```bash
./xraykeeper user diagnose --server <server> --username alice --since 24h
./xraykeeper user debug start --server <server> --username alice --duration 15m
./xraykeeper user debug show --server <server> --username alice --since 15m
```

Look for whether the server sees accepted connections, rejected connections, destination attempts, and source-network changes. If accepted counts rise but traffic stalls, the problem is likely after the profile reaches Xray.

## Operational Notes

- Do not promise that any profile is unblockable. Treat profiles as resilience tools.
- Avoid opening ports you do not use; `xraykeeper` exposes extra Xray ports only for enabled deployable profiles.
- Do not enable VLESS Encryption on the self-SNI profile: Xray's VLESS `decryption` setting is incompatible with the fallback model used by that profile.
- Use separate users for separate people/devices when you need meaningful diagnostics.
- REALITY failed-auth traffic is handled by its configured target. A local fake website is only technically correct for a separate TLS/WebSocket web-front design.
- The self-SNI profile uses Xray VLESS TCP/TLS fallback. Per Xray's fallback model, fallback is available for VLESS/Trojan TCP+TLS and forwards failed auth or non-VLESS traffic to the configured destination. In `xraykeeper`, that destination is the internal `xraykeeper-web` sidecar.

References:

- Xray REALITY transport: https://xtls.github.io/en/config/transports/reality.html
- Xray fallbacks overview: https://xtls.github.io/en/document/level-1/fallbacks-lv1.html
- Xray releases: https://github.com/XTLS/Xray-core/releases
