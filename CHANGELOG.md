# Changelog

All notable changes to this project will be documented in this file.

The format is based on Keep a Changelog and this repository uses plain semantic versions without a `v` prefix.

## 2.3.0

Nothing changes for a server until you turn a new profile on. Links, keys and settings stay. Update the
command line and XrayKeeper Desk on every computer together.

More ways to connect:

- `vless-xhttp-reality`: XHTTP with REALITY. It shares port `443/tcp` with the present REALITY profile, or takes
  `8443/tcp` next to the TLS profile (#180).
- `hysteria2`: Hysteria2 on `443/udp` with the certificate of the server, for networks that lose packets. Keep a
  TCP profile next to it, because some networks block UDP (#181).
- `vless-xhttp-tls`: XHTTP on a secret path of the TLS profile, on the same port and domain. Every other path
  shows the ordinary page. The guide has the settings for a CDN in front of the server (#182).
- `server profile list` says what each profile is for, which port it needs and which apps can use it. Turning a
  profile on names what is missing: a certificate, a domain or an open port (#183).
- `user probe --all-profiles` opens a site and downloads a file through every profile of a server, and shows
  which work, the delay and the speed (#183).
- After you turn a new profile on, the workspace opens only in 2.3.0 or later, also when the profile is off again.
  The command says so before it saves the change.
- Deploy a server with 2.3.0 before you turn a new profile on there; the command says so when it is older.
- Hysteria2 needs Xray 26.12.22 on the server, which disconnects a removed person at once: run `update apply` first.
- While a server that delivers subscriptions has an earlier version, or after `server restore`, its lists leave
  Hysteria2 out: deploy that server.
- New profiles work in XrayKeeper Tunnel for Android from 0.7.0. The iPhone app does not know them.
- Users can be added and removed between a change of the profiles and the deploy: the server goes on with the
  profiles that it runs. The TLS profile and Hysteria2 are refused without a domain name.

Subscriptions:

- The page of a subscription opens XrayKeeper Tunnel for Android 0.7.0 with one tap (#151).
- The guide says how to bring subscriptions back when the delivery server is lost (#154).

Installation:

- `brew install agentram/tap/xraykeeper` on macOS and Linux, a Scoop package for Windows, and `.deb` and `.rpm`
  files in every release. `update` names the command of the package manager that installed the program (#169).

## 2.2.0

Deploy each server again to get the new subscription page, formats and checks. Update the command line and
XrayKeeper Desk on every computer together.

Subscriptions:

- A subscription link opened in a browser shows a page with the access state, last day, traffic left, QR
  code and app buttons in English, Russian or Chinese (#151).
- Subscriptions are also available as a Mihomo profile (`?format=mihomo`) and Xray JSON (`?format=xray`),
  with automatic choice of the fastest server. Clash Verge, FlClash and Clash Meta for Android get the Mihomo
  profile by themselves; other apps get the same list as before (#152).
- `subscription set-info` adds a support contact, a web page and an announcement (#153).
- If users open subscriptions through your own proxy, set `XRAYKEEPER_DELIVERY_PUBLIC_URL` for the deploy, or
  `--public-url` for `subscription serve`.

Certificates:

- `server certificate` gets a certificate from Let's Encrypt for the TLS profile, and the server renews it by
  itself, without Ansible. The private key never leaves the server, and you accept the terms once (#150).
- A certificate from Ansible or certbot stays as it is; `--replace` lets XrayKeeper take over. `doctor` checks
  the end, domain and key of the certificate, the last renewal and what Xray really shows.

Recovery:

- `workspace export` writes servers, users and keys to one file protected by a password, also on a schedule,
  and `workspace import` restores it on another computer. After an import, subscriptions are not sent to the
  server until you run `subscription sync` or deploy the server that delivers them. `doctor` warns when there
  is no recent copy (#155).
- `server adopt` rebuilds the records of an installed server (2.0 or later) from the server itself when the
  workspace is lost. It changes nothing on the server, and the links that people have keep working. If a
  deploy would change something, the server waits until you accept the list (#156).
- User changes, `update` and `update apply --all` name an adopted server that waits, because people whom you
  remove keep access there until you accept and deploy it. Entry and VPN servers of an HA pool cannot be
  adopted.
- A restored or rebuilt workspace opens only in 2.2.0 or later of the command line and XrayKeeper Desk.

Safer deploys:

- A deploy that breaks a working server returns it to the backup made before it, as `update apply` does. After
  a return or `server restore`, people who were removed or disabled since the backup stay without access, and
  a newer certificate stays (#159).
- The workspace keeps the deploy settings of each server: Telegram bot, security profile, diagnostics, ports
  and images. See `server settings` and `server set-settings`. The first change after the update reads them
  from the server. With saved chat IDs, user changes from every terminal and from Desk send Telegram
  notifications (#158).
- A change from a computer with an older copy of the workspace is refused. `server take-over` goes on from
  this computer on purpose (#157).
- `update apply` goes on with a warning when the certificate was already bad, unless the restart would cut
  everyone off.

Also:

- A user change no longer drops the access log setting, and commands use the agent port of the server.
- A user without a traffic limit keeps "no limit" when a deploy adds this user to another server.
- Values for `.env` that the shell of a server would run as a command are refused before a deploy, and the
  error names the setting.
- SSH commands never read a server address as an option.
- The certificate alerts of Prometheus work on servers with the TLS profile.

## 2.1.0

- `xraykeeper setup` takes you from an empty server to a QR code. It asks for the address and the name
  of the first person, confirms the host key, checks and installs the server, and opens a site through
  the new access. It can be stopped and started again, and shows every command that it runs (#146).
- A server that came with a password needs no SSH key of yours: `setup` asks for the password once,
  installs a new key and uses only the key afterwards. The password is not saved (#147).
- Errors say what happened, what to do next and a code for the search, once and without the list of
  flags. A misspelled command suggests the right one (#144).
- ARM64 servers need no setting: XrayKeeper asks the server for its processor (#175).
- `server set-domain` gives a server a domain after the installation.
- The first installation stops when the server already runs XrayKeeper from another workspace, instead of
  replacing its keys and ending the links of its users. User changes, `server set-host`, subscription
  delivery and `server restore` leave such a server alone too.
- A guide to [the first server](docs/first-server.md): size, ports and profile, verifying the download,
  another computer, uninstalling. The client guides list the minimum version of each app (#149).
- `xraykeeper completion` no longer creates an empty workspace.

## 2.0.0

- OVPN is now XrayKeeper: the command `xraykeeper`, the settings `XRAYKEEPER_*`, the workspace
  `~/.xraykeeper`, the server folder `/opt/xraykeeper`, containers, metrics and Ansible variables (#170).
  There are no aliases for the old names.
- This version does not update a server of 1.x in place. `scripts/move-from-ovpn.py` moves the workspace
  (#171) and then each server (#172), with a break of about a minute per server, and can go back.
  Links, QR codes, users, keys, subscriptions and traffic counters stay the same. Grafana and Prometheus
  start with an empty history. See [the guide](docs/upgrades.md#move-from-ovpn-1x).
- A user who gets access back when the 30-day traffic window moves on keeps it after a restart of Xray
  or the server (#174).
- The name of a connection in an app starts with `xraykeeper-` in links made from now on.

## 1.24.0

- Removing or changing a user while a server is down is saved for all servers at once (#137). The
  output names the server that still waits, other users can be changed meanwhile, and the same command
  or `ovpn deploy <server>` finishes the rest. `deploy` no longer brings back a removed or disabled
  user, `doctor` warns while a change waits, and after `server restore` removed people lose access at
  once. Before, access stayed open on such a server, and the command could not be repeated.
- `ovpn server disable` and `ovpn server enable` take a server out of use and back (#137). Users removed
  meanwhile do not return, and the program never deletes users of such a server without asking.
- A user whose removal reached only a part of the servers under an older version is named by `doctor`
  and by the deploy that would add the user again (#137). Check `ovpn doctor` before the first deploy.
- A user over the traffic limit stays blocked after a restart of Xray or the server (#139). Servers
  get this with their next update or deploy.
- `server init` installs OVPN again on a server that the provider reinstalled, with the same users
  and keys, and says that its traffic counters are lost (#140). A server that only does not answer
  is never treated as empty. `deploy` to an empty server names `server init`, and a changed SSH host
  key is explained with the commands to check and trust the new one.
- New users and subscriptions cannot differ from an existing user only in letter case, which Xray
  ignores (#138). `config validate`, `deploy` and `doctor` find such users before Xray refuses the
  configuration, and removing one of them no longer disconnects the other. When Xray refuses a
  configuration, the command shows the reason.
- A new connection through a pool goes to another server when the first one does not answer (#125).
  Before, new connections failed for up to 7 seconds after a server was lost. Entry servers get this
  with their next deploy.
- New subscription links leave out `vless-xhttp-plain`, because apps on Xray released since July 2026
  refuse it (#143). O Tunnel still gets it with a setup code, `--plain-xhttp` lists it for other
  apps, and existing subscriptions stay as they are. `server profile enable`, `doctor` and the guides
  lead to the encrypted `vless-xhttp-vlessenc`.
- REALITY links accept only the fingerprints that work with the current Xray: `firefox`, `chrome`,
  `safari` and `random` (#136).
- The workspace (`~/.ovpn`) is open only to your account; the next command closes an existing one
  (#141). OVPN refuses a workspace that a later version changed in an incompatible way and names the
  version it needs. The security guide says what the workspace holds and what `OVPN_SECRET_KEY`
  protects.
- User changes no longer push out the backup from before an update (#142). One backup per day stays
  for a week, at most 21 archives in each place. `ovpn server backup list <server>` shows them with
  the reason of each. An update always rolls back to the backup it has just made.
- `ovpn server test` checks everything an installation needs: system, processor, memory, disk space,
  Docker, ports and clock (#145). It names the program that holds a port and says what to fix;
  `--json` prints the report. `ovpn server init` runs the same checks before it changes the server.
- `root` works on servers without the `sudo` program (#145).
- `ovpn server reality check <server>` checks the REALITY target from the server and from your
  computer, and `ovpn server reality suggest <server>` compares known sites and explains its choice
  (#148). Neither changes anything. `doctor` warns when the target stops working from the server.
- A session that drops while a configuration is copied leaves no unfinished file on the server.
- Update OVPN Desk together with the CLI: an older Desk does not know the new rules for user changes.

## 1.23.0

- Releases have ready-made programs for macOS, Linux and Windows again, with checksums and the
  licenses of the libraries inside (#122). They were missing since 1.13.2, because Xray contained
  libraries under the GPL; it no longer does.
- The page of a release shows a short version of the changelog.
- Servers can be installed and updated from Windows. The archive for the server had wrong paths and
  no permissions there, connections could not be opened with the SSH client of Windows, the host key
  of a new server could not be read, and the backup of the local database failed.
- A path to the known hosts file may contain spaces.
- `doctor` no longer warns about MPTCP because of the DNS service of Docker (#129).
- The quick start begins with a download; building from source moved to the upgrade guide.
- For maintainers: `make release-files` builds the same archives, and a workflow tries each one on
  its own system before a release. A library under the GPL stops the build.

## 1.22.0

- `ovpn update` shows which servers are behind this release, which image versions would change, which running versions have a known security problem and whether the host waits for a restart. It changes nothing. `--json` prints the report, `--offline` does not ask GitHub for the newest release.
- `ovpn update apply <server>` and `ovpn update apply --all` update servers one at a time, VPN servers first and pool entries last (#124). Each one is checked, backed up, updated and checked again; a failed check or Ctrl-C returns the server to the backup and stops the rest. A server behind an entry is restarted only while the pool has another available server. The command refuses servers with undeployed settings, and a server pinned to a newer Xray keeps it.
- Xray 26.12.22 replaces 26.7.28 (#123). Existing links, keys and users stay as they are. Xray no longer listens with MPTCP on the public port, which exposed servers to a bug in the Linux kernel (CVE-2026-98432). Generated Xray configurations use the flat outbound format, which old and new Xray versions accept. Xray no longer sets a default minimum client version for REALITY, but it refuses apps that do not send a post-quantum key: sing-box before 1.14.6 and builds based on Xray before 26.3.27. Where a server lets such apps in today, `update apply` stops until `--drop-old-clients` is given; `ovpn deploy` updates such a server without moving Xray. See [old client apps](docs/upgrades.md#old-client-apps).
- REALITY links and subscriptions carry `support-x25519mlkem768=true`, which Mihomo needs for the new Xray. Existing links keep working in other apps; Mihomo users need a new link or a refreshed subscription.
- New versions of HAProxy 3.2, nginx 1.30, Alpine 3.25, Prometheus, Alertmanager, Grafana 12.4, node-exporter, cAdvisor and Knife, of the Go libraries, and of the CI tools. Almost every image update fixes published vulnerabilities.
- `deploy` downloads new images before it stops anything, so a slow or failed download no longer interrupts users.
- `server restore` creates the log directory of Xray with the right owner. Before, Xray kept restarting after a restore of a server that records connections, until `doctor` or `deploy` ran.
- `doctor` has a check for known security problems in the running versions and for a pending host restart.
- For maintainers: `scripts/versions.py` compares every pin with upstream and rewrites it in all places, and a weekly workflow keeps one Issue with the result. The [update guide](docs/upgrades.md) has a short path for operators and one for maintainers.
- `doctor` also checks the web server of the self-SNI profile.
- [OVPN Desk](https://github.com/agentram/ovpn-desktop-manager) is public, and the site and the README link to it (#128).
- The workspace database is unchanged. Update OVPN Desk together with the CLI: after a server moved to the new Xray, a user change made with an older Desk or CLI saves the configuration of a pool entry in the old format, and Xray does not start with it after the next restart. Older versions also publish subscriptions without the option for Mihomo.

## 1.21.1

- The project site is new (#119) and written for people who run servers. The home page shows how OVPN is built, what `server init` and `deploy` do step by step, the main commands, subscriptions with one link for all servers, the VPN apps of other projects that work with it, how to switch on another connection profile when a provider blocks the default one, failover with measured times, access, operation, known limits and a quick start. The first screen compares a connection without a VPN and with OVPN: the phone, the server and the websites stand still, and only the line between them changes. With reduced motion the page is still, and nothing shifts while it loads.
- Separate pages for the demo, documentation, support and donations. Donation addresses, QR files and public URLs are unchanged, and old `doc.html?doc=` links keep working.
- A demo page lets visitors try OVPN Desk 0.14.5 with sample data, a sample terminal that also adds, installs and deploys servers, and O Tunnel on an iPhone and an Android phone. Nothing in the demos is real: made-up names, `203.0.113.x` addresses, `example.com` and one fixed QR code marked "DEMO · NO ACCESS". The pages may not connect anywhere, and a test fails on any outside request.
- The site is available in English, Russian and Simplified Chinese (`/ru/` and `/zh/`). `make site-translate` writes these pages from the English ones and `scripts/site/*.json`; a test fails when a text is missing or a page is out of date. The guides stay in English, except the client guide, which also exists in Russian.
- The README is shorter and follows one path from a clean server to a connected client (#120). `docs/README.md` is an index of the guides, `docs/troubleshooting.md` is new, and reference text moved from the README to the guides without duplicates. The order of steps for an entry server, the swap size and the rules of the Telegram bot are corrected, and the store addresses in the client guides are links.
- Links to OVPN Desk, O Tunnel for Android and O Tunnel for iOS each sit behind a switch of their own in `docs/assets/site-config.js`, so nothing points at a private repository. A download button appears only when a file is listed there.
- The documentation viewer renders nested lists, multi-line list items, addresses in angle brackets and `|` inside a table cell. Links between guides stay on the site. Tables drawn with box characters keep straight borders, and wide tables scroll on a phone.
- The site stays static: no build step, no trackers and no outside requests, with self-hosted fonts and scripts under a strict Content Security Policy. It works from 360 px, with a keyboard and, except for the documentation viewer and the demos, without scripts.
- `make site-serve` shows the site locally the way GitHub Pages serves it. `make site-test` checks links, layout, languages, keyboard use, accessibility, motion, page weight, donation details and the demos, that commands, ports and times on the pages match the code, that typed code is never run, and that the pages name no version that goes out of date. The new Site workflow runs the checks in Chromium and WebKit.
- The commands, the agent and the workspace database are unchanged.

## 1.21.0

- Client profiles show the flag of the server's country (#117). The next deploy of a server whose country is unknown, also of an existing one, and every `server init` detect the country: the server asks a public service which country its own address belongs to (Cloudflare, then ipinfo.io and country.is), so the request carries no workspace data. Names of published profiles and new links then start with the flag, for example `🇩🇪 example-node · REALITY`; clients such as Happ use it as the server icon. A failed lookup never fails the deploy.
- `ovpn server set-country <server> <auto|code|none>` detects the country now, sets an ISO 3166 code or removes the flag; `ovpn server add --country` sets it from the start. A manual choice is kept and turns the lookup off; to never look it up, run `set-country <server> none` before the next deploy. No deploy is needed: `ovpn subscription sync` updates published profiles, and existing links and device activations stay valid. A custom profile name that already starts with a flag is not changed.
- Commands open fewer SSH sessions (#116). Files are uploaded and installed in one session that checks their SHA-256 checksum first and removes the upload when it ends, so `scp` is no longer used. A user change, a policy sync, `stats` and `user top` send their agent calls in one session, in the same order as before and stopping at the first failure; policy sync then falls back to the previous retries. `doctor` runs its read-only checks up to four at a time over the shared connection and prints them in the same order. Changes to a server still run one at a time.
- A plain `deploy` of an HA entry keeps a detached backend routed, with its pool service user, until the live entry is verified without it (#115). When it cannot be verified, the deploy prints a warning that names `ovpn server ha-apply`.
- `server init` stops before it installs the runtime when saved subscriptions cannot be copied to a host that has none (#115), because clients would lose their subscriptions once the domain points at it. `--allow-empty-delivery` installs anyway.
- The local workspace database gets two country columns on the first start. Earlier versions keep working with the upgraded workspace.

## 1.20.2

- The tests compile on Windows again (#113). One dry-run test used a Unix-only call and now builds on Unix only; CI vets the code for Windows on every pull request. The released commands do not change.

## 1.20.1

- `--dry-run` writes nothing under the data directory (#110). `deploy --dry-run` no longer creates `secrets/agent-token` when the workspace has none; it previews with a token that is not kept. A proxy dry run uses the cached geodata files when they are present and otherwise downloads them into a temporary directory that is removed when the command ends.
- A dry run reads a snapshot of the workspace database: it copies the database and its write-ahead log without opening them, so no SQLite file appears or changes next to the workspace, also while Desk holds it open. The copy is kept only when its content matches the workspace before and after copying; a workspace that keeps changing during ten attempts stops the dry run with an error to retry it. On an older schema it upgrades the snapshot, not the workspace, and it no longer creates a missing workspace: it stops with an error that names the data directory. The snapshot is removed when the command ends, also when it fails or is interrupted.
- `server add --dry-run --trust-fingerprint` stops before it pins the host key instead of writing `known_hosts`, and `user plan --dry-run` reads the snapshot.
- `user add --dry-run` and the users a deploy would add or update on a server are validated as the real change validates them, so a preview no longer accepts a change the command would refuse.
- Tests run with a temporary `HOME` and without `OVPN_SECRET_KEY` and `OVPN_AGENT_TOKEN`, so they never read the operator's own key.
- The local workspace database is unchanged.

## 1.20.0

- A command shares one SSH connection per server for all its steps, through OpenSSH connection multiplexing (#108). The control socket lives in a private temporary directory, the first connection verifies the host key with the server's usual policy, and the command stops the connection and removes the directory when it ends; an orphaned connection exits after 60 idle seconds, and a connection that stops answering is dropped after 30 seconds instead of hanging the command. `ovpn server check` still opens its own connection, so it proves that SSH access works. A user change on a link where a connection takes seconds now pays for one connection instead of one per step. Set `OVPN_SSH_MULTIPLEX=off` to connect once per call as before.
- Desk operations share the connection across the lock, backup, change and verification of a job. Each job opens its own connection and stops it when it ends, so a long-running Desk worker keeps no connection between jobs.
- The runtime config is installed in one SSH session: it is sent on the input of the command that installs it, instead of an `scp` followed by an `ssh`. The server installs it only when its SHA-256 checksum matches, sets its owner and mode before it replaces `config.json`, and removes the partial file otherwise, also when a dropped session stops the remote shell, so a dropped link cannot leave a truncated config.
- `--verbose` and `--debug` print one `progress:` line per step to stderr: lock, remote and local backup, runtime change, config install, user and quota policy sync, deploy, verification and subscription refresh, with the duration and each retry.
- Operation jobs on the machine interface carry the same events as `progress` (server, step, state, attempt, time, duration and a message with addresses and host names removed), and `engine.hello` lists the `operations.progress` capability. A job keeps its latest 64 events; `operations.list` includes them for the 5 most recent jobs.
- The local workspace database is unchanged.

## 1.19.2

- `--dry-run` no longer changes local state. `ovpn user rm --dry-run` removed the user from the workspace and only previewed the server change, so the user stayed on the server while the workspace no longer knew it (#107). `user add`, `rm`, `enable`, `disable`, `expiry-set`, `expiry-clear`, `quota-set` and `quota-reset` now print what they would change on each server and change nothing, locally or remotely.
- `user reconcile --apply --dry-run` prints the plan and applies nothing. `deploy --dry-run` renders users shared with other servers without saving them to the target server. `server backup --dry-run` no longer writes a local archive or records a remote backup that was never made.
- Under `--dry-run` the CLI opens the workspace read-only. A command that changes local state and has no preview, such as `server profile enable` or `server set-xray-version`, stops with an error that says so and leaves the workspace database unchanged; run it without `--dry-run` to apply it. As before, a dry run still creates or upgrades the workspace schema.
- The local workspace database is unchanged.

## 1.19.1

- `ovpn user subscription create` and the Desk create-and-share panel create the user again. The server steps received the QR display options meant for the result and refused them, so the operation ended with `APPLY_UNVERIFIED` and no user was created: every create since 1.18.5, and a CLI create with `--qr` or `--qr-file` since 1.14.1 (#105). The server steps now receive only the values `user add` defines.
- `ovpn user subscription create`, `issue` and `user link` in a terminal print the QR code again; only Desk hides it, as it shows its own image.
- A create job that failed with this error stays failed in the operation history; create the user again instead of resuming it.

## 1.19.0

- `ovpn stats` shows usage per transport profile for the current UTC day below the per-user totals: bytes today and since the counters were enabled, accepted and blocked connections, and distinct active users. `--json` prints the users and the profile report. Desk telemetry carries the same report per server as `profileUsage`. The report holds aggregates only: no client addresses, destinations or user identifiers.
- Deployed Xray configs enable inbound traffic counters (`statsInboundUplink`, `statsInboundDownlink`), and the agent collects them next to the user counters. Connections and active users come from the access log; with connection diagnostics `off` they are reported as unavailable and bytes still work. They are kept for 7 days, whatever the diagnostics mode. Blocked connections are those Xray rejects or routes to the blocking outbound.
- The agent database on the server gains four tables for these aggregates, created at agent start. Per-user stats, quotas and stored counters are unchanged. A server keeps reporting per-user stats as before until it is deployed with this version; until then `ovpn stats` and Desk report the profile usage as unavailable.
- `server set-host` on the server that delivers subscriptions first saves the device activations recorded on the old address, so activations made since the last subscription sync are no longer lost and their setup codes cannot be claimed again. If the old address is unreachable, the command stops; `--old-host-gone` switches anyway and says that those activations are lost. The preview says which of the two happens.
- `server ha-apply` keeps an entry's routes to its old backends until the operation has verified the entry. Earlier versions shrank the routes right after the entry deploy, so when verification failed, a detached backend that the entry could still use was no longer protected: its next deploy dropped the pool service user, and a retried `ha-apply` no longer drained it.
- CI runs only the fast checks on pull requests and nothing again after merge. The Docker matrix (file permissions, client core compatibility, HA failover) runs in the new release-candidate workflow, started by the `release-candidate` label or by hand; a release reuses a successful run of this repository for the same tree or runs it before publishing. Uploaded artifacts hold coverage and counters only, and a check fails the build when an artifact or release archive contains runner paths, host names or addresses.
- The local workspace database is unchanged.

## 1.18.5

- Desk shows an issued setup code or subscription link without a terminal QR code in the text. `user subscription create` and `user subscription issue` now run with `--qr=false` from Desk, as `user link` already did, so the result holds only the short summary next to the QR image.
- `user subscription create` and `user subscription issue` with `--qr=false` no longer print the "Scan the QR code" hint.

## 1.18.4

- A detached or disabled HA backend keeps the pool service user until its entry server is deployed without it. Earlier versions dropped the user at the backend's next deploy, so an entry that still listed the backend sent it connections that failed authentication. The workspace records which backends each entry's last deploy routes to; on upgrade, every link of a deployed entry counts as routed until the entry is deployed again.
- `server ha-apply` applies removals in a safe order: attached backends, then the entry, then the removed backends, which then drop the service user. An entry with no backends left can be applied: its pool is empty and traffic for the pool is dropped, not sent from the entry. A plain deploy of such an entry is still refused, and an entry that was never deployed still needs a backend.
- `server backend attach` checks the whole pool before it saves anything, so a refused attach no longer assigns service UUIDs. Attaching a backend again keeps the link priority unless `--priority` is given.
- `server backend detach` names the next step, `ovpn server ha-apply <entry>`. A backend that an entry still routes to keeps its REALITY Vision profile until `ha-apply` has run.
- An entry deploy counts its new backends as routed before it goes live, so a deploy that fails halfway does not let them drop the service user.
- Upgrade: run `ovpn server ha-apply <entry>` once for each HA entry after upgrading, before deploying a detached backend. Upgrade Desk together with Core: an earlier version deploys entries without recording their routes and drops the service user at once.

## 1.18.3

- The operations journal no longer stores credentials passed with an operation request: the `--token` of `server monitor telegram-setup` and the `--reality-private-key` of `server add` stay in memory for the job and are never written. Plan snapshots in the journal keep fingerprints instead of the servers' REALITY private keys and VLESS decryption keys; recovery compares the fingerprints, so a changed key still stops it. User records in snapshots stay whole, because recovery restores them. Cleanup leaves the snapshot of a job that can still be resumed until that job is saved again, so Desk with Core 1.18.2 can still resume a user change it recorded. A user change started by this version and interrupted can be resumed only by this version or later. A plan with such a value starts only in the process that created it, and a failed job with one cannot be resumed; review it again instead. Opening the journal removes such values and server keys stored by earlier versions and overwrites the freed space. User UUIDs and emails stay, because recovering a user change replays them.
- `server.delivery` is marked destructive in the Desk catalog, and a plan with `--disable` asks for a destructive confirmation: it removes subscription files from the server at once, so subscription links and unused setup codes stop working.
- `server monitor status` and `server monitor down` pass `--profile monitoring` to Docker Compose. All monitoring services are profile-gated, so some Compose versions reported "no such service" or left the services running.

## 1.18.2

- Desk reads a server's agent status over one SSH connection instead of two or three, and waits up to 12 seconds instead of 8. A healthy server behind a slow connection is no longer shown as "Agent status unavailable" without traffic data.
- Update `golang.org/x/net` to 0.64.0 for GO-2026-7051 (excessive CPU in IDNA processing), and `golang.org/x/crypto` to 0.60.0, which it requires.
- Require Go 1.27.5 for GO-2026-7052 (excessive CPU in the HTTP/2 client and ReverseProxy).

## 1.18.1

- `make build` builds the CLI for this workstation with the Linux runtime assets embedded. README and the project site describe this build instead of linking to prebuilt archives.
- Releases before 1.18.1 and their prebuilt archives are no longer published. Their changes stay listed below.
- New source releases are marked as the latest release.

## 1.18.0

- Managed subscriptions report the user's access status. Answers on `/sub/` and `/device/` send `Subscription-Userinfo` with the expiry date and, for a traffic quota, the quota and rolling 30-day usage. With quotas on several servers it describes the published server with the least remaining traffic. Unknown parts are omitted.
- An empty managed list explains itself with `OVPN-Subscription-Reason: expired` or `quota` when the user's access ended or the traffic quota is exhausted. The answer stays `204` with `OVPN-Subscription-State: empty`, so released clients handle it as before.
- A server that blocks the user by quota is withdrawn from the user's managed subscription until the rolling window frees traffic, like a server where the user is expired or disabled. Earlier versions kept listing it although it refused the user.
- Bundles gain an optional `status` block. Expiry, quota and state changes, and usage reaching 80 % or 100 %, are published at the next sync; other usage changes together at most every 30 minutes. The first sync after the upgrade copies the bundles to the delivery server once. Subscription links, codes and profiles do not change.
- Deploy the delivery server with this version to send the status. Upgrade Desk and the CLI together when both sync one workspace: an earlier publisher removes the status and lists quota-blocked servers again.

## 1.17.0

- The Desk server inventory reports, per server, whether it has a domain name (without returning it), whether it delivers subscriptions, whether it is off, pending or published in managed subscriptions, the last deploy time and whether saved settings wait for a deploy (`never`, `unknown`, `current` or `pending`). Desk can then offer only the actions a server supports and show changes that are not applied yet.
- A successful deploy records a fingerprint of the settings it starts from: address, domain, Xray version, REALITY target, SNI and client version, connection methods, proxy preset, subscription delivery, and for HA the backends' addresses and REALITY client settings on the entry server and the entry servers and service identity on a backend. `current` means these saved settings were applied by the last deploy; it does not compare the running configuration with this Core build. User changes and subscription publication need no deploy and are not part of it.
- The deploy state reads `unknown` after a deploy by an earlier version, after `server restore` and after `server cleanup`, until the next deploy records it again.
- The local database gains a `deployed_settings` column on `servers`, added automatically. Older CLI versions ignore it. Read-only access to a workspace that an older version created reports the new state as `unknown` or off instead of failing.

## 1.16.2

- Desk automatic checks keep a result that is still within its 15-minute interval after the worker restarts or the window is paused, as long as the route has not changed. The next check runs one interval after that measurement, so reopening Desk no longer re-probes every route one by one.
- A failed automatic check is repeated once after 30 seconds before it is reported. Until then the route keeps its previous fresh result or stays pending, so one lost probe no longer looks like an outage for 15 minutes.

## 1.16.1

- `server remove` and `server cleanup` refuse the server that delivers subscriptions before any backup is taken, including with `--dry-run`, and show its delivery URL in the plan. Desk receives the code `DELIVERY_HOST_ACTIVE`. Run `ovpn server delivery <server> --disable` first (add `--offline` if the server is gone) so device activations are saved and issued links stop pointing at it.
- `server restore` keeps the server's last verified profiles in managed subscriptions instead of withdrawing them until the next deploy, which emptied subscriptions served by a single server. Users without an identity in the restored runtime, and users disabled, expired or quota-blocked locally, are still withdrawn. `server cleanup` withdraws the server as before.
- Add scenario tests for managed subscriptions: profile sets and order per server, several servers, profile, address and domain changes, removal, unreachable nodes, labels and an HA entry server.

## 1.16.0

- `vless-xhttp-vlessenc` (XHTTP with VLESS Encryption) is a supported fallback instead of an experimental profile.
- Subscriptions and exported links list profiles in client order: REALITY, self-SNI TLS, encrypted XHTTP, then plain XHTTP as the last fallback, regardless of the server primary profile. Server configs and stored profile lists keep their order, so a deploy does not change the Xray config.
- Subscription entries without a `profile-labels.json` override are named `REALITY`, `TLS`, `Encrypted XHTTP` and `Plain XHTTP` instead of profile IDs. Endpoints and subscription URLs do not change, and O Tunnel keeps the selected profile. Clients that remember the selection by name may fall back to the first entry; to keep the old names, set each profile name to its profile ID in `profile-labels.json`.
- `ovpn server profile enable <server> vless-xhttp-plain` prints a short note that the profile adds no transport encryption.

## 1.15.1

- Warn when a server change affects subscription delivery hosted on the server, naming the delivery URL. `server set-host --move-domain` warns in the preview and in the result; `server profile disable` and `server profile switch` warn in the result. A move to a new domain changes the URL of issued subscriptions after the next deploy. Removing the self-SNI profile or moving the domain to an IP address makes the next deploy fail until the profile and domain are restored or delivery is disabled.
- Rendering a bundle with subscription delivery for a server without the self-SNI origin now fails instead of leaving delivery out.

## 1.15.0

- `doctor` checks node-hosted subscription delivery when it is enabled for the server: on the server it requests `/health` and an unknown `/sub/` path over HTTPS through the web origin and reports FAIL with a redeploy hint when delivery does not answer, for example after the web container restarted on its own. The check is not run when delivery is disabled.

## 1.14.3

- Make the probe body-timeout test deterministic: the test server keeps the body open until the test ends.

## 1.14.2

- `--dry-run deploy` no longer records a deploy revision or updates the last deploy time; it prints `dry-run complete; no deploy revision recorded`.
- Make the probe body-timeout and operation-retry tests reliable on loaded runners.

## 1.14.1

- Print a terminal QR code and a short usage hint with codes and links from `user subscription issue|create`. `--qr=false` prints text only; `--qr-file` saves a PNG. Copying a highlighted `https://` part of a setup code drops its `OT1:` prefix, which O Tunnel rejects.

## 1.14.0

- Add `server set-host` to move a server to a new address after verifying the reviewed SSH host key. Keys, profiles, domain, users and client links stay unchanged; a domain equal to the old address moves only with `--move-domain`, and `--ssh-port` sets a different SSH port. Desk checks for an empty host before `server init` after a move.
- Add `server remove` to remove a server from local state without contacting it, with a preview of affected users, subscriptions and HA attachments and a local backup first. Removing the only backend of an HA proxy needs `--detach-ha`.
- Deprecate `server cleanup --remove-local` in favour of `server remove`.
- Keep SQLite foreign keys enabled on every connection and remove dependent rows of a deleted server explicitly.
- Add `server delivery` to serve managed subscriptions from a server's own HTTPS origin. The deploy adds a delivery service behind the self-SNI web origin; changed bundles and new setup codes are copied to the server over SSH, app activations are copied back on each sync, and `user subscription issue|create` default `--base-url` to that server's domain. Servers without delivery render the same runtime files as 1.13.4; a deploy with an earlier release removes the delivery service.

## 1.13.4

- Add an upgrade regression test: state created by 1.11.2 must render the same Xray server config (except the intended `statsUserOnline` policy), for previews and for deploys of an already deployed server, and the same client links for the XHTTP, self-SNI TLS and VLESS Encryption profiles.
- Record the Core version, source commit, uncommitted-changes flag and connection diagnostics mode in each deploy revision, and warn when a deploy disables the Xray access log. Builds without VCS information, such as builds from a source archive, record `commit=unknown`.
- Cover `vless-xhttp-plain` and `vless-xhttp-vlessenc` links in the Docker client compatibility test, including refusal of a disabled user.
- Update `github.com/pion/dtls/v3` to 3.1.14 to resolve four HIGH advisories reported by the dependency scan.

## 1.13.3

- Keep sanitized output from failed server diagnostics and VPN connection checks available in the current Desk session.
- Expose configured connection methods as structured Desk results and report unavailable deployment runtime assets.
- Include the resolved Xray image in deployment plans for Desk review.

## 1.13.2

- Release OVPN Core source under Apache License 2.0. This release contains source archives. Earlier releases retain their existing terms.

## 1.13.1

- Update GitHub issue and pull request templates to record ownership, review decisions, and release evidence.

## 1.13.0

Move the desktop, Android and iOS application source and build pipelines into separate repositories. Keep the CLI, server components and client-compatible VPN access APIs here. Replace deployment-specific test fixture values with synthetic data.

### Added
- Manage VPN subscriptions through Desk and CLI, publish verified public routes, and report profile revisions. Allow workspace-local names for nodes and transport profiles.
- Add proxy/backend topology, direct-routing presets, agent-collected HAProxy health and backend-first HA application with verified backups and dependency failure blocking. Include entry-server setup and actual HAProxy Docker failover/recovery acceptance in CI.
- Add user creation, enable/disable, expiry and rolling quota changes, explicit QR/link delivery, and one-time setup codes that verify trusted HTTPS delivery and the published profile snapshot before issue.
- Expose the CLI command catalog through additive machine protocol 1 methods. Review affected servers and input values before writes; deletion, restore and cleanup require a separate typed confirmation.
- Coordinate CLI and Desk mutations with an encrypted operation journal, snapshot checks, idempotency keys, process ownership and local/remote writer locks. Reconcile interrupted user changes and retain separate outcomes for each server.
- Add a server setup wizard with fingerprint review, pinned SSH trust, SSH/sudo checks and installation, plus deployment, restart, profile/backend, log, debug, backup and recovery actions.
- Refresh service/traffic data every 30 seconds and current Xray presence every 10 seconds while Desk is open. Show unknown readings explicitly and keep per-server rolling quotas separate.
- Check every eligible user/profile every 15 minutes after consent, with immediate refresh for changed access, four shared traffic slots, one slot per server, native TLS/REALITY probes and pinned Checker for compatible XHTTP. Keep Knife in advanced diagnostics and mask probe activity from current-user presence.

### Security
- Update the WebSocket dependency to address GO-2026-6278.

### Fixed
- Restore from a staged archive even if the runtime was lost. Snapshot existing state privately and prune only after recovery starts the services successfully.
- Reject disabled nodes in HA plans and let the server wizard save corrected SSH settings only after validating them.
- Index the encrypted operation journal, expire unused plans, bound completed history, and show Cancel only to the job's owner.
- Verify delivery before creating subscription users and keep interrupted operations resumable.

### Changed
- Retire Google and email sign-in for subscription delivery. Existing anonymous device receipts continue to work.
- Keep setup codes valid for 30 minutes by default and allow a longer one-time code lifetime of up to 72 hours.
- Fix SQLite file URIs for Windows workspaces and observation history, including spaces and non-ASCII paths. Keep the version command independent of local state and check native workspace access in the packaging matrix.
- Replace overflowing action button grids with compact primary actions and a searchable grouped catalog. Translate diagnostic task states and keep task completion separate from connection success.
- Preserve usage for disabled users, keep missing quota data unknown, and verify suspended access without requiring an active quota policy. Mark incomplete user distribution as partial and checkpoint local repair per target.
- Require Go 1.27.4 for the standard-library HTTP security fix and use GTK4/WebKitGTK 6 dependencies for native Linux builds.
- Create private, consistent SQLite backup snapshots while monitoring continues; validate remote archives and checksums before reporting backup success.
- Bundle matching Linux agent binaries into development Desk workers so deployment does not require Go source on the operator's computer.
- Extend regression coverage with real-worker Desk journeys, telemetry/queue edges, independent-process locking and crash-after-write recovery. Native three-platform acceptance and the five-person usability pilot remain release gates.

## 1.12.0

### Added
- Gate merges on CLI, Desk and Android release journeys selected by the changed code, with disposable workspaces and real pinned Checker/Knife probes.
- Add O Tunnel for Android with one-time setup codes, camera and saved QR import, and English, Russian and Simplified Chinese. Switch TCP/TLS or TCP/REALITY profiles from the home screen and preview a local connection report before sharing.
- Open the configured OVPN workspace on Desktop startup and select eligible users per server for manual checks, schedules and Knife diagnostics. Remove simulated inventory and actions from the application.
- Add opt-in native/Checker schedules, persisted observation history and incidents, pinned Checker/Knife installation and finite Knife diagnostics in Desktop and `observe` CLI. Reserve daily check attempts, reject duplicate schedules, separate observer errors from traffic failures, and expire evidence after source/configuration changes.
- Preview create/enable/disable user intent through a shared, read-only planner in Desktop and `user plan`. Show current/proposed policy for every enabled node and reject a changed local snapshot with `--expect-digest`; live execution still requires the operation journal and locking milestone.
- Expose paged desktop user-policy inventory without client credentials, add clearer green/red/amber status styling and expand the application plan with monitoring, Checker/Knife integration and change/recovery workflow previews. Live server/user writes remain planned.
- Add the first OVPN Desk development build: English/Russian React UI, a Wails host with a verified bundled worker, read-only inventory and explicit native HTTPS checks. Add protocol 1 via `ovpn machine --stdio --protocol 1`; server write workflows and public desktop installers remain future work.
- Document the OVPN Desk architecture and visual direction, with an interactive desktop prototype using sample data. This is a design proposal, not a native desktop release.
- Export per-user multi-server subscriptions and publish stable URLs with token rotation, revocation and per-profile expiry filtering. An optional read-only delivery service consumes prepared bundles without the control database or SSH keys, and requires TLS outside loopback.
- Export private, profile-aware Xray JSON files for Xray Checker with `user export --format xray-checker`.
- Check HTTPS traffic over TCP/REALITY or TCP/TLS from the operator machine with `user probe`, using the pinned Xray client core and credential-free JSON results. Probes enforce TLS verification, time and response-size limits, and the expected HTTP status without redirects or a direct fallback.

### Fixed
- Preserve Vision flow when adding users at runtime to the VLESS Encryption/XHTTP inbound. Show an explicit compatibility result when Knife rejects unencrypted VLESS for a public IP.
- Distinguish agent-default, explicit and disabled quotas in desktop user inventory instead of presenting inherited defaults as unlimited.
- Wait for the verified HTTPS fixture and server listener in client compatibility tests instead of relying on a fixed startup delay.
- Complete the project site's first-server example with user creation and remove the redundant deploy after `server init`.
- Put release downloads and the first-connection workflow near the start of the README and project site, with SSH prerequisites and client verification steps.

### Security
- Update `golang.org/x/net` to `0.62.0` for GO-2026-6860 and GO-2026-6866.
- Update `github.com/andybalholm/brotli` to `1.2.7` and `github.com/klauspost/compress` to `1.20.2` for GO-2026-6888 and GO-2026-6865.

## 1.11.2

### Fixed
- Preserve service-specific certificate, runtime and snapshot ownership during `server init` instead of recursively reassigning the deployment directories (#49).
- Explain how to restore self-SNI certificate permissions after an earlier init reset them.
- Add a Linux Docker regression for repeated bootstrap and certificate access by the unprivileged Xray runtime on VPN and proxy servers.

### Security
- Require Go `1.27.3` for the `crypto/x509` certificate distrust fix (GO-2026-6809).

## 1.11.1

### Added
- Persist a per-server REALITY minimum client version, configurable before init or through `server set-reality-min-client-version`; retain the upstream default unless explicitly changed.
- Test REALITY and TCP/TLS self-SNI HTTPS traffic with Xray, sing-box and Mihomo cores in an isolated Docker network.

### Fixed
- Preserve the selected REALITY client policy across redeploys and user changes; new servers inherit it from the first enabled server of the same role unless overridden.
- Keep expired users out of deployed configs even when no quota blocks exist.
- Generate valid IPv6 VLESS endpoints and escape profile labels correctly.

### Security
- Run the gosec high/high gate through golangci-lint for Go 1.27 export-format support.
- Update Go to `1.27.2` and `golang.org/x/net` to `0.60.0` for the HTTP/2 security fixes.

## 1.11.0

### Added
- Support `vless-tcp-tls-selfsni-web` on proxy servers, including TLS certificates and the internal HTTPS fallback site (#45).

### Fixed
- Require REALITY on proxy VPN backends and reject profile changes that would disable their relay listener.
- Preserve the Vision flow when re-enabling self-SNI users through the runtime API or quota recovery.
- Clarify proxy certificate preparation, source-build requirements and HTTPS verification.

## 1.10.0

### Fixed
- Local config validation uses the CLI user's UID/GID to read owner-only geodata without changing file permissions (#44).
- Geodata permission errors now point to filesystem access instead of disabling the security profile.

### Security
- Validation configs use private temporary directories and `0600` permissions, with automatic cleanup.
- Updated Go to `1.27.1`, dependencies, pinned Actions, security tools and runtime images; consolidated Dependabot #39, #41 and #43.
- Aligned the Xray Go module with runtime `26.7.28`, including its TLS pinning fix; retained patched gRPC `1.83.2`.

## 1.9.0

### Added
- Added experimental `vless-xhttp-vlessenc`: XHTTP on `13180/tcp` with Xray VLESS Encryption (`mlkem768x25519plus.native`), cluster-shared encrypted key material, and profile-specific client links.

### Docs
- Documented the required Ansible firewall change, client compatibility boundary, rollout commands, and handling of VLESS Encryption client/server values.

## 1.8.0

### Security
- Updated the CI Ansible pin to `ansible-core 2.20.7`, which includes the fix for the `ansible-galaxy` argument-injection advisory.
- Removed the ambiguous `xhttp` profile alias; use `vless-xhttp-plain` explicitly.

### Added
- Added opt-in `vless-tcp-tls-selfsni-web` transport profile: VLESS over TCP/TLS on `443/tcp` with Xray fallback to an internal static `ovpn-web` service for ordinary HTTPS responses.
- Added optional Ansible self-SNI prerequisites in a separate `camouflage.yml` task file for certificate issuance, renewal hook, fallback site directory, and conditional `80/tcp` firewall access.
- Added profile-aware validation and link generation for self-SNI, including a clear `443/tcp` conflict with the TCP/REALITY profile.
- Added `--fingerprint` and `--spider-x` overrides to `user link` and `user qr`, plus `--fingerprint` / `--fingerprints` export variants for operators who need explicit client-link hardening.
- Added `--legacy-reality` and `--no-spider-x` link-generation options for compatibility checks with older REALITY client profiles.
- Added a doctor warning when `reality_server_name` differs from the `reality_target` host, because target/SNI changes require deliberate server config updates, deploy, and fresh REALITY links.

### Changed
- Refreshed Go dependencies, including Prometheus client, `golang.org/x/crypto`, gRPC, sqlite, and table rendering libraries.
- Updated pinned GitHub Actions versions for checkout, Go setup, Python setup, cache metadata, and golangci-lint.
- New generated REALITY/TLS client links now default to `fp=firefox` instead of `fp=chrome` and include a stable per-user REALITY `spx` path. Existing imported user profiles keep working until users import a newly generated link.
- Made `vless-reality-tcp-vision` the default REALITY profile and removed the unused `vless-reality-xhttp` and `vless-ws-tls-web` profiles from the supported/deployable profile set. Old local records are normalized without rendering those profiles again.
- Updated the repository Xray default to `26.7.28`; REALITY target/SNI changes remain explicit per-server operations.
- Minimal security routing blocks IPv6-literal destinations again (`::/0 -> block`) so IPv4-only VPS hosts do not accept unroutable client-preferred IPv6 targets and then stall traffic.

### Docs
- Documented the self-SNI rollout path, certificate prerequisites, fallback-site behavior, and when users need new links.

## 1.7.4

### Security
- Bumped the GitHub Actions toolchain and Go dependencies from the superseded dependency PRs.
- Bumped the Go toolchain requirement from `1.26.4` to `1.26.5` to clear the reachable `crypto/tls` finding reported by `govulncheck`.

### Fixed
- The Ansible security role now persists `nf_conntrack` module loading through `/etc/modules-load.d/98-ovpn-conntrack.conf`, so conntrack sysctl limits are applied reliably after reboot.
- Quota reset and automatic quota unblock now treat "runtime user already exists" from Xray as an idempotent success. This lets operators reset or re-enable a user when the remote runtime already contains the user but local quota state still marks them as blocked.

## 1.7.3

### Fixed
- `ovpn server monitor telegram-setup` now force-recreates the `ovpn-telegram-bot` container immediately after uploading the new token file, so the bot always starts with the correct token. Previously the deploy step could start the bot with the old on-disk token before the new token was written, and the subsequent `monitor up` call did not force-recreate the already-running container.

### Docs
- Expanded `docs/monitoring.md` Telegram setup section with step-by-step BotFather bot creation instructions and a `@RawDataBot` tip for finding your numeric Telegram user ID (`owner-user-id`).

## 1.7.2

### Security
- Bumped `golang.org/x/net` from `0.54.0` to `0.55.0` to clear six HIGH advisories flagged by the Trivy filesystem scan (`CVE-2026-25680`, `CVE-2026-25681`, `CVE-2026-27136`, `CVE-2026-39821`, `CVE-2026-42502`, `CVE-2026-42506`). These were not reachable per `govulncheck`, but the dependency-scan gate flags them regardless.

### Changed
- Ansible now defaults the managed swapfile to `2GiB` and applies the swap baseline before package-heavy bootstrap and host-maintenance tasks, so low-memory hosts can grow swap before apt/appstream work runs.

## 1.7.1

### Changed
- Monitoring now samples host/container metrics every `60s`, enables Prometheus WAL compression, reduces cAdvisor housekeeping overhead, disables Grafana background reporting/update checks, and makes memory/collector warning alerts less noisy while keeping resolved notifications.
- Prometheus now also has a `512MB` TSDB size cap, host memory gets a fast `64MiB` critical guard, runtime operation warnings require repeated failures, cAdvisor OOM events are alerted explicitly, and the conntrack textfile timer is aligned with the `60s` scrape interval.
- CI tool pins were refreshed for `golangci-lint`, `gosec`, `govulncheck`, and Trivy.

## 1.7.0

### Added
- Added transport profile metadata and server policy fields so operators can keep the deprecated compatibility `vless-reality-tcp-vision` profile while enabling opt-in fallback profiles.
- Added `server profile list`, `server profile enable`, `server profile disable`, and `server profile switch` for controlled profile rollout with primary-profile guard rails.
- Added profile-aware `user link --profile`, `user qr`, and `user export --all-profiles` commands for per-user fallback links and QR codes.
- Added profile-aware validation errors so link and QR commands explain how to enable/deploy a disabled profile instead of printing broken credentials.
- Added optional Xray inbounds for `vless-reality-xhttp` and `vless-xhttp-plain`; deploy exposes their ports only when those profiles are enabled.
- Added a `vless-xhttp-plain` fallback profile for networks where REALITY profiles fail or stall before traffic flows reliably.
- Added host conntrack metrics through node-exporter's textfile collector, with missing/high/critical conntrack alerts in the bundled Prometheus rules.
- Added `docs/transports.md` with practical rollout notes, client compatibility warnings, and diagnostics workflow.

### Changed
- Existing servers keep the original TCP/REALITY/vision profile for compatibility, while operators can opt into plain XHTTP after testing and accepting its lack of transport security.
- Human-readable CLI list outputs for stats, top users, proxy backends, and per-user diagnostics now use the same bordered table style as `server list`.
- Ansible host maintenance tunes conntrack for VPN/NAT workloads and opens the XHTTP fallback port in the example inventory defaults.

### Fixed
- Host maintenance preserves the hardened Xray config ownership/mode instead of loosening it while locking down runtime files.

### Upgrade notes
- To add a fallback profile such as `vless-xhttp-plain`, update the local `ovpn` binary first, make sure the host firewall allows the profile port, deploy the updated runtime, then generate new profile-specific links. Existing links keep using their original profile; users need new QR codes/links only for the newly added profile.

  Example for two VPN servers and three users:

  ```bash
  # 1. Update ovpn locally or download from releases, then verify the version.
  # From source:
  go build -o ./ovpn ./cmd/ovpn
  ./ovpn version

  # 2. Apply host maintenance so UFW/conntrack/node-exporter textfile metrics match the new runtime.
  # Make sure production inventory allows 13179/tcp, for example:
  # ovpn_firewall_extra_tcp_ports:
  #   - 13179
  cd ansible
  ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/host-maintenance.yml --limit vpn-a.example.net,vpn-b.example.net --check --diff
  ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/host-maintenance.yml --limit vpn-a.example.net,vpn-b.example.net
  cd ..

  # 3. Enable the fallback profile and deploy both servers.
  ./ovpn server profile enable vpn-a vless-xhttp-plain
  ./ovpn server profile enable vpn-b vless-xhttp-plain
  ./ovpn deploy vpn-a
  ./ovpn deploy vpn-b
  ./ovpn doctor vpn-a
  ./ovpn doctor vpn-b

  # 4. Export fallback-profile credentials for users who need to switch clients.
  mkdir -p ~/Downloads/ovpn-xhttp
  for server in vpn-a vpn-b; do
    for user in user-a user-b user-c; do
      ./ovpn user export --server "$server" --username "$user" --profile vless-xhttp-plain --out ~/Downloads/ovpn-xhttp
    done
  done

  # Optional: make future plain `user link` output use this profile by default.
  ./ovpn server profile switch vpn-a vless-xhttp-plain
  ./ovpn server profile switch vpn-b vless-xhttp-plain
  ```

## 1.6.1

### Changed
- IPv6-literal destinations are no longer blackholed by the base Xray routing. Mobile clients such as iOS/Streisand can prefer IPv6 addresses before falling back to IPv4, and silently blocking `::/0` caused slow page loads and repeated app "Updating..." states.
- Clarified HA proxy rollout order so operators attach and deploy a backend before initializing the proxy.

### Fixed
- Deploy staging now recreates `/opt/ovpn/.incoming` with `sudo` before extracting, so non-root deploy users can recover from stale staged directories containing Xray-owned access-log paths.
- Deploy bundle uploads now allow slower WAN links up to fifteen minutes before timing out, avoiding false failures while copying multi-megabyte runtime bundles.
- `doctor` now reads the proxy relay service identity from the root-owned Xray config through `sudo`, avoiding false backend identity failures for non-root deploy users.

## 1.6.0

### Added
- Added lightweight per-user connection diagnostics based on bounded Xray access-log aggregates, including `ovpn user diagnose` and targeted `ovpn user debug` sessions for short support windows. Diagnostics default to `basic`; set `OVPN_CONNECTION_DIAGNOSTICS=off` before deploy if the operator does not want per-user connection metadata collected.
- Added low-cardinality Prometheus metrics for recent per-user connection activity, approximate source-network counts, IPv6 destination attempts, parse errors, and tailer health.
- Added `ovpn user debug list` so operators can see currently active targeted debug sessions.
- Added `docs/cli.md` with a practical command map, per-user diagnostics workflow, and targeted debug usage notes.

### Changed
- Xray access logs are now rendered when connection diagnostics are enabled, shared with `ovpn-agent`, and capped at `30 MiB` as scratch data that is not backed up.
- Xray routing now uses `domainStrategy=AsIs` so destination domains remain available to routing and diagnostics instead of being resolved during routing. On proxy-role servers, GeoIP direct rules now apply to IP-literal destinations; required country-local domain traffic should be covered by the preset's geosite/domain rules.
- Minimal security routing now blocks IPv6-literal egress by default (`::/0 -> block`). This is a partial guard under `domainStrategy=AsIs`: it catches IPv6-literal destinations, while domain destinations are still handled by domain rules and the IPv4-preferred freedom outbound.
- `server list` now renders a proper CLI table with headers instead of raw tab-separated columns.
- `user reconcile` is now hidden from normal help and documented as an advanced local-state repair command rather than a routine user sync step.
- Fresh-host Ansible bootstrap now ensures the local hostname resolves through `/etc/hosts`, avoiding noisy `sudo: unable to resolve host` warnings on template-based images.

### Fixed
- Stopping a targeted debug session now deletes that user's captured debug events immediately while leaving aggregate diagnostics intact.
- `doctor` now reads root-owned `.env` values through `sudo` after deploy hardening locks runtime secrets down, so Xray validation and runtime probes do not fail with `.env: Permission denied`.
- CLI calls to protected `ovpn-agent` endpoints now read `OVPN_AGENT_TOKEN` through `sudo`, keeping user/quota/runtime operations compatible with hardened remote file permissions.
- `doctor` now checks the agent SQLite database through `sudo`, avoiding false missing-database warnings for Docker volumes owned by root.
- Xray config validation mounts the runtime access-log directory during `xray -test`, matching the deployed diagnostics configuration.

## 1.5.1

### Fixed
- `ovpn-agent` now persists its bearer token in its data directory and reuses it if it is restarted with an empty `OVPN_AGENT_TOKEN`, so a token-aware agent will not silently fall back to unauthenticated when its rendered env loses the token. Scope: this protects deploys that ship a `1.5.1+` agent; a deploy run by a pre-auth `ovpn` replaces the agent binary itself with an unauthenticated one and still disables auth, so keep every operator and host on `ovpn >= 1.5.x` — that is the only protection against the old-CLI downgrade.
- The CLI reports a 401 from `ovpn-agent` as an explicit auth-token/version mismatch (with a `ovpn deploy` hint) rather than a generic runtime error, so the cause is clear instead of being masked by the deploy fallback.

### Security
- Bumped the pinned Go toolchain to `1.26.4` to pick up standard-library fixes for `GO-2026-5039` (`net/textproto`) and `GO-2026-5037` (`crypto/x509`).
- Bumped pinned GitHub Actions (Dependabot): `actions/checkout` 6.0.2 → 6.0.3 and `github/codeql-action` 4.36.0 → 4.36.1.

## 1.5.0

### Security
- `ovpn-agent` mutating endpoints (`/quota/*`, `/users/sync`, `/runtime/user/*`, `/collect`) now require a bearer token when `OVPN_AGENT_TOKEN` is set. The CLI auto-generates and persists a token under `~/.ovpn/secrets/agent-token` and renders it into the remote `.env`, so deploys enable it automatically. Read-only endpoints (`/metrics`, `/health`, stats/status) stay open for Prometheus and health checks.
- Rendered `xray/config.json` is now delivered as `0640 root:<xray-gid>` (was world-readable `0644`); it embeds the REALITY private key and client UUIDs, so it is now readable only by root and the xray runtime group.
- Added a `govulncheck` job to the security workflow.

### Changed
- Deploy bundles extract with `tar --no-same-owner`, so remote files are owned by the deploying account instead of the operator's local UID baked into the archive.
- Repo-root `docker-compose.yml`/`docker-compose.monitoring.yml` are kept byte-identical to the embedded deploy templates (guarded by a test); the duplicate, drifted `deploy/compose/` tree was removed.
- Both HTTP servers (`ovpn-agent`, `ovpn-telegram-bot`) now set read/write/idle timeouts.

### Fixed
- Traffic deltas and their source counter are now persisted in a single transaction, preventing double-counting if a write fails between them.

## 1.4.5

### Added
- Split VPN client documentation into separate English and Russian guides.
- Telegram `/guide` now sends both English and Russian client PDF guides when both assets are available.

### Changed
- `make docs-pdf` now builds both `clients.pdf` and `clients-ru.pdf`.

## 1.4.4

### Changed
- Added focused unit coverage across CLI, agent, Telegram bot, stores, stats, SSH, backup, runtime assets, and version helpers.

### Fixed
- Release self-contained dry-run deploy smoke no longer calls remote agent HTTP endpoints while `--dry-run` is active.
- Dry-run deploy rendering no longer reads remote quota state from an already deployed server, keeping dry-run preview local-only.

## 1.4.3

### Added
- Added `ovpn user quota-set --monthly-gb <gb>` for human-sized rolling `30d` quota changes.
- Added stronger unit coverage for quota parsing, user command argument validation, terminal QR rendering, remote agent HTTP parsing, and runtime user removal.

### Changed
- Refreshed README and GitHub Pages content for engineer-focused operations: Docker runtime, local desired state, SSH/SCP automation, HA proxy topology, security defaults, Ansible hardening, CI badges, fast navigation, and architecture diagrams.
- Terminal QR output now uses a smaller QR encoding and trims the quiet zone without corrupting multi-byte terminal characters.
- Remote agent HTTP calls now parse HTTP status explicitly so fallback-capable runtime mutations do not surface agent `500` responses as SSH command failures.

### Fixed
- Runtime user removal is idempotent when the user is already absent from Xray, avoiding unnecessary scary errors before deploy fallback.
- User subcommands now reject unexpected positional arguments instead of silently ignoring mistyped input.

## 1.4.2

### Fixed
- Telegram bot stale polling now degrades health metrics without failing the Docker healthcheck, avoiding restart loops during temporary Telegram API outages.

## 1.4.1

### Added
- Telegram bot user-link generation now sends a QR image after the owner-only `vless://` link.
- Added the `cn` proxy preset for China split routing, with `china` accepted as an alias.

### Changed
- Release archives now contain only the `ovpn` CLI because `ovpn-agent` and `ovpn-telegram-bot` are embedded in release builds for deploy and Telegram setup.
- Terminal QR output for `ovpn user link` is smaller while keeping the link as the first stdout line.

## 1.4.0

### Added
- Embedded Linux `ovpn-agent` and `ovpn-telegram-bot` runtime binaries in release `ovpn` builds, so normal deploys no longer require a local Go toolchain or source checkout.
- Added default terminal QR output to `ovpn user link`, `--qr=false` for link-only output, and `--qr-file <path.png>` for saved PNG QR codes.

### Changed
- Release builds now package `ovpn-telegram-bot` alongside `ovpn` and `ovpn-agent`, and run a self-contained deploy smoke test without `go` in `PATH`.

## 1.3.3

### Changed
- Simplified public documentation for first-time users, local proof-of-concept setups, and small VPS/VDS deployments.
- Updated the pinned CodeQL SARIF upload action from `4.35.3` to `4.35.5`.

## 1.3.2

### Changed
- Increased the default rolling `30d` quota for users from `200 GB` to `300 GB`.
- Updated quota documentation and CLI help text to match the new default.

## 1.3.1

### Changed
- Refreshed Go module dependencies, including the CLI table renderer, gRPC, modernc SQLite, Prometheus support libraries, and `golang.org/x` modules.
- Documented source-root resolution for installed `ovpn` binaries that run `init` or `deploy` outside the repository checkout.

### Fixed
- Installed `ovpn` binaries now resolve the project source root before building local runtime binaries, so `server init` no longer fails with a missing `go.mod` when launched from another directory.
- Deploy workflows now validate local runtime binary builds before bootstrapping a remote host.

## 1.3.0

### Changed
- Added an Ansible host-maintenance playbook for already-deployed hosts so host baseline changes can be applied without rewriting runtime scaffolding.
- Docker daemon management now merges live-restore and default json-file log rotation into existing daemon config for more predictable maintenance behavior.
- SSH hardening now disables agent forwarding by default while preserving explicit TCP forwarding overrides for monitoring tunnels.
- Host maintenance now supports optional declared apt source/package cleanup and obsolete UFW allow cleanup.
- Login MOTD now shows OVPN service role, domain, deploy root, public VPN port, monitoring tunnel policy, and no-auto-reboot maintenance policy.
- Monitoring compose now gives node_exporter/cAdvisor host metadata mounts and aligns Alertmanager retention with weekly expiry alert repeats.

### Fixed
- Existing OVPN runtime secret files and backup archives are locked down when present without failing on fresh hosts where those files do not exist yet.
- Deploy now preserves the same runtime file permissions expected by host maintenance for `.env` and Xray config, avoiding permission drift after redeploys.
- Generated Grafana provisioning now creates empty alerting/plugins directories to avoid missing-directory startup noise.

## 1.2.1

### Changed
- Grafana dashboards now present sparse operational events as zero instead of empty panels, hide noisy Prometheus internals in user tables, and treat missing certificate monitoring as not configured rather than expired.
- Container dashboard memory-percent panels now preserve per-service labels when dividing by host memory.
- Proxy HA dashboard now distinguishes regular VPN hosts from proxy hosts instead of showing HAProxy as a broken scrape target on non-proxy deployments.
- Ansible unattended-upgrades policy is now explicitly managed as security-only by default, with normal Ubuntu updates, Docker updates, and reboots left for manual maintenance.

### Fixed
- Host-specific unattended-upgrades package blacklists are now inventory-driven instead of hard-coded into the public defaults.
- Container presence cards now display boolean `1`/`0` values instead of raw `container_last_seen` Unix timestamps.

## 1.2.0

### Added
- Additive HA proxy topology with a new `proxy` server role, backend attachment commands, proxy-aware Xray rendering, and local HAProxy failover.
- Country-specific proxy presets for HA, with `ru` as the first built-in preset and future presets extensible on the same `proxy` role.
- Proxy-specific observability surfaces including Prometheus scrape config, HAProxy alerts, Grafana HA dashboard, and Telegram bot service awareness.
- Proxy rollout and operations documentation for Ansible bootstrap, deployment order, monitoring, troubleshooting, and failure model.

### Changed
- Plain `vpn` deployments no longer carry dormant proxy relay runtime identities unless the backend is actually attached to a proxy.
- Proxy rollout docs now require backend deploy after attachment so HA service identity reaches the backend runtime before proxy traffic is sent.
- Monitoring docs now describe the proxy dashboard as proxy-only instead of a universal dashboard.

### Fixed
- Proxy relay now targets the HAProxy service correctly and HAProxy binds on the container network so proxy-to-backend traffic can flow.
- Deploy and doctor remote validation paths now fail explicitly instead of hanging indefinitely on slow remote compose checks.
- Normal deploys preserve an already running monitoring stack instead of pruning `ovpn-telegram-bot`.

## 1.1.0

### Added
- User expiration dates with UTC end-of-day semantics, Telegram visibility, and Prometheus/Grafana alerting.
- Global-by-default user mirroring across enabled servers with reconcile support and REALITY parity checks.
- Owner-confirmed Telegram recovery actions for restart and heal flows.
- Pinned repository versioning with `VERSION`, `CHANGELOG.md`, and automated plain-semver releases.
- Public community scaffolding: issue forms, discussion forms, PR template, contributor guide, and template validation.
- Generated-document tooling for rebuilding the optional VPN client PDF locally instead of tracking the binary artifact.

### Changed
- Telegram bot UX is now operations-first with compact status, services, doctor, and user audit flows.
- Monitoring stack now exposes richer service checks and expiry-aware diagnostics.
- User identities default to globally mirrored email addressing to avoid server-specific drift.
- Renamed `README.codex.md` to `DEVELOPMENT.md` and rewrote contributor-facing docs for a public audience.
- Removed deploy, backup, and restore GitHub Actions workflows from the public repository boundary.
- Refreshed pinned runtime and monitoring versions to current stable releases in safe major lines.
- Release automation now creates a new public release automatically when `VERSION` and `CHANGELOG.md` are updated together on `main`.

### Fixed
- Bot owner detection now falls back safely when the explicit owner user id is missing.
- Expiry updates no longer trigger redundant runtime add operations for already-active users.
- Existing drift and cleanup paths were hardened for multi-server user mirroring.
- GitHub issue and discussion templates were simplified and validated against GitHub form requirements.
- Repository hygiene checks now block tracked generated PDFs, local workstation paths, private inventories, and common secret patterns.
- Root-disk fill prediction alert now requires both low free space and a negative trend to reduce false positives.

## 1.0.0

### Added
- Initial stable release of the `ovpn` CLI, `ovpn-agent`, monitoring stack, Grafana dashboards, and Telegram bot.
