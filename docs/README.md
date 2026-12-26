# XrayKeeper documentation

New here? Follow the [quick start](../README.md#quick-start). It goes from a clean server to a connected client.

## For operators

**Set up**

- [Your first server](first-server.md): choose a server and a profile, step by step, verify the download, move to another computer, uninstall
- [Host setup with Ansible](../README.ansible.md): firewall, SSH hardening and updates for a production server
- [Command guide](cli.md): servers, users, statistics and diagnostics
- [Connection profiles](transports.md): when to add a second one, client support

**Share access**

- [Client guide](clients.md) ([Russian](clients-ru.md)): what to send to the people who connect
- [Subscriptions](subscriptions.md): one link or setup code that keeps profiles up to date

**Run**

- [Troubleshooting](troubleshooting.md): start here when something does not work
- [Upgrades, backup and recovery](upgrades.md): change, roll back, restore and remove a server
- [Copy of the workspace](workspace-copy.md): one encrypted file with servers, users and keys, how to restore it, and what to do without one
- [Monitoring](monitoring.md): dashboards, alerts and the Telegram bot
- [High availability](ha.md): one entry server in front of several VPN servers
- [Traffic probes](probes.md): check real HTTPS traffic through a user's access
- [Automatic observation](observation.md): scheduled checks from your computer
- [Security model](security.md): what is open, what is stored, what is blocked

## For developers

- [Development guide](../DEVELOPMENT.md): architecture, code layout and invariants
- [Contributing](../CONTRIBUTING.md) and the [GitHub workflow](github-workflow.md)
- [Testing](testing.md)
- [CI and releases](ci.md)
- [Changelog](../CHANGELOG.md)

## Related projects

- [XrayKeeper Desk](https://github.com/agentram/xraykeeper-desk): desktop app for operators, [with a demo in the browser](https://agentram.github.io/xraykeeper/demo/)
- [XrayKeeper Tunnel](https://github.com/agentram/xraykeeper-android): phone app for Android, [with a demo](https://agentram.github.io/xraykeeper/demo/#phones)
