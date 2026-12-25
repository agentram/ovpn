# Upgrade fixture: state from Core 1.11.2

Synthetic state created with the CLI built from release commit `033c525` (1.11.2),
using only documentation addresses and `example.test` names:

```sh
ovpn --dry-run server add --name edge --host 192.0.2.10 --domain vpn.example.test \
  --ssh-user root --ssh-identity /home/operator/.ssh/id_ed25519 \
  --ssh-known-hosts /home/operator/.ssh/known_hosts
ovpn --dry-run server profile enable edge vless-xhttp-plain
ovpn --dry-run server profile switch edge vless-tcp-tls-selfsni-web
ovpn --dry-run user add --username alice --email alice@example.test --uuid 11111111-1111-4111-8111-111111111111
ovpn --dry-run user add --username bob --email bob@example.test --uuid 22222222-2222-4222-8222-222222222222 \
  --expiry 2099-12-31 --quota-bytes 107374182400
ovpn --dry-run user add --username carol --email carol@example.test --uuid 33333333-3333-4333-8333-333333333333
ovpn --dry-run user disable --username carol
```

1.11.2 generates the VLESS Encryption pair on the server, so the
`vless-xhttp-vlessenc` profile and a pair from `xray vlessenc` (Xray 26.7.28)
were stored in the same columns that 1.11.2 writes; `last_deploy_at` marks the
server as deployed.

- `ovpn-state.sql` — `sqlite3 ovpn.db .dump` of that state.
- `xray-config.json` — config rendered by the 1.11.2 deploy path from that state.
- `links.txt` — `ovpn user link --profile <profile> --username <user> --qr=false` output of 1.11.2.
- `docker-compose.yml`, `nginx.conf` — runtime files rendered by the 1.13.4 deploy path from
  that state, before optional subscription delivery existed.

The project was called OVPN then. File names, service names, paths and link labels in
the last three items were changed to the new name; nothing else in them differs.

All keys here are synthetic test values. Do not regenerate these files with a newer
release: the test compares current behaviour against 1.11.2 output.
