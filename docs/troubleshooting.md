# Troubleshooting

Find the symptom, run the commands in order and stop at the first one that shows a problem.

| Symptom | Go to |
| --- | --- |
| `xraykeeper` is blocked or cannot be opened | [The program does not start](#the-program-does-not-start) |
| `server init` or `deploy` stops | [The server does not install](#the-server-does-not-install) |
| `doctor` shows `FAIL` | [The server is unhealthy](#the-server-is-unhealthy) |
| A new user cannot connect | [A person cannot connect](#a-person-cannot-connect) |
| The client says "connected", but sites do not open | [Connected, but nothing opens](#connected-but-nothing-opens) |
| It works on one network and not on another | [Only some networks fail](#only-some-networks-fail) |
| A subscription does not update | [A subscription does not update](#a-subscription-does-not-update) |
| One person uses far more traffic than expected | [Unexpected traffic](#unexpected-traffic) |

## The program does not start

The files in a release are not signed by Apple or Microsoft. If you are not sure that a file is the original, compare its SHA-256 with `checksums.txt` in the [release](https://github.com/agentram/xraykeeper/releases/latest): `shasum -a 256 <file>` on macOS, `sha256sum <file>` on Linux, `Get-FileHash <file>` on Windows.

- **macOS says that the developer cannot be verified.** This happens after a download in a browser. Run `xattr -d com.apple.quarantine xraykeeper` in the folder with the program.
- **Windows shows "Windows protected your PC".** Choose **More info**, then **Run anyway**, or run `Unblock-File xraykeeper.exe` in PowerShell.
- **`exec format error` or `bad CPU type`.** The file is for another processor. `uname -m` shows yours: `arm64` or `aarch64` needs an `arm64` file, `x86_64` an `amd64` one.

## The server does not install

```bash
./xraykeeper server test <server>
```

This checks SSH access and everything the installation needs, and changes nothing. Each `FAIL` line has a hint; `server init` stops at the same problems before it changes the server. See [what is checked](cli.md#server-lifecycle).

- **Host key is not known or changed.** Run `./xraykeeper server inspect --host <server-ip>` and compare the fingerprint with your provider's console. If a known key changed and you did not reinstall the server, stop and find out why. If you did, follow [reinstalled server](upgrades.md#reinstalled-server).
- **Permission denied.** `server add` uses your local user name and `~/.ssh/id_rsa` unless you set `--ssh-user` and `--ssh-identity`. Fix them with `./xraykeeper server set-ssh <server> --ssh-user root --ssh-identity <path>`.
- **The server refused the password.** Some providers let `root` log in only with a key, or want a new password at the first login. Log in once with `ssh root@<server-ip>` or in the console of the provider, then run `setup` again.
- **Another workspace installed XrayKeeper on this server.** The server works for people already, and this computer does not have its keys. Take the workspace from the computer that installed it ([how](first-server.md#move-to-another-computer)). If that computer is lost, use [`server adopt`](workspace-copy.md#without-a-copy). `server cleanup` removes that installation together with the access of its users.
- **The server was changed from another computer.** This computer has an older copy of the workspace. See [changes from an older copy](first-server.md#changes-from-an-older-copy).
- **Installed, but the test of the connection fails.** Allow incoming TCP 443 in the panel of the provider and on the server, then run `setup` again.
- **Two users are taken for one.** Xray ignores letter case in user names and emails, so `Dan` and `dan` cannot share a server. Remove one with `./xraykeeper user rm --username dan`, add this person again under another name and send the new link. The other user stays connected.
- **`Xray says: ...`** This is the reason why Xray refused the configuration. The running server was not changed.
- **Administrator rights.** The user must be `root` or have passwordless `sudo`. `root` does not need the `sudo` program.
- **Port `443` is busy.** The report names the program that uses it. Stop it or move it to another port: XrayKeeper needs this one.
- **Port `80` is closed or busy.** This matters only for `server certificate`. Allow incoming TCP 80 in the panel of the provider and on the server, and stop the program that the message is about. See [certificate](transports.md#certificate).
- **The clock is wrong.** Run `sudo timedatectl set-ntp true` on the server, and check the clock of your computer.
- **Port `19000` or `19001` is busy.** Choose [another local port](security.md#loopback-conflict-policy).

## The server is unhealthy

```bash
./xraykeeper doctor <server> --include-logs
./xraykeeper server status <server>
./xraykeeper server logs <server> --service xray --tail 200
./xraykeeper server logs <server> --service xraykeeper-agent --tail 100
```

If the problem began after a change, see [rollback](upgrades.md#rollback-runbook).

## A person cannot connect

First check the server path without the person's phone. The probe uses the same access as the client:

```bash
./xraykeeper user probe --server <server> --username <user>
```

If the probe works, the server is fine: look at the client, its network and the link it uses. Then check what the server knows about this person:

```bash
./xraykeeper user show --server <server> --username <user>
./xraykeeper user diagnose --server <server> --username <user> --since 24h
```

- **Disabled, expired or over the limit.** Use `user enable`, `user expiry-set` or `user quota-set`.
- **Never seen by the server.** Send a new link or QR code, make sure the right profile is selected and try another network.
- **Seen and rejected.** The link is old or belongs to another server. Create a new one.
- **An app stopped connecting after the server was updated.** It may be too old for the new Xray: see [old client apps](upgrades.md#old-client-apps).
- **REALITY errors in the client log.** Run `./xraykeeper server reality check <server>`, then read [Xray version and REALITY failures](transports.md#xray-version-and-reality-failures) and [the client version policy](transports.md#reality-client-version-policy).

## Connected, but nothing opens

```bash
./xraykeeper doctor <server>
./xraykeeper user diagnose --server <server> --username <user> --since 24h
```

If the server does not see the person, treat it as [a person cannot connect](#a-person-cannot-connect). If accepted connections grow, record a short window while the person repeats the problem:

```bash
./xraykeeper user debug start --server <server> --username <user> --duration 15m
./xraykeeper user debug show --server <server> --username <user> --since 15m
./xraykeeper user debug stop --server <server> --username <user>
```

The recording shows which addresses the client tried. See [what it stores](cli.md#targeted-debug-workflow). On a desktop client, also check its routing mode or system proxy setting.

Behind an entry server, the link between the entry and the VPN server can be the broken part. See [HA troubleshooting](ha.md#troubleshooting).

## Only some networks fail

The network probably interferes with one connection method. Do not change the server for everyone:

1. Enable a second profile, deploy and give the affected person a link for it. See [transport profiles](transports.md#enable-and-test).
2. Compare both profiles on the same network.
3. Keep the default profile for everyone else.

## A subscription does not update

```bash
./xraykeeper subscription list --username <user>
./xraykeeper subscription sync
```

- `sync` ends with an error if it could not copy the changes to the server that delivers subscriptions. Fix the connection and run it again.
- A changed or new server appears only after a successful `deploy`.
- A setup code works once and expires after 30 minutes. Issue another with `./xraykeeper user subscription issue --username <user>`.

See [subscriptions](subscriptions.md) for how delivery works.

## Unexpected traffic

```bash
./xraykeeper user top --server <server> --limit 20
./xraykeeper user diagnose --server <server> --username <user> --since 24h
```

Many source networks for one user often mean a shared link, but one phone that moves between Wi-Fi and mobile data looks similar. To separate people, create a user for each of them, send new links and then disable the shared user.

## Ask for help

Open a [discussion](https://github.com/agentram/xraykeeper/discussions/categories/q-a) or a [bug report](https://github.com/agentram/xraykeeper/issues/new/choose) with the output of `./xraykeeper version` and `./xraykeeper doctor <server>`. Remove addresses, domains, user names, links and keys first.
