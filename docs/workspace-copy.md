# Copy of the workspace

Servers, users and keys are on one computer, in `~/.xraykeeper`. If this computer is lost, the servers keep working for people, but you cannot manage them. Keep a copy in another place. The copy is one file that only your password opens, so it can also be on a USB drive or in a cloud folder.

When you need the workspace on another computer, go in this order:

1. [Restore a copy](#restore). It has everything.
2. If the copy is older than the last change of a server, import it all the same, and then read [before the first deploy](#before-the-first-deploy) about `server take-over`.
3. If there is no copy, [read the records from the server](#without-a-copy) with `server adopt`. Some things do not come back.

## Make a copy

```bash
xraykeeper workspace export <folder>
```

The command asks for a new password of at least 12 characters, writes `xraykeeper-<id>-<time>.xkcopy` and reads the file back. Keep the password in a password manager. Nobody can open the file without it, and it cannot be reset.

**In the file:** servers, users, limits, keys, subscriptions, [settings of the servers](upgrades.md#settings-of-a-server), settings of automatic checks, the secret key, and the host keys of your servers. From `~/.ssh/known_hosts` it takes only the lines about your servers.

**Not in the file:** the command lists this each time.

- SSH keys from other folders, such as `~/.ssh/id_ed25519`. The command asks about them; `--with-ssh-keys` includes them. Keys that `setup` made are always in the file.
- Keys of the SSH agent and `~/.ssh/config`.
- The values of `XRAYKEEPER_*` variables that are not saved as settings of a server. Only `XRAYKEEPER_SECRET_KEY` is in the file, because the servers cannot be read without it.
- Local backups, the list of past operations, and tools and routing lists that can be downloaded again.

`xraykeeper doctor <server>` shows the age of the last copy. It warns when the last copy is older than 30 days, or when there is none after a week.

## Make copies on a schedule

Put the password into a file that only you can read:

```bash
(umask 077; cat > ~/.xraykeeper-copy-password)
```

Type the password, press Enter and then Ctrl-D. With `--password-file` the command asks nothing. A line for `crontab -e`, every day at 12:30:

```text
30 12 * * * /usr/local/bin/xraykeeper workspace export /path/to/folder --password-file "$HOME/.xraykeeper-copy-password" --keep 14
```

- `--keep 14` leaves the 14 latest copies of this workspace in the folder. A copy with a date in the future goes first. A restored workspace is a new one here: it does not touch the copies of the old computer. Other files and copies of other workspaces stay too.
- The folder must exist. If a drive is not connected, the command stops with an error.
- `--password-file -` reads the password from the standard input, for example from the command of a password manager.
- The password file protects nothing on this computer. It keeps the copies safe in the other place.

## Restore

Install the same version of XrayKeeper or a newer one, then run:

```bash
xraykeeper workspace import <file>
```

The command checks the whole file first and changes nothing when something is wrong. Then it corrects the paths of the SSH keys and host keys for this computer, and lists what you still have to do, for example a missing SSH key. Check each server with `xraykeeper doctor <server>`.

- To test a file and its password without restoring, add `--dry-run`.
- **Quit XrayKeeper Desk on both computers first.** Desk sends subscriptions to the servers by itself. The import stops when Desk is open here. It cannot see a Desk older than this version of XrayKeeper, so check that yourself.
- If there is a workspace already, the command stops. Add `--replace`: the present workspace is kept as `~/.xraykeeper-before-import-<time>`.
- If the workspace is encrypted and this computer has the secret key of another workspace, the command says so. Do not replace that key: set `XRAYKEEPER_SECRET_KEY` for the restored workspace.

A restored workspace opens only in version 2.2.0 or later of the command line and of XrayKeeper Desk: earlier ones do not check whether a server is newer than the copy.

### Before the first deploy

Changes made after the copy are not in it. If a server was changed since, the first change from here is refused with `STATE_OUTDATED`, and [`server take-over`](first-server.md#changes-from-an-older-copy) shows which users differ. When you go on, a deploy undoes the later changes:

- a person added later loses access;
- a person whom you removed or disabled later **gets access again**.

Compare `xraykeeper user list` with the people who should have access, and correct it first.

If a server delivers subscriptions, they are not sent to it after an import until you confirm that the list is right: run `xraykeeper subscription sync`, or deploy that server. `xraykeeper doctor <server>` reminds you.

**Change servers and users from one computer only.** Two computers with one workspace do not know about each other's changes, and a server refuses the one that missed the last change.

### If the computer stopped during an import

With `--replace` the import renames two folders at the end. If the computer stops exactly between them, `~/.xraykeeper` is missing, and next to it are `~/.xraykeeper-before-import-<time>` (the previous workspace) and `~/.xraykeeper-import-<number>` (the restored copy, complete and checked). Nothing is lost:

```bash
mv ~/.xraykeeper-before-import-<time> ~/.xraykeeper
```

Then run the import again. Do this before you start Desk or another command. If `~/.xraykeeper` is there, the import ended or changed nothing. The next import removes a left `-import-<number>` folder when it is older than a day.

## Without a copy

If the computer is lost and there is no copy, a VPN server with XrayKeeper 2.0 or later can give back most of its records. You need SSH access to it as `root`, or as a user with passwordless `sudo`:

```bash
xraykeeper --dry-run server adopt --host <server-ip>
xraykeeper server adopt --host <server-ip>
```

The first command only shows what it finds. The second one shows the same and saves it after a question. Both show the SSH fingerprint of the server first and ask you to confirm it, and both change nothing on the server.

The command needs an SSH key that the server accepts, and does not install one. If the key was on the lost computer, make a new one with `ssh-keygen -t ed25519` and add it with `ssh-copy-id root@<server-ip>` or in the console of the provider.

**What comes back:** users with their keys, end dates and limits, who is disabled, the keys and connection methods of the server, the token of its agent, and its [settings](upgrades.md#settings-of-a-server): the Telegram bot with its tokens, the security profile, diagnostics, ports and images. The links that people have keep working. Users who are disabled, expired or over their limit stay without access. The TLS certificate stays on the server, and whatever renews it goes on.

**What does not come back.** The command lists it each time:

- changes that you saved on the old computer and that never reached the server;
- subscription links and setup codes. The server has only their checksums, so issue them again;
- notes and tags of users;
- limits of disabled and expired users. They get the default limit if you give them access again;
- the place of the server in subscriptions: after the adoption a subscription does not list it. Run `xraykeeper server subscription <server>`, then `xraykeeper deploy <server>`;
- labels of subscription profiles, the country of the server if you chose it, and `XRAYKEEPER_*` variables of the old computer that are not settings of a server;
- settings with a value that a deploy refuses. The command names them.

**If a deploy from the new computer would change something**, the command names it, for example `setting routing.domainStrategy (XRAYKEEPER_SECURITY_PROFILE)`. It never shows the values. The server is saved, but it is out of use: deploys are refused with `SERVER_NOT_ACCEPTED`. Then choose:

- Correct a setting with `xraykeeper server set-settings <server> <NAME>=<value>`. The list then gets shorter.
- Accept the changes with `xraykeeper server adopt --accept <server>`. The next deploy makes them. This command reads the server again and shows what a deploy would change now. With `--yes` it accepts only what you have seen: if something new is in the list, it shows the list and stops, and you run it again.

If somebody changed the server from another computer in the meantime, the acceptance stops with `STATE_OUTDATED`, because the records here are older. Take the server out with `xraykeeper server remove <server> --confirm <server>` and adopt it again. Version 2.1 and older do not record their changes, so stop using them for this server.

As long as a server waits, commands that would change it are refused, and so are `server add`, `setup` and turning on the profile `vless-xhttp-vlessenc`. Changes of users and `update apply --all` leave this server out and say so: a person whom you remove **keeps access there** until you accept the server and deploy it. Finish the adopted servers first.

A workspace with an adopted server opens only in version 2.2.0 or later of the command line and of XrayKeeper Desk: earlier ones know neither a server that waits nor its last change. Update XrayKeeper Desk before you adopt.

If the command does not know the domain of the server, it says so. Give the domain with `--domain`, or links get the IP address.

**Several servers.** Adopt them one after another, in any order. All servers of a workspace have the same users and keys. A server without REALITY does not have the REALITY key. It gets a new one, and the real key replaces it when you adopt a server that has it. Do this before you turn REALITY on or add a server. If a server does not fit the ones that you have already, the command stops with `SERVER_ADOPT_CONFLICT` and a list of the differences, and saves nothing.

The same server under a second address is refused: its SSH host key is the same. A copy of a disk has this problem too, and needs a new host key.

Entry servers and VPN servers of an [HA pool](ha.md) cannot be adopted. The agent must answer on the server, because only it knows the limits and end dates.

**Backups on the server** stay, and `xraykeeper server restore` works with them. `server backup list` can miss the ones of the old computer; `ssh root@<server-ip> ls /opt/xraykeeper-backups` shows all. People in a backup who are not in your workspace do not get access again.

**Subscriptions.** You can also adopt a server into a workspace that you imported. If this workspace manages subscriptions, check the list of users, run `xraykeeper server subscription <server>`, deploy the server, and then run `xraykeeper subscription sync`, so that people get the server.

If the old computer still exists, do not use it for this server any more. Then [make a copy](#make-a-copy).

## Messages

| Message | What to do |
|---|---|
| `COPY_PASSWORD_WRONG` | Use the password that was set when the file was made. |
| `COPY_DAMAGED` | Copy the file again, or use another copy. |
| `STALE_PLAN` | Something changed while the command ran: SSH keys during an export, or the server that you accept. Read the new list and run the command again. |
| `WORKSPACE_BUSY` | Quit Desk, or wait until the other command ends. |
| `DELIVERY_HELD` | Check the list of users, then run `xraykeeper subscription sync`. |
| `STATE_OUTDATED` | The server has a later change from another computer. See [before the first deploy](#before-the-first-deploy), or, for a server that you just adopted, [without a copy](#without-a-copy). |
| `SERVER_NOT_ACCEPTED` | Run `xraykeeper server adopt --accept <server>`: it shows the differences and asks. |
| `SERVER_TOO_OLD` | The server has version 1.x. [Move it](upgrades.md#move-from-ovpn-1x) from the computer that manages it. Do not install over it. |
| `SERVER_ADOPT_CONFLICT` | Make both sides equal, or adopt the server into another workspace with `--data-dir <folder>`. |
| `WORKSPACE_NEWER` | A newer XrayKeeper made the file. Update XrayKeeper on this computer. |

## File format

This is version 1 of the format. All numbers are big-endian.

| Bytes | Content |
|---|---|
| 0–15 | `XRAYKEEPER-COPY` and a line feed |
| 16–17 | version of the format: 1 |
| 18–21 | Argon2id: passes |
| 22–25 | Argon2id: memory in KiB |
| 26 | Argon2id: threads |
| 27–42 | salt, 16 random bytes |
| 43– | encrypted parts |

The key has 32 bytes: Argon2id of the password (UTF-8) with the salt and the costs above. New files use 3 passes, 256 MiB and 4 threads. A program must refuse more than 16 passes, 1 GiB or 16 threads.

Each part is encrypted with ChaCha20-Poly1305 and ends with its tag of 16 bytes. The additional data of every part are bytes 0–42. The nonce has 12 bytes: the number of the part in 11 bytes, then 1 for the last part and 0 for all others.

- Part 0 has no content, only the tag. If it does not open, the password is wrong.
- Parts 1, 2 and so on hold 65536 bytes of content each. The last part can be shorter. The file ends after it.

The content is a `tar.gz`. The first file is `manifest.json`: the time of the copy, the version of XrayKeeper, and for each server the name of its SSH key in the archive or its path on the old computer. Then follow `xraykeeper.db`, `observations/history.db`, `secret.key`, `known_hosts`, and the folders `ssh`, `secrets` and `delivery`. A program must refuse all other names, links, and files that end too early.
