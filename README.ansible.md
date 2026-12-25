# Host setup with Ansible

Use these playbooks to prepare and harden a production host before you install XrayKeeper on it. They are optional: `xraykeeper server init` can install Docker on a clean host by itself.

You need Ansible on your computer and SSH access to the host.

## Responsibility split

- Ansible: host bootstrap and security baseline
- `xraykeeper` CLI: VPN runtime, users, monitoring, and backup/restore commands

This split also applies to `proxy` hosts used for HA. A proxy host is prepared by Ansible like a regular VPN host, then configured as `--role proxy` by `xraykeeper`.

## Supported targets

- Debian `12+` (including `13+`)
- Ubuntu `22.04+` (including `24.04+`)

## Safety defaults

- Root SSH is allowed by default.
- SSH remains on port `22` in the recommended flow.
- Firewall automation is enabled by default for clean xraykeeper-only hosts.
- Unattended upgrades install security updates only by default.
- Normal Ubuntu updates, Docker updates, and reboots remain manual maintenance tasks.
- Journald disk limits are enforced (`200M` system, `100M` runtime).
- Swapfile is enabled by default (`2GB`, `vm.swappiness=10`).

## Minimal bootstrap runbook

### 1. Configure inventory

Start from the checked-in example inventory, then keep your real inventory private:

```bash
mkdir -p ansible/inventories/production
cp -R ansible/inventories/example/. ansible/inventories/production/
```

Example inventory shape:

```yaml
all:
  children:
    vpn_servers:
      hosts:
        <vpn-host-fqdn>:
          ansible_host: <vpn-server-ip>
          ansible_user: root
          ansible_port: 22
    proxy_servers:
      hosts:
        <proxy-host-fqdn>:
          ansible_host: <proxy-server-ip>
          ansible_user: root
          ansible_port: 22
```

Example host vars:

```yaml
xraykeeper_harden_ssh: true
xraykeeper_ssh_permit_root_login: true
xraykeeper_ssh_password_auth: false
xraykeeper_manage_firewall: true

# Clean-server optimization defaults.
xraykeeper_enable_swapfile: true
xraykeeper_swapfile_size_mb: 2048
xraykeeper_swapfile_swappiness: 10
xraykeeper_journald_system_max_use: "200M"
xraykeeper_journald_runtime_max_use: "100M"

# Optional host-level Tor exit blocking for Xray 443 only (default off).
xraykeeper_block_tor_exit_nodes: false

# Optional unattended security updates. Keep downtime-producing reboots under
# manual maintenance by default. Add host-specific package blacklists only when needed.
xraykeeper_enable_unattended_upgrades: true
xraykeeper_unattended_enable_ubuntu_updates: false
xraykeeper_unattended_auto_reboot: false
xraykeeper_unattended_package_blacklist: []
```

Before you change a host that is already in use, look at its open ports and containers:

```bash
ssh root@<server-ip> 'sudo ss -lntup'
ssh root@<server-ip> 'sudo docker ps --format "table {{.Names}}\t{{.Status}}\t{{.Ports}}"'
```

### 2. Validate and apply bootstrap

```bash
cd ansible
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/example/hosts.yml playbooks/bootstrap.yml --syntax-check
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/bootstrap.yml --limit <host> --check --diff
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/bootstrap.yml --limit <host>
```

For a host that already runs XrayKeeper, use [host maintenance](docs/upgrades.md#host-update-runbook-ansible) instead.

### 3. Optional: apply security playbook

```bash
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/example/hosts.yml playbooks/security.yml --syntax-check
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/security.yml --limit <host> --check --diff
ANSIBLE_CONFIG=ansible.cfg ansible-playbook -i inventories/production/hosts.yml playbooks/security.yml --limit <host>
```

Optional Tor exit-node blocking profile (host layer, fail-open, daily refresh):

```yaml
xraykeeper_block_tor_exit_nodes: true
xraykeeper_tor_exit_block_port: 443
xraykeeper_tor_exit_list_url: "https://check.torproject.org/torbulkexitlist"
xraykeeper_tor_update_schedule: "daily"
```

Validation commands:

```bash
ssh -p 22 root@<server-ip> 'echo ok'
ssh -p 22 root@<server-ip> 'sudo ss -lntup'
ssh -p 22 root@<server-ip> 'sudo docker ps --format "table {{.Names}}\t{{.Status}}\t{{.Ports}}"'
```

If you temporarily keep a non-xraykeeper service, add only a host-specific firewall exception:

```yaml
xraykeeper_firewall_extra_tcp_ports:
  - 10050
```

Unattended upgrades policy:

- security and ESM security updates are automatic when `xraykeeper_enable_unattended_upgrades=true`
- normal Ubuntu `-updates` are manual unless `xraykeeper_unattended_enable_ubuntu_updates=true`
- Docker repository packages are manual maintenance by default
- automatic reboot is disabled unless `xraykeeper_unattended_auto_reboot=true`
- host-specific package blacklists can be set with `xraykeeper_unattended_package_blacklist`

Manual maintenance window:

```bash
apt update
apt list --upgradable
apt full-upgrade
reboot
```

## Install XrayKeeper on the host

- VPN server: continue with [step 3 of the quick start](README.md#3-install-the-server).
- Entry server for high availability: follow the [HA rollout](docs/ha.md#step-by-step-rollout). Attach and deploy a backend before you initialize the entry server.

Default `xraykeeper-agent` host bind is `127.0.0.1:19000`. If that loopback port is occupied:

```bash
export XRAYKEEPER_AGENT_HOST_PORT=19001
./xraykeeper deploy <server>
```

## Cleanup boundary

- `xraykeeper server cleanup` removes runtime artifacts only.
- Host-level packages and security policies remain Ansible-owned.

## Related docs

- [Security model](docs/security.md)
- [Upgrades, backup and recovery](docs/upgrades.md)
- [All documentation](docs/README.md)
