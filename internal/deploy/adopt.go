package deploy

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"strings"

	"xraykeeper/internal/subscription"
)

// Installation is what a server knows about its own XrayKeeper. It holds secrets.
type Installation struct {
	Config []byte // xray/config.json
	Env    []byte // .env
	Link   []byte // the link settings of the Telegram bot; empty when there are none
	Users  []byte // the answer of the agent to /users/status; empty when it does not answer
	// Change is the record of the last change; empty on a server of version 2.1 or older. It is read
	// before everything else, so a change made in between has an ID that nobody saved.
	Change []byte
	// BotToken and AdminToken are the tokens of the Telegram bot.
	BotToken, AdminToken []byte
	// HAProxy is set on an entry server, Delivery on a server that delivers subscriptions.
	HAProxy, Delivery bool
	// DeliveryOrigin is the line of the compose file with the public address of the subscriptions.
	DeliveryOrigin []byte
}

// ErrNotInstalled means that a server has no complete installation.
var ErrNotInstalled = errors.New("XrayKeeper is not installed there")

// ErrOldInstallation means that a server still runs a version before 2.0, when XrayKeeper was OVPN.
var ErrOldInstallation = errors.New("OVPN 1.x is installed there, the version before XrayKeeper 2.0")

// MaxInstallationBytes is far more than the answer of a server with thousands of users.
const MaxInstallationBytes = 32 << 20

// oldRemoteDir is where versions before 2.0 are.
const oldRemoteDir = "/opt/ovpn"

// ReadInstallationCommand prints the Installation of a server. It changes nothing there. Every part is
// one line, so a cut answer is noticed.
func ReadInstallationCommand() string {
	return "sudo -n sh -c " + shellQuote(readInstallationScript(RemoteDir, oldRemoteDir))
}

func readInstallationScript(dir, oldDir string) string {
	changeFile := path.Base(RemoteChangeFile)
	return fmt.Sprintf(`d=%s
if [ ! -e "$d/docker-compose.yml" ] || [ ! -e "$d/xray/config.json" ]; then
  if [ -e "%s/docker-compose.yml" ]; then echo old; else echo none; fi
  exit 0
fi
put() { printf '%%s ' "$1"; base64 | tr -d '\n'; echo; }
if [ -e "$d/%s" ]; then head -c 200 "$d/%s" | put change; fi
put config < "$d/xray/config.json"
if [ -e "$d/.env" ]; then put env < "$d/.env"; fi
if [ -e "$d/monitoring/telegram-bot/link-config.json" ]; then put link < "$d/monitoring/telegram-bot/link-config.json"; fi
for name in bot admin; do
  if [ -s "$d/monitoring/secrets/telegram_${name}_token" ]; then head -n 1 "$d/monitoring/secrets/telegram_${name}_token" | put "$name"; fi
done
if [ -e "$d/haproxy/haproxy.cfg" ]; then echo haproxy; fi
if grep -q '^  xraykeeper-delivery:' "$d/docker-compose.yml"; then
  echo delivery
  { grep '^ *%s:' "$d/docker-compose.yml" || true; } | head -n 1 | put origin
fi
token=$(sed -n 's/^XRAYKEEPER_AGENT_TOKEN=//p' "$d/.env" 2>/dev/null | head -n 1)
port=$(sed -n 's/^XRAYKEEPER_AGENT_HOST_PORT=//p' "$d/.env" 2>/dev/null | head -n 1)
curl --max-time 20 -fsS -H "Authorization: Bearer $token" "http://127.0.0.1:${port:-19000}/users/status" 2>/dev/null | put users
echo end`, dir, oldDir, changeFile, changeFile, subscription.PublicOriginEnv)
}

// ParseInstallation reads the output of ReadInstallationCommand. Its errors never quote the output.
func ParseInstallation(out string) (*Installation, error) {
	in := &Installation{}
	parts := map[string]*[]byte{"config": &in.Config, "env": &in.Env, "link": &in.Link, "users": &in.Users, "change": &in.Change, "bot": &in.BotToken, "admin": &in.AdminToken, "origin": &in.DeliveryOrigin}
	complete := false
	for _, line := range strings.Split(out, "\n") {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch name {
		case "none":
			return nil, ErrNotInstalled
		case "old":
			return nil, ErrOldInstallation
		case "haproxy":
			in.HAProxy = true
		case "delivery":
			in.Delivery = true
		case "end":
			complete = true
		default:
			part := parts[name]
			if part == nil {
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(value)
			if err != nil {
				return nil, errors.New("the answer of the server is damaged")
			}
			*part = raw
		}
	}
	if !complete || len(in.Config) == 0 || len(in.Env) == 0 {
		return nil, errors.New("the answer of the server is not complete")
	}
	return in, nil
}
