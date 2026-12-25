package deploy

import (
	"fmt"
	"strings"
)

// Presence tells how much of XrayKeeper a host has. Only PresenceAbsent proves that nothing of XrayKeeper
// ran there; every other value, also an unexpected one, must be treated as an existing install.
type Presence string

const (
	// PresenceAbsent: no containers, volumes, backups or runtime files. The runtime directory may
	// exist with what the host preparation (Ansible) puts there before the first install.
	PresenceAbsent Presence = "absent"
	// PresencePresent: the runtime directory has files of an install, complete or not.
	PresencePresent Presence = "present"
	// PresencePartial: no runtime files, but containers, volumes or backups are left.
	PresencePartial Presence = "partial"
	// PresenceUnknown: the host could not be examined, for example because Docker does not answer.
	PresenceUnknown Presence = "unknown"
)

// agentVolumeDir holds the traffic counters and stays on disk when Docker itself is removed.
const agentVolumeDir = "/var/lib/docker/volumes/xraykeeper_xraykeeper-agent-data"

// PresenceCommand prints the Presence of the host. It changes nothing.
func PresenceCommand() string {
	return presenceCommand(RemoteDir, RemoteBackupDir, agentVolumeDir)
}

// ParsePresence reads the output of PresenceCommand. Anything unexpected is unknown.
func ParsePresence(out string) Presence {
	switch p := Presence(strings.TrimSpace(out)); p {
	case PresenceAbsent, PresencePresent, PresencePartial:
		return p
	}
	return PresenceUnknown
}

func presenceCommand(dir, backups, volume string) string {
	// One root shell runs every check: a refused sudo then cannot look like a missing file.
	script := fmt.Sprintf(`d=%s
b=%s
v=%s
if [ -L "$d" ] || { [ -e "$d" ] && [ ! -d "$d" ]; }; then echo present; exit 0; fi
if [ -d "$d" ]; then
  files=$(ls -A "$d") || { echo unknown; exit 0; }
  for f in $files; do
    case "$f" in
      .env|xray|agent|certs|camouflage-site|docker-compose.base.yml) ;;
      *) echo present; exit 0 ;;
    esac
  done
  if [ -e "$d/agent/xraykeeper-agent" ]; then echo present; exit 0; fi
fi
if [ -e "$v" ]; then echo partial; exit 0; fi
if [ -e "$b" ]; then
  files=$(ls -A "$b") || { echo unknown; exit 0; }
  if [ -n "$files" ]; then echo partial; exit 0; fi
fi
if command -v docker >/dev/null 2>&1; then
  names=$(docker ps -a --format "{{.Names}}" 2>/dev/null) || { echo unknown; exit 0; }
  volumes=$(docker volume ls -q --filter label=com.docker.compose.project=xraykeeper 2>/dev/null) || { echo unknown; exit 0; }
  if [ -n "$volumes" ] || printf "%%s\n" "$names" | grep -q "^xraykeeper-"; then echo partial; exit 0; fi
fi
echo absent`, dir, backups, volume)
	return "sudo -n sh -c " + shellQuote(script) + " || echo unknown"
}

// OwnerCommand prints "none" where nothing was installed yet, also when the host preparation (Ansible)
// left its own files. For an installation it prints the SHA-256 of the REALITY private key and of the
// agent token, which tell whose it is. The values themselves stay on the server.
func OwnerCommand() string { return ownerCommand(RemoteDir) }

func ownerCommand(dir string) string {
	script := fmt.Sprintf(`d=%s
if [ ! -e "$d/docker-compose.yml" ] || [ ! -e "$d/xray/config.json" ]; then echo none; exit 0; fi
key=$(sed -n 's/.*"privateKey": *"\([^"]*\)".*/\1/p' "$d/xray/config.json" | head -n 1)
token=$(sed -n 's/^XRAYKEEPER_AGENT_TOKEN=//p' "$d/.env" 2>/dev/null | head -n 1)
for v in "$key" "$token"; do
  if [ -n "$v" ]; then printf %%s "$v" | sha256sum | cut -c 1-64; fi
done
echo installed`, dir)
	return "sudo -n sh -c " + shellQuote(script)
}
