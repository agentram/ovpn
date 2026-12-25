# Upgrades, rollback, and cleanup

How to change a running server with low risk, and how to go back.

## Update your servers

One XrayKeeper release contains the versions of everything that runs on a server: Xray, HAProxy, the
agent and monitoring. To update, get the new release and apply it.

1. [Download the release](../README.md#1-get-the-command-line) and replace the program `xraykeeper`, or
   install the new XrayKeeper Desk. Your data in `~/.xraykeeper` stays in place. If you use both, update both before you change servers: an older one next to it writes the Xray
   configuration in a format that the new Xray refuses at its next start.
2. See what would change. The command reads the servers and changes nothing:

   ```bash
   ./xraykeeper update
   ```

3. Update one server, look at it, then update the rest:

   ```bash
   ./xraykeeper update apply <server>
   ./xraykeeper update apply --all
   ```

For each server `update apply`:

1. runs `doctor` and stops if a check already fails;
2. makes a backup and verifies it;
3. downloads the new images while the old version keeps working;
4. checks the new configuration and restarts the services: expect a few seconds without a
   connection on that server;
5. checks again. If a check fails, it returns the server to the backup.

Users, links, keys and settings stay as they are. One case needs a decision from you:
[old client apps](#old-client-apps). With `--all`, servers are updated one at a
time, VPN servers first and pool entries last. The first failure stops the rest. Behind an entry,
a VPN server is restarted only while the pool has another available server. `--dry-run` shows the
order without changes. Ctrl-C stops the update; a server in the middle of it returns to the backup
first.

Once a month is enough. Update sooner when `xraykeeper update` or `xraykeeper doctor` shows a line with
`security`, or the release notes say so.

### Build from source

You need Git, Make and a current version of Go on macOS or Linux. The third command picks the latest
release:

```bash
git clone https://github.com/agentram/xraykeeper.git
cd xraykeeper
git checkout "$(git describe --tags --abbrev=0 origin/main)"
make build
./xraykeeper version
```

For a later release run `git fetch --tags`, then the last three commands again.

### When an update stops

| Message | What to do |
| --- | --- |
| `it already has a problem` | Nothing was changed. Fix what `xraykeeper doctor <server>` shows and repeat. |
| `saved settings are not deployed` | Run `xraykeeper deploy <server>`, which also brings the new versions, or revert the setting. |
| `old apps connect to it now` | Nothing was changed. See [old client apps](#old-client-apps). |
| `no other server of the pool is available` | Nothing was changed. Bring another pool server back first. |
| `failed and was rolled back` | The server works on the previous version. Run `xraykeeper doctor <server>` and report the reason in an Issue. |
| `the return to the backup failed too` | The server did not answer for several minutes. When it does, run the `xraykeeper server restore` command from the message, then `xraykeeper doctor <server>`. |
| The computer lost power during an update | Run `xraykeeper deploy <server>`: it completes the update. |

A return to the backup loses the traffic counted since the backup, a few minutes, so quotas are
lower by that amount. Every failed update adds two archives, and only the
[last ones](#which-backups-are-kept) stay: fix the reason before you try again and again.

### Old client apps

Xray 26.9.8 and later accept a REALITY connection only when the app sends a post-quantum key
(X25519MLKEM768) in its first packet. These apps do:

| App core | Works with the new Xray |
| --- | --- |
| Xray (v2rayNG, v2rayN, XrayKeeper Tunnel and others) | 26.3.27 and later; the app shows its core version in the settings or on the About page |
| sing-box | 1.14.6 and later; Hiddify 5.9.15 and later |
| Mihomo | with a link or subscription from XrayKeeper 1.22.0 or later; before Mihomo 1.19.35 the link also needs `--fingerprint chrome` |

A REALITY link that was created with `--fingerprint ios`, `android`, `edge`, `360`, `qq` or `randomized`
stops working too, or works only sometimes. XrayKeeper does not record which links had one, so
`update apply` cannot warn about them: create a new link for these users. Links without the option and
subscriptions are not affected.

Most servers already refuse older apps. If yours lets them in, because you lowered
`set-reality-min-client-version` or it runs an Xray from before July 2026, `update apply` stops
and tells you. Then choose:

- ask the users to update their apps, publish the subscriptions again with
  `xraykeeper subscription sync`, and repeat with `--drop-old-clients`;
- or run `xraykeeper deploy <server>`: it updates everything except Xray, also turns MPTCP off, and old
  apps keep working. Move Xray later.

If users lose access after the update, return Xray to its previous version as described in
[choose a version yourself](#choose-a-version-yourself). Other profiles are not affected.

### The host itself

Ubuntu security updates install themselves when the host was prepared with Ansible. Two things
stay manual, because both interrupt connections:

- a restart, when `xraykeeper update` or `xraykeeper doctor` says that the host waits for one;
- Docker packages: `sudo apt-get install --only-upgrade docker-ce docker-ce-cli containerd.io docker-compose-plugin`.

## Move from OVPN 1.x

XrayKeeper is the new name of OVPN. The commands, folders and containers have new names too, so version 2.0 needs one move of the workspace on your computer and of each server. Links, QR codes, users, keys, subscriptions and traffic counters stay the same. The history of Grafana and Prometheus starts again. Grafana starts anew too: its login is now `xraykeeper` instead of `ovpn`, and the password is the one from your settings, not one changed in Grafana.

You need Python 3.9+ on your computer (macOS or Linux) and OVPN 1.24 on every server.

1. Update to OVPN 1.24 and check every server. It must show no warning `User changes` or `User lists`:

   ```bash
   ovpn update apply --all
   ovpn doctor <server>
   ```

2. Get XrayKeeper and [the script](../scripts/move-from-ovpn.py). Quit OVPN Desk. In your shell profile, rename the settings `OVPN_*` to `XRAYKEEPER_*`.
3. Move the workspace. The old one stays in `~/.ovpn-before-xraykeeper`:

   ```bash
   python3 move-from-ovpn.py workspace
   ```

4. Move the servers one by one, first the one that delivers subscriptions. Expect about a minute without a connection on each. Until all of them are moved, run no other commands and keep Desk closed:

   ```bash
   python3 move-from-ovpn.py server <server> --xraykeeper ./xraykeeper
   ```

If the new version does not start, the script starts OVPN on that server again. If your computer goes offline in the middle, run `server <server> --back` and then move the server again; the log is in `/opt/ovpn-backups/before-xraykeeper/log` on the server. To go back later, run `server <server> --back` for each server and then `workspace --back`. This drops the changes made after the move, except traffic and device activations.

A server that is out of use is not moved: put it back into use with OVPN first, or remove it. If you prepare servers with Ansible, rename the variables `ovpn_*` in your inventory to `xraykeeper_*`, and run the new playbooks only after the move.

The old files in `/opt/ovpn` and the old backups in `/opt/ovpn-backups` stay on the server. XrayKeeper cannot restore those backups. When everything has worked for a few weeks, remove what is left:

```bash
ssh <ssh-user>@<address> 'sudo docker ps -aq --filter label=com.docker.compose.project=ovpn | xargs -r sudo docker rm; sudo docker volume ls -q --filter label=com.docker.compose.project=ovpn | xargs -r sudo docker volume rm; sudo rm -rf /opt/ovpn /opt/ovpn-backups'
```

## Choose a version yourself

`xraykeeper update` never goes back: a server pinned to an Xray version newer than the release keeps it.
To pin a version, for example to test it on an unused server or to go back:

```bash
./xraykeeper server backup <server>
./xraykeeper server set-xray-version <server> <version>
./xraykeeper deploy <server>
./xraykeeper doctor <server>
```

The version is an Xray image tag without the leading `v`. `set-xray-version` changes only the
local record; `deploy` changes the server. Do not change the REALITY target, SNI or keys in the
same step: those need new links, a version does not.

Other images can be replaced for one deploy with `XRAYKEEPER_HAPROXY_IMAGE`, `XRAYKEEPER_PROMETHEUS_IMAGE`,
`XRAYKEEPER_ALERTMANAGER_IMAGE`, `XRAYKEEPER_GRAFANA_IMAGE`, `XRAYKEEPER_NODE_EXPORTER_IMAGE`,
`XRAYKEEPER_CADVISOR_IMAGE` and `XRAYKEEPER_TELEGRAM_BOT_IMAGE`. Set the same variables for every later
`deploy` and `update`, or the defaults return.

If a REALITY connection fails after a change, collect evidence before changing links:

```bash
./xraykeeper server logs <server> --tail 120
./xraykeeper config validate --server <server>
./xraykeeper user diagnose --server <server> --username <user> --since 30m
```

Then check the target as described in [transport profiles](transports.md#xray-version-and-reality-failures).

## Runtime security profile rollback

If deploy validation fails on geosite resources in your selected Xray image:

```bash
export XRAYKEEPER_SECURITY_PROFILE=off
./xraykeeper deploy <server>
```

Re-enable default profile after image/config is fixed:

```bash
export XRAYKEEPER_SECURITY_PROFILE=minimal
./xraykeeper deploy <server>
```

Ensure Telegram token secret exists before monitoring restart:

```bash
ssh <ssh-user>@<server-ip> 'test -s /opt/xraykeeper/monitoring/secrets/telegram_bot_token'
```

## Host update runbook (Ansible)

For already-deployed hosts, use the maintenance playbook. It applies common packages, Docker daemon defaults, SSH/firewall/fail2ban policy, optional declared cleanup, and runtime file permission hardening without re-rendering the XrayKeeper runtime scaffold.

```bash
cd ansible
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/example/hosts.yml playbooks/host-maintenance.yml --syntax-check
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/host-maintenance.yml --limit <host> --check --diff
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/host-maintenance.yml --limit <host>
```

Then re-validate runtime:

```bash
./xraykeeper doctor <server>
./xraykeeper server status <server>
```

The maintenance playbook must not reboot the host. If `/var/run/reboot-required` exists, schedule a separate maintenance window.

## Rollback runbook

`xraykeeper update apply` rolls back by itself. To return a server to an earlier backup by hand, find the
archive in the list and restore it:

```bash
./xraykeeper server backup list <server>
./xraykeeper server restore <server> --remote-path /opt/xraykeeper-backups/<archive>.tgz
./xraykeeper doctor <server>
```

XrayKeeper releases before 1.22.0 could leave Xray restarting after a restore, because its log directory
was missing. `xraykeeper doctor <server>` creates the directory and Xray starts within a minute.

Managed subscriptions keep the profiles of the last verified deploy. If the archive is older
than that deploy, those profiles and access changes made since the archive apply again only
after the next deploy. The restore names the users that changed since; those removed or disabled
lose access at once, but run the deploy soon, because a restart of Xray loads the archive's users. Users disabled, expired or blocked locally stay out of subscriptions.
A server removed with `server cleanup` returns to subscriptions only after a deploy.

### Which backups are kept

XrayKeeper makes a backup before each change of a server or a user, on the server in `/opt/xraykeeper-backups` and
of the workspace in `~/.xraykeeper/backups`. Each place keeps:

- the last 7 from before user changes, restarts, and changes of monitoring or debug recording;
- the last 7 of all others: updates, deploys, restores, changes of server settings and backups made by hand;
- the latest one from before an update;
- the latest one of each of the last 7 days.

That is at most 21 archives. The reason is the first word of the file name on the server, for example
`update.<server>-<time>.tgz`, and follows `xraykeeper-` in the workspace. Backups from before 1.24.0 have no
reason: the list shows `not recorded`, and they count with the updates. An older XrayKeeper that manages the
same server does not remove the new archives.

In addition, each deploy copies the previous server files to `/opt/xraykeeper-backups/xraykeeper-<time>`; the last
7 copies stay.

### Back to a version before 1.24.0

An older version does not know which user changes still wait for a server that was down. Before you use one again, run `xraykeeper doctor <server>` and, when it shows `User changes`, `xraykeeper deploy <server>`.

## Reinstalled server

Use this when the provider reinstalled the system and the address stayed the same. Everything that XrayKeeper needs is on your computer: users, keys, links and settings. The backups in `/opt/xraykeeper-backups` were on the server and are gone with it.

1. The server has a new SSH host key. Compare the fingerprint with the provider's console, then trust it:

   ```bash
   ./xraykeeper server inspect --host <address>
   ./xraykeeper server set-ssh <server> --trust-fingerprint <SHA256:...>
   ```

   If the second command answers `SSH_ACCESS_FAILED`, check that the server accepts your SSH key. Then remove the old host key with `ssh-keygen -R <address> -f ~/.xraykeeper/known_hosts` and repeat; for a port other than 22 write `'[<address>]:<port>'`.
2. If you prepared the host with Ansible, run the same playbooks again. The self-SNI profile and subscription delivery need this: their certificate was on the server.
3. Install XrayKeeper and check the result:

   ```bash
   ./xraykeeper server init <server>
   ./xraykeeper doctor <server>
   ```

`init` first checks over SSH that nothing of XrayKeeper is on the server, and then says that it installs from the state on this computer. Links and subscriptions keep working. What changes:

- **Traffic counters are lost.** Every user starts from zero, also those who were over the limit and had no access. To keep a person out, run `xraykeeper user disable` before `init`.
- **Subscriptions** are copied to the server again if it delivers them. Devices activated after the last `xraykeeper subscription sync` need a new setup code.
- **A server pool** needs no change: a pool server comes back with the same address and keys. A reinstalled entry is installed with the same commands.
- **Monitoring** and the Telegram bot are not started. Set them up [again](monitoring.md).

`deploy` does not install on an empty server; it tells you to run `init`.

If `init` stops with `fetch remote quota status`, the server is not empty or could not be checked, and nothing was replaced. XrayKeeper needs the list of users over their limit from the agent, or they would get access back. If the server was not reinstalled, run `xraykeeper restart <server>` or [restore a backup](#rollback-runbook). If it was, an earlier attempt may have left files. Look at them, and delete them only when you are sure that they are not needed:

```bash
ssh <ssh-user>@<address> 'sudo ls -A /opt/xraykeeper /opt/xraykeeper-backups; sudo docker ps -a; sudo docker volume ls'
ssh <ssh-user>@<address> 'sudo rm -rf /opt/xraykeeper /opt/xraykeeper-backups'
```

Then start again from step 2.

## Decommission runbook

1. Backup old server.
2. Verify replacement server is healthy.
3. Preview cleanup.
4. Execute cleanup with explicit confirmation.

```bash
./xraykeeper server backup <server>
./xraykeeper --dry-run server cleanup <server>
./xraykeeper server cleanup <server> --confirm CLEANUP
```

Optional destructive cleanup:

```bash
./xraykeeper server cleanup <server> \
  --remove-backups \
  --confirm CLEANUP
./xraykeeper server remove <server> --confirm <server>
```

Safety boundary:

- `xraykeeper server cleanup` removes runtime artifacts only.
- Host package/policy cleanup remains Ansible-managed.

## Breaking telemetry/API rename (quota window)

Quota semantics are rolling 30d. Updated public fields/metrics:

- API:
  - `window_30d_usage_byte`
  - `window_30d_quota_byte`
  - `window_30d_start`
  - `window_30d_end`
- Metrics:
  - `xraykeeper_agent_user_window_30d_usage_bytes`
  - `xraykeeper_agent_user_window_30d_quota_bytes`

## For maintainers

Every version is pinned in the repository. A weekly workflow, `updates.yml`, compares the pins with
upstream, scans the images and keeps one Issue labelled `version-updates`. It comments only when an
update fixes a new problem in a component that faces the internet. Go modules, GitHub Actions and
Ansible tools come as monthly Dependabot pull requests.

To make an update release, about once a month and not more often than every two weeks:

```bash
python3 scripts/versions.py check --scan   # what is behind, and what it fixes (needs Docker)
python3 scripts/versions.py update         # rewrite the pins; add names to update only some
make ci-local
make client-compatibility
make e2e-ha
make e2e-tools
```

Read the upstream release notes, add the entry to `CHANGELOG.md`, bump `VERSION` and open the pull
request. Release out of turn only for a security problem on a public port or a production fault. If
an update fixes such a problem, add it to `internal/defaults/known_problems.go`, so that `update`
and `doctor` name the servers that still run the affected version.

Rules for the pins:

- stay on the current release line; a new line (Grafana 13, another HAProxy branch) is a change of
  its own with its own tests;
- the Xray image and the `xray-core` module always move together, and a test compares them;
- update, then test: do not take a prerelease because its number is larger.
