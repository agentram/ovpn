# Client subscriptions

A subscription groups a user's active server profiles behind one URL. Publish a new snapshot after deploying endpoint or profile changes; clients receive it when they refresh the subscription. Publishing changes delivery files only.

## Managed subscriptions

In Desk, open **Users** and select **Create and share** to create a VPN user and issue either a one-time setup code or a personal HTTPS link. The user scans it or enters it in XrayKeeper Tunnel. The same link works in clients that accept a Base64 list of links, and [opens a page](#page-for-people) in a browser. Subscriptions use the existing per-server traffic quotas.

1. Choose where subscriptions are served. On a server with the [TLS profile](transports.md#tls-profile) and a domain, run `xraykeeper server delivery <server> --enable` and deploy it: the server then answers `/sub/`, `/activate` and `/device/` on its own HTTPS origin. Otherwise run the delivery service with access to the workspace's `delivery/bundles` and `delivery/invites` directories behind HTTPS.
2. Opt in each public entrypoint with `xraykeeper server subscription <server>`, then deploy it. Pass `--publish=false` to remove a server from managed subscriptions. For HA, opt in to the proxy and any backends you intend to offer as separate direct connections.
3. Create a subscription with `xraykeeper user subscription create --username <user>`. With a delivery server the base URL defaults to its domain; otherwise add `--base-url https://subscriptions.example.net`. Add `--format link` for a reusable HTTPS link. The command prints a QR code to scan in XrayKeeper Tunnel; when copying text instead, copy the whole line including `OT1:`.

The HTTPS link of a new subscription leaves out `vless-xhttp-plain` when the server offers another profile, because [newer apps refuse it](transports.md#plain-xhttp). XrayKeeper Tunnel gets it with a setup code. Add `--plain-xhttp` to list it in the link; `user subscription issue --plain-xhttp` does the same for an existing subscription. Subscriptions created by earlier versions keep listing it. A delivery server follows this after it is deployed with the new version.

With a delivery server, XrayKeeper copies changed bundles and new setup codes to it over SSH after each change and before its deploy. App activations are recorded on the server and copied back to the workspace on every sync, so activated devices keep working when the delivery domain moves to another server. Links and codes contain the delivery domain, so a new domain needs new access. A failed copy is reported and retried by the next `xraykeeper subscription sync` (Desk runs it every five minutes).

`xraykeeper server delivery <server> --disable` saves the server's activations, removes subscription files from it at once and stops the service with the next deploy. Use `--offline` only when the server is gone. Disable delivery before `server remove` or `server cleanup` of its server; both refuse until then. Enable delivery on one server at a time. An HA entry server and its backends cannot deliver: backends keep REALITY on `443/tcp`, so use another server with self-SNI TLS or an external delivery service. A delivery server answers subscription and activation paths with XrayKeeper version headers, so active probing of its web origin can identify it as an XrayKeeper delivery server.

XrayKeeper publishes profiles from the most recent verified deploy. `server restore` keeps them published; `server cleanup` withdraws the server until it is deployed again. A new or changed provider endpoint is published after deployment, and XrayKeeper Tunnel refreshes when it opens and the saved list is stale. Its background schedule is subject to the operating system. Desk retries transient failures and reconciles quota state every five minutes while open. To keep reconciliation running on a headless control host, schedule `xraykeeper subscription sync` every five minutes in that workspace. The HTTP delivery service can continue serving existing files while the publisher is offline.

### Page for people

A subscription link opened in a browser shows a page: whether access is on, the last day, the traffic left,
buttons for common apps, a QR code and the link. The language is English, Russian or Chinese, as the browser asks.
The page has no scripts and loads nothing from other sites. An unknown link gets the same empty `404` as before,
and a turned-off subscription says so.

Apps still get the list of links. The page is shown only when the browser says that a person opened the address
(the `Sec-Fetch-Mode` and `Sec-Fetch-Dest` headers over HTTPS). A browser without these headers, such as Safari
before 16.4, shows the list; add `?format=page` to the link there.

A delivery server shows the page after it is deployed with this version. The link, the QR code and the buttons have
the domain of the server. If people open the subscriptions at another address, such as your own proxy in front of
the server, name that address at every deploy of the server:

```bash
XRAYKEEPER_DELIVERY_PUBLIC_URL=https://sub.example.net ./xraykeeper deploy <server>
```

This changes only the page; links are made with `--base-url`. For `subscription serve` use
`--public-url https://sub.example.net`. Without it the service takes the name from the request, so a proxy must pass
the name and the port on (`proxy_set_header Host $http_host;` in nginx). When the service does not know its public
address, the page asks to copy the address from the browser.

### Formats

| Add to the link | Answer |
|---|---|
| nothing, or `?format=base64` | the Base64 list of links |
| `?format=mihomo` | a complete Mihomo profile |
| `?format=xray` | a list of complete Xray JSON configurations |
| `?format=page` | the page for people |

- Clash Verge, FlClash and Clash Meta for Android get the Mihomo profile without a parameter, because they cannot
  import the list. Every other app gets the list unless the link asks for something else.
- With several profiles both formats have an entry `Auto`: the app measures all servers through the VPN with
  `https://www.gstatic.com/generate_204` every five minutes and uses the fastest one. `Auto` never uses
  `vless-xhttp-plain` while there is another profile; in Mihomo a person can still choose it.
- The Mihomo profile needs Mihomo 1.19.35. It sends private networks (`192.168.0.0/16`, `fc00::/7` and the like)
  directly and everything else through the VPN.
- The Xray format leaves out `vless-xhttp-plain`, because Xray refuses the whole configuration with it. A link with
  no other profile answers `406`. The local ports are `10808` (SOCKS) and `10809` (HTTP).
- XrayKeeper Tunnel for Android gets [Hysteria2](transports.md#hysteria2) from version 0.7.0. Earlier versions, the
  iPhone app and every app that asks for `text/plain` get a list without it. While a delivery server runs a version before 2.3.0, all lists leave it out.
- The Xray format contains Hysteria2 when the server offers it. It is tested with Xray 26.3.27 and later; an app with an Xray that does not know Hysteria2 cannot use this format.
- An older delivery server ignores the parameter and sends the list.

`make client-compatibility` sends traffic through both formats with the pinned Xray and with Mihomo 1.19.35.
Import in the apps themselves is not part of the tests.

### Support contact and announcement

```bash
./xraykeeper subscription set-info --support-url https://t.me/example \
  --web-page-url https://example.net/vpn --announce "Maintenance on Sunday, 02:00-03:00 UTC"
./xraykeeper subscription info
```

The values are for all managed subscriptions. Apps get them in the headers `Support-Url`, `Profile-Web-Page-Url`
and `Announce`, and the page shows them. Which of them an app shows depends on the app. Addresses must start with
`https://`. The announcement is one line of at most 200 characters. A value that you do not give stays;
`--announce ""` removes it. Without values the answers have no such headers.

### Access status

Managed answers on `/sub/` and `/device/` carry the user's access status:

- `Subscription-Userinfo: upload=0; download=<used bytes>; total=<quota bytes>; expire=<unix seconds>`. Unknown parts are omitted: usage is sent only with a quota, `expire` only with an expiry date. With quotas on several servers it reports the published server with the least remaining traffic in its rolling 30-day window.
- An empty list answers `204` with `OVPN-Subscription-State: empty`. `OVPN-Subscription-Reason` adds `expired` when the expiry date has passed or `quota` when a traffic quota blocks the user; it is absent otherwise. A disabled subscription answers `410` with `OVPN-Subscription-State: disabled`.

Expiry, quota and state changes, and usage reaching 80 % or 100 % of the quota, are published at the next sync. Other usage changes, and a switch to the quota of another server, are published together, at most every 30 minutes. An unreachable server keeps its last published usage. Bundles published by earlier versions have no status and keep their answers until the next sync.

A delivery server sends the status after it is deployed with 1.18.0 or later. Use the same Core version in Desk and in a scheduled `xraykeeper subscription sync` on one workspace: an earlier publisher removes the status, the support contact and the announcement, and lists quota-blocked servers again. The next sync of the newer version returns them.

Use `xraykeeper subscription list --username <user>` to compare the support ID and profile revision in a problem report with the published list. Use `xraykeeper user subscription issue` to give another phone a code. With `--format link`, issuing a new link also stops updates for earlier device codes. Use `xraykeeper user subscription disable --username <user>` to stop both delivery and VPN access. Check the operation's per-node results and retry any failed step. Keep the bundles and invitation directory private and exclude them from backups that are shared publicly.

### Profile names

Optionally create `<data-dir>/delivery/profile-labels.json` in the Desk or CLI
workspace. Use the registered server name as the key and stable transport IDs
for profile names:

```json
{
  "example-node": {
    "name": "VPN",
    "profiles": {
      "vless-reality-tcp-vision": "Основной",
      "vless-tcp-tls-selfsni-web": "Резервный",
      "vless-xhttp-plain": "Резервный 2"
    }
  }
}
```

Issuing access or running `xraykeeper --data-dir <data-dir> subscription sync` applies
the names to the labels after checking the node. Missing overrides use
the default names `REALITY`, `TLS`, `Encrypted XHTTP`, `Plain XHTTP`, `XHTTP + REALITY`,
`XHTTP + TLS` and `Hysteria2`. Subscriptions list profiles in that order, so an app that takes the first one keeps it when you turn on another;
the server primary profile does not change the client order. To keep the names
used before 1.16.0, set each profile name to its profile ID. If the file is invalid, the last published list is kept.
Changing a label does not change the endpoint or profile identity. Clients
still filter the list according to their transport support.

Names start with the flag of the server's country, for example
`🇩🇪 example-node · REALITY`. A deploy of a server whose country is unknown
detects it: the server asks a public service (Cloudflare, ipinfo.io or
country.is) where its own address is. An HA entry shows its own country.
Correct it with `xraykeeper server set-country <server> <code>`, or use `none` for no
flag and no lookup, then run `xraykeeper subscription sync`; no deploy is needed and
links stay valid. A custom server name that already starts with a flag is kept
as it is.

## Export a file

```bash
./xraykeeper user subscription export --username alice --out ./alice-subscription.txt
```

The default format is a Base64-encoded list of links, one primary profile per enabled server. Use `--server <server>` to select one node, `--all-profiles` to include all enabled profiles on the selected nodes, also `vless-xhttp-plain`, or `--format links` for plain text. A bundle supports up to 256 profiles. Missing, disabled, expired and locally quota-blocked users are excluded. Profiles retain their existing transport compatibility limits; including a profile does not add support to a client.

Files contain client credentials and are written atomically with mode `0600`. Static exports must be regenerated when access changes. No SSH connection or VPN user mutation is involved.

## Publish a stable URL

Prepare a private directory and create a subscription:

```bash
mkdir -m 700 subscription-bundles
./xraykeeper user subscription publish --username alice \
  --bundle-dir ./subscription-bundles \
  --base-url https://subscriptions.example.net
```

The command prints a subscription ID and a secret URL once. Save the ID for updates; give the URL only to its intended user. The delivery token is stored as a SHA-256 hash and cannot be recovered from a bundle. Bundles contain client credentials, node labels and per-profile expiry, without server private keys or agent tokens.

After deploying a replacement node or changing access, refresh the same ID:

```bash
./xraykeeper user subscription publish --username alice \
  --bundle-dir ./subscription-bundles --id <subscription-id>
```

The URL stays unchanged. Repeat the intended `--server` or `--all-profiles` selection on each publication. Refreshing with no eligible profiles makes the URL return `404`; publishing eligible profiles again restores the same URL. Updates are atomic, and concurrent publishers or revocations for the same ID are rejected. If a publisher is interrupted, confirm it has stopped before removing its `<subscription-id>.lock` directory.

## Deliver prepared bundles

Run the delivery service on a separate account or host with only the prepared directory, CLI executable and optional TLS files:

```bash
./xraykeeper subscription serve --bundle-dir ./subscription-bundles
```

The default listener is `127.0.0.1:8088`, suitable for a local TLS reverse proxy. Preserve the `/sub/` path when proxying. For direct HTTPS delivery:

```bash
./xraykeeper subscription serve --bundle-dir ./subscription-bundles \
  --listen 0.0.0.0:8443 --tls-cert <fullchain.pem> --tls-key <private-key.pem>
```

Use a base URL matching the public HTTPS origin and port. Plain HTTP is permitted only on literal loopback addresses, including a base URL such as `http://127.0.0.1:8088` for local testing. The default service accepts `GET` and `HEAD`, exposes `/health`, and requires no local control database, inventory or SSH keys. Mount only the bundle directory read-only when isolating it in a container; publish or synchronize individual files in that directory. Requests are not logged by the service. Configure any reverse proxy to suppress `/sub/` URLs in access logs and tracing: the URL is a credential.

Unexpired profiles are selected at request time. Other state changes require republishing or revocation; the service has no connection to the control database. Responses disable caching and advertise a six-hour refresh interval; client behavior can differ. Published subscriptions advertise no quota or traffic header; managed subscriptions report [access status](#access-status).

## Activate XrayKeeper Tunnel

To issue a one-time code for a published subscription, create a separate private invitation directory and pass it to `subscription serve --invite-dir ./invites` in addition to the bundle directory. The service needs write access to the invitation directory and read access to the bundles.

```sh
mkdir -m 700 invites
xraykeeper subscription invite --bundle-dir ./subscription-bundles --invite-dir ./invites \
  --id <subscription-id> --base-url https://subscriptions.example.net
```

Give the code to the intended user for **Enter code**. Add `--out ./invite.png` to issue a new code as a QR image. A code expires after 30 minutes by default and activates one app installation. Use `--ttl 72h` when the recipient needs three days to activate. The app can retry the same activation after an interrupted request. Preserve the `/activate` and `/device/` paths at the HTTPS reverse proxy. Exclude activation request bodies and secret URLs from logs.

The installation follows the same published profile list. Rotating or revoking the parent subscription stops updates for its activated installations. Server-side access uses the underlying VPN user's credentials.

## Rotate or revoke delivery

Rotate a lost or disclosed URL without changing the VPN user's UUID:

```bash
./xraykeeper user subscription publish --username alice \
  --bundle-dir ./subscription-bundles --id <subscription-id> \
  --rotate-token --base-url https://subscriptions.example.net
```

The old token stops working and the command prints a new URL. To stop delivery entirely:

```bash
./xraykeeper subscription revoke --bundle-dir ./subscription-bundles --id <subscription-id>
```

Revoking or rotating a subscription token stops future downloads. Already imported VPN credentials remain usable until the VPN user is disabled, removed or its credentials are changed. Use `user disable --username alice` or `user rm --username alice` to revoke VPN access across enabled servers. If the command names a server that still waits, [finish the change there](cli.md#when-a-server-does-not-answer). Then refresh or revoke its published subscriptions.

## Compatibility

The Base64 link-list format is consumed by [v2rayN](https://github.com/2dust/v2rayN/blob/master/v2rayN/ServiceLib/Handler/SubscriptionHandler.cs) and documented by [Xray Checker](https://xray-checker.kutovoy.dev/configuration/subscription/). Add the URL as a subscription rather than as one VLESS node. The automated regression covers HTTPS delivery, Base64 decoding and native Xray traffic for REALITY/TCP and self-SNI TLS; import in individual GUI app versions still needs verification. Existing [transport compatibility limits](transports.md) apply, especially to experimental profiles. A link list alone does not choose a server; the [complete formats](#formats) do.

## When the delivery server is lost

People keep the profiles that their apps already have; only updates stop. To bring updates back under the
same links, turn delivery off on the lost server with `xraykeeper server delivery <server> --disable --offline`,
turn it on for another server with the TLS profile, point the domain to it and deploy. App activations
copied by the last sync move along; a device that was activated later needs a new code.

XrayKeeper does not write subscriptions for static hosting such as an object store or a pages service:

- the files hold working access, and the address of each file is the secret link, so the hosting and its logs
  would have both; the delivery service keeps only a hash of the link;
- one file is one format, but a link here answers each app in its own format and shows a page in a browser;
- most static hosting cannot send the headers with the traffic, the expiry date and the name;
- the service leaves out expired access at the moment of a request, and a cache would go on sending it.

## Upgrading from account-based delivery

Remove the legacy account flags from the delivery service configuration before restarting it.
Update the HTTPS delivery service before issuing access. Keep the bundle and invitation directories in place. HTTPS subscription URLs and already
claimed anonymous device subscriptions continue to refresh. Issue a fresh code for any
unclaimed legacy invitation or device previously enrolled through account sign-in.
Cached profiles can remain usable until access expires or is revoked on the VPN servers.
