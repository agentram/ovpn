# Your first server

The [quick start](../README.md#quick-start) needs one command. This page helps you choose a server, shows the same steps one by one, and covers moving to another computer and removing everything.

## Choose a server

| What | Advice |
| --- | --- |
| Size | The smallest plan with 1 virtual processor, 1 GB of memory and 10 GB of disk is enough for a family or a small group. The services take about 150 MB of memory. Take 2 GB if you want [monitoring](monitoring.md) on the same server |
| Processor | x86-64 or ARM64. XrayKeeper sees which one it is |
| System | Debian 12 or newer, or Ubuntu 22.04 or newer, without other programs on port 443 |
| Price | Such a plan usually costs a few dollars a month. Check how much traffic it includes: each person gets 300 GB in 30 days unless you set another limit |
| People | The network is the limit, not the processor. One person who watches video uses 5 to 25 Mbit/s, so 100 Mbit/s carry about ten at the same moment |
| Place | Near the people for speed, in a country whose sites and rules suit them |
| Address | An IPv4 address of its own. Without it many networks cannot reach the server |

### Ports

| Port | When | Who connects |
| --- | --- | --- |
| `22/tcp`, or your SSH port | always | only you |
| `443/tcp` | always | everyone who uses the VPN |
| `80/tcp` | only for the TLS profile and Hysteria2, to get and renew its certificate | the certificate authority |
| `443/udp` | only with the profile `hysteria2` | everyone who uses this profile |
| `8443/tcp` | only with `vless-xhttp-reality` next to the TLS profile | everyone who uses this profile |
| `13180/tcp` | only with the profile `vless-xhttp-vlessenc` | everyone who uses this profile |
| `13179/tcp` | only with the profile `vless-xhttp-plain` | everyone who uses this profile |

A firewall can be in two places: in the panel of the provider, and on the server. XrayKeeper does not change either. If the server uses `ufw`, open a port with:

```bash
ssh root@<server-ip> ufw allow 443/tcp
```

## Which profile

A profile is the way in which an app connects. Start with the default and add another one only when somebody's network blocks it.

| Situation | Profile |
| --- | --- |
| Start here. Works with the most apps, needs no domain | `vless-reality-tcp-vision` |
| REALITY connects, but is slow or breaks | `vless-xhttp-reality`, on the same port |
| REALITY is blocked, and you have a domain | `vless-tcp-tls-selfsni-web`, on port 443 in place of REALITY |
| The address of the server is blocked, and you have a domain | `vless-xhttp-tls` next to the TLS profile, [through a CDN](transports.md#through-a-cdn) |
| Connections over TCP are slow, and you have a domain | `hysteria2`, on `443/udp` next to the others |
| Port 443 is blocked or slow | `vless-xhttp-vlessenc`, next to the first one |

To add the last one, open port `13180/tcp` as shown above, then:

```bash
./xraykeeper server profile enable <server> vless-xhttp-vlessenc
./xraykeeper deploy <server>
./xraykeeper user link --server <server> --username <user> --profile vless-xhttp-vlessenc
```

The TLS profile needs [a domain](#add-a-domain-later), open port 80 and a certificate that XrayKeeper gets and renews. It takes the place of REALITY, so old links with REALITY stop working:

```bash
./xraykeeper server certificate <server>
./xraykeeper server profile switch <server> vless-tcp-tls-selfsni-web
./xraykeeper deploy <server>
```

[Connection profiles](transports.md) has the details and the apps that support each one.

## Add a domain later

`setup` works with the bare address of the server. A domain makes links survive a new address, and [subscriptions](subscriptions.md) and the TLS profile need one. Create an `A` record that points to the server, then:

```bash
./xraykeeper server set-domain <server> <domain>
./xraykeeper deploy <server>
```

New links use the domain. The old ones keep working while the address stays the same.

## Set up without questions

Every question of `setup` has a flag, so a script can run it. The fingerprint must come from the console of your provider:

```bash
./xraykeeper setup --host <server-ip> --trust-fingerprint SHA256:<...> --ssh-identity ~/.ssh/id_ed25519 --username <user>
```

A script cannot give a password: the server must accept the SSH key already.

## Step by step

These are the commands behind `setup`. In PowerShell, write each on one line without `\`, and use `$HOME` instead of `~`.

1. Log in once and compare the fingerprint with the one in the console of your provider:

   ```bash
   ssh -i <ssh-private-key> root@<server-ip>
   ```

   No key yet? Run `ssh-keygen -t ed25519` and add the contents of `~/.ssh/id_ed25519.pub` in the panel of your provider. If the key has a passphrase, run `ssh-add ~/.ssh/id_ed25519` first, because XrayKeeper cannot ask for it. On Windows, start the agent first in PowerShell as administrator: `Set-Service ssh-agent -StartupType Automatic; Start-Service ssh-agent`.

2. Save the server. The name is yours to choose. Without a domain, write the address in its place:

   ```bash
   ./xraykeeper server add \
     --name <server> \
     --host <server-ip> \
     --domain <domain> \
     --ssh-user root \
     --ssh-identity <ssh-private-key>
   ```

3. Check it, install it, and check the result. No line of `doctor` should say `FAIL`:

   ```bash
   ./xraykeeper server test <server>
   ./xraykeeper server init <server>
   ./xraykeeper doctor <server>
   ```

4. Create access for a person, test it from your computer, and show the QR code:

   ```bash
   ./xraykeeper user add --username <user>
   ./xraykeeper user probe --server <server> --username <user>
   ./xraykeeper user link --server <server> --username <user>
   ```

## Verify the download

Releases cannot be changed after they are published, and GitHub signs the list of their files. With the [GitHub CLI](https://cli.github.com):

```bash
gh release verify-asset <version> xraykeeper-macos-arm64.tar.gz -R agentram/xraykeeper
```

Without it, download `checksums.txt` from the same release into the same folder:

```bash
shasum -a 256 --ignore-missing -c checksums.txt
```

On Linux the command is `sha256sum --ignore-missing -c checksums.txt`. The checksums show that the file is complete; only the signature shows that it comes from this project.

## Complete commands with Tab

```bash
xraykeeper completion --help
```

shows the line to add for bash, zsh, fish and PowerShell. The program must be in your `PATH`.

## Move to another computer

Everything XrayKeeper knows is in one folder of your computer, the workspace. The servers do not notice the move. What to do depends on what you have:

| You have | Do this |
| --- | --- |
| The old computer, or a [copy of the workspace](workspace-copy.md) | Export and import, as below |
| Only an older copy | Import it, then see [changes from an older copy](#changes-from-an-older-copy) |
| Neither | [Read the records from the server](workspace-copy.md#without-a-copy) with `server adopt` |

Do not copy the folder by hand: the paths of keys in it belong to the old computer.

1. Close XrayKeeper Desk and let running commands finish on the old computer. Then write everything to one encrypted file:

   ```bash
   ./xraykeeper workspace export <folder>
   ```

2. Install the same or a newer version on the new computer, take the file there and restore it:

   ```bash
   ./xraykeeper workspace import <file>
   ```

3. Do what the command lists, for example copy an SSH key that was outside the workspace. Then check each server with `./xraykeeper doctor <server>`.
4. Work from one computer only: two copies do not know about each other's changes. Delete the folder on the old computer when the new one works.

[Copy of the workspace](workspace-copy.md) explains what is in the file and how to make copies on a schedule.

### Changes from an older copy

Each server remembers its last change. When it was made from another computer or another copy of the workspace, a change from this one is refused with `STATE_OUTDATED`, because it could bring removed people back and remove new ones. This also happens after you import an older copy. Nothing changes on the server. Then either:

- make the change on the other computer, or bring its workspace here with [export and import](workspace-copy.md); or
- go on from this computer on purpose. The first command shows which users differ, the second accepts it. From then on the next deploy or user change replaces what the other computer changed, so deploy right away:

  ```bash
  ./xraykeeper server take-over <server>
  ./xraykeeper server take-over <server> --confirm <server>
  ./xraykeeper deploy <server>
  ```

Checks, `restart`, `server backup` and `server cleanup` work from every copy. The command line and XrayKeeper Desk on one computer use the same folder and never refuse each other. A server without a recorded change accepts the next one, and the record starts then. Version 2.1 and older neither check nor write the record, so update XrayKeeper on every computer.

A server that you [adopted](workspace-copy.md#without-a-copy) and that still waits for your answer cannot be taken over. Remove it from the workspace and adopt it again: this reads the later changes too.

## Uninstall

Links stop working with the first command. Backups on the server stay unless you add `--remove-backups`.

```bash
./xraykeeper server cleanup <server> --confirm CLEANUP
./xraykeeper server remove <server> --confirm <server>
```

Docker stays on the server. If you made the server only for XrayKeeper, you can delete it at the provider instead.

On your computer delete the program and, when no server is left, the folder `~/.xraykeeper`. This folder holds your keys and users.
