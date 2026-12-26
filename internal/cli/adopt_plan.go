package cli

import (
	"cmp"
	"crypto/ecdh"
	"crypto/mlkem"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/stats"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/subscription"
	"xraykeeper/internal/xraycfg"
)

// adoptPlan is a server as its own installation describes it. No text in it holds a secret value.
type adoptPlan struct {
	server model.Server
	users  []*model.User
	token  string
	// settings are the deploy settings that the server uses, without values that a deploy refuses.
	settings map[string]string
	// change is the ID of the last change of the server; empty when it has none.
	change string
	// status is what the agent says about each user, by email.
	status map[string]model.UserAccessStatus
	// conflicts stop the command: the server does not fit the other servers of this workspace.
	conflicts []string
	// differences are what the next deploy would change on a server.
	differences []string
	// lost is what the server does not know.
	lost []string
	// newReality is set when the server has no REALITY key, because it does not use REALITY.
	newReality bool
	// placeholder is set when the REALITY key was made up here and is not the one of the lost workspace.
	placeholder bool
	// realityFor are servers with such a key that get the real one of this server.
	realityFor []int64
}

// adoptedClient is a user in the configuration, with all settings.
type adoptedClient struct {
	id       string
	settings any
}

// The values of a server that reach a shell, a path or a link have a strict form. A server that
// somebody else controls must not reach the others through this workspace.
var (
	adoptedVersionForm  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	adoptedAddressForm  = regexp.MustCompile(`^[\p{L}\p{M}\p{N}._:\[\]-]{1,255}$`)
	adoptedKeyForm      = regexp.MustCompile(`^[A-Za-z0-9+/_=-]{1,64}$`)
	adoptedShortIDsForm = regexp.MustCompile(`^[0-9a-fA-F]{0,16}(,[0-9a-fA-F]{0,16})*$`)
	adoptedChangeForm   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	adoptedUserIDForm   = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
)

// printable reports whether a name from a server can be shown. Characters that turn or hide text do not
// pass, except the two joiners that Persian names and emoji need.
func printable(value string) bool {
	return !strings.ContainsFunc(value, func(r rune) bool {
		return !unicode.IsPrint(r) && r != '\u200c' && r != '\u200d' || r == unicode.ReplacementChar
	})
}

// adoptedConfig is the part of an Xray configuration that adopt reads.
type adoptedConfig struct {
	Inbounds []struct {
		Tag      string `json:"tag"`
		Settings struct {
			Clients    []json.RawMessage `json:"clients"`
			Decryption string            `json:"decryption"`
		} `json:"settings"`
		StreamSettings struct {
			Reality *struct {
				Target      string   `json:"target"`
				Dest        string   `json:"dest"`
				ServerNames []string `json:"serverNames"`
				PrivateKey  string   `json:"privateKey"`
				ShortIDs    []string `json:"shortIds"`
				MinVersion  string   `json:"minClientVer"`
			} `json:"realitySettings"`
		} `json:"streamSettings"`
	} `json:"inbounds"`
	Outbounds []struct {
		Tag string `json:"tag"`
	} `json:"outbounds"`
}

type linkSettings struct {
	Address    string `json:"address"`
	ServerName string `json:"server_name"`
	PublicKey  string `json:"public_key"`
	ShortID    string `json:"short_id"`
}

func parseAdoptedConfig(raw []byte) (adoptedConfig, error) {
	var config adoptedConfig
	if json.Unmarshal(raw, &config) != nil {
		return config, errors.New("the configuration on the server is not readable")
	}
	return config, nil
}

// clients returns the people in each inbound by email.
func (c adoptedConfig) clients() (map[string]map[string]adoptedClient, error) {
	all := map[string]map[string]adoptedClient{}
	for _, inbound := range c.Inbounds {
		if _, ok := model.TransportProfileByInboundTag(inbound.Tag); !ok {
			continue
		}
		if all[inbound.Tag] == nil {
			all[inbound.Tag] = map[string]adoptedClient{}
		}
		for _, raw := range inbound.Settings.Clients {
			// Hysteria2 calls the key of a user "auth".
			var client struct{ ID, Auth, Email string }
			var settings any
			if json.Unmarshal(raw, &client) != nil || json.Unmarshal(raw, &settings) != nil {
				return nil, errors.New("the configuration on the server is not readable")
			}
			if _, twice := all[inbound.Tag][client.Email]; twice {
				return nil, fmt.Errorf("the configuration on the server has the user %q twice; repair it before", client.Email)
			}
			all[inbound.Tag][client.Email] = adoptedClient{cmp.Or(client.ID, client.Auth), settings}
		}
	}
	return all, nil
}

func parseServerEnv(raw []byte) map[string]string {
	values := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(name, "#") {
			values[name] = value
		}
	}
	return values
}

// planAdoption reads the installation of a server. base holds its name, address and SSH access, and the
// domain when the operator gave one.
func planAdoption(found *deploy.Installation, base model.Server) (*adoptPlan, error) {
	config, err := parseAdoptedConfig(found.Config)
	if err != nil {
		return nil, err
	}
	for _, outbound := range config.Outbounds {
		found.HAProxy = found.HAProxy || outbound.Tag == "foreign-pool"
	}
	if found.HAProxy {
		return nil, fmt.Errorf("%s is the entry server of an HA pool. Only a VPN server without a pool can be adopted; restore a copy of the workspace, or install the pool again", base.Host)
	}
	env := parseServerEnv(found.Env)
	p := &adoptPlan{server: base, token: env["XRAYKEEPER_AGENT_TOKEN"], change: changeID(string(found.Change)), status: map[string]model.UserAccessStatus{}}
	srv := &p.server
	srv.Role = model.ServerRoleVPN
	_, version, _ := strings.Cut(path.Base(env["XRAY_IMAGE"]), ":")
	version, _, _ = strings.Cut(version, "@")
	srv.XrayVersion = normalizeXrayVersionTag(version)

	var link linkSettings
	if len(found.Link) > 0 && json.Unmarshal(found.Link, &link) != nil {
		return nil, errors.New("the link settings on the server are not readable")
	}
	for _, value := range []struct {
		name, text string
		form       *regexp.Regexp
	}{
		{"record of the last change", p.change, adoptedChangeForm},
		{"version of Xray", srv.XrayVersion, adoptedVersionForm},
		{"domain", link.Address, adoptedAddressForm},
		{"REALITY server name", link.ServerName, adoptedAddressForm},
	} {
		if err := checkAdopted(value.name, value.text, value.form); err != nil {
			return nil, err
		}
	}
	// The operator can have chosen the token, so everything that a deploy accepts is right.
	if len(p.token) > 256 || !printable(p.token) || deploy.CheckEnvValue("XRAYKEEPER_AGENT_TOKEN", p.token) != nil {
		return nil, errors.New("the agent token on the server is too long or has characters that a deploy refuses, so nothing was saved. Set another XRAYKEEPER_AGENT_TOKEN in /opt/xraykeeper/.env there, restart the services, and repeat")
	}
	srv.Domain = cmp.Or(srv.Domain, link.Address, srv.Host)
	if err := p.readKeys(config, link); err != nil {
		return nil, err
	}
	if err := p.readUsers(config, found.Users); err != nil {
		return nil, err
	}
	if err := p.readSettings(found, env); err != nil {
		return nil, err
	}
	if found.Delivery {
		p.differ("subscriptions: a deploy stops their delivery from this server%s, and the links and setup codes that people have stop getting updates", deliveredAt(found.DeliveryOrigin))
	}
	p.lost = append(p.lost,
		"changes that were saved on the old computer and never reached this server",
		"notes and tags of users",
		"links to subscriptions and setup codes: only their checksums are on the server. Issue them again",
		"the place of the server in subscriptions, with its label: `xraykeeper server subscription <server>`, then a deploy",
		"the country of the server if you chose it",
		"XRAYKEEPER_* variables of the old computer that are not settings of a server")
	return p, nil
}

// readSettings takes the deploy settings of the server. A value that a deploy would refuse is left out,
// and the comparison then names what the deploy changes.
func (p *adoptPlan) readSettings(found *deploy.Installation, env map[string]string) error {
	values := maps.Clone(env)
	values["BOT_TOKEN"], values["ADMIN_TOKEN"] = strings.TrimSpace(string(found.BotToken)), strings.TrimSpace(string(found.AdminToken))
	settings, err := settingsFrom(values, found.Config)
	if err != nil {
		return fmt.Errorf("read the settings of %s: %w", p.server.Host, err)
	}
	var refused []string
	for _, name := range sortedKeys(settings) {
		one := deploySettings{saved: map[string]string{name: settings[name]}}
		if !printable(settings[name]) || deploy.CheckEnvValue(name, settings[name]) != nil || one.check() != nil {
			delete(settings, name)
			refused = append(refused, name)
		}
	}
	p.settings = settings
	if len(refused) > 0 {
		p.lost = append(p.lost, "settings with a value that cannot be saved: "+strings.Join(refused, ", ")+". Set them again with `xraykeeper server set-settings`")
	}
	return nil
}

// deliveredAt names the public address of the subscriptions, when the compose file has a good one.
func deliveredAt(line []byte) string {
	_, value, _ := strings.Cut(string(line), ":")
	origin, err := subscription.ParsePublicOrigin(strings.Trim(strings.TrimSpace(value), `"`))
	if err != nil {
		return ""
	}
	return " at " + origin
}

func (p *adoptPlan) differ(format string, args ...any) {
	p.differences = append(p.differences, fmt.Sprintf(format, args...))
}

// checkAdopted refuses a value that is set and has another form. The error never holds the value.
func checkAdopted(name, value string, form *regexp.Regexp) error {
	if value == "" || form.MatchString(value) {
		return nil
	}
	return fmt.Errorf("the %s on the server has a form that XrayKeeper never writes, so nothing was saved. Find out who changed it before you use this server", name)
}

// readKeys finds the connection methods with their keys.
func (p *adoptPlan) readKeys(config adoptedConfig, link linkSettings) error {
	srv := &p.server
	var profiles []string
	for _, inbound := range config.Inbounds {
		profile, ok := model.TransportProfileByInboundTag(inbound.Tag)
		if !ok {
			continue
		}
		profiles = append(profiles, profile.Name)
		if reality := inbound.StreamSettings.Reality; reality != nil && srv.RealityPrivateKey == "" {
			public, err := realityPublicKey(reality.PrivateKey)
			if err != nil {
				return err
			}
			srv.RealityPrivateKey, srv.RealityPublicKey = reality.PrivateKey, public
			srv.RealityShortIDs = strings.Join(reality.ShortIDs, ",")
			srv.RealityTarget = cmp.Or(reality.Target, reality.Dest)
			srv.RealityMinClientVersion = reality.MinVersion
			if len(reality.ServerNames) > 0 {
				srv.RealityServerName = reality.ServerNames[0]
			}
			if model.ValidateRealityMinClientVersion(srv.RealityMinClientVersion) != nil {
				return errors.New("the REALITY client version on the server is not readable")
			}
			if err := cmp.Or(
				checkAdopted("REALITY key", srv.RealityPrivateKey, adoptedKeyForm),
				checkAdopted("list of REALITY short IDs", srv.RealityShortIDs, adoptedShortIDsForm),
				checkAdopted("REALITY target", srv.RealityTarget, adoptedAddressForm),
				checkAdopted("REALITY server name", srv.RealityServerName, adoptedAddressForm)); err != nil {
				return err
			}
		}
		if profile.Name == model.TransportProfileVLESSEncXHTTP {
			client, err := vlessClientEncryption(inbound.Settings.Decryption)
			if err != nil {
				return err
			}
			srv.VLESSServerDecryption, srv.VLESSClientEncryption = inbound.Settings.Decryption, client
		}
	}
	if len(profiles) == 0 {
		return errors.New("the configuration on the server has no connection method of XrayKeeper")
	}
	srv.PrimaryProfile = model.ClientOrderedProfiles(profiles)[0]
	srv.EnabledProfiles = strings.Join(profiles, ",")
	if len(profiles) > 1 {
		p.lost = append(p.lost, fmt.Sprintf("which connection method is the default one: it is set to %s", srv.PrimaryProfile))
	}
	if srv.RealityPrivateKey == "" {
		// The configuration has the REALITY key only while REALITY is on. Nobody connects with it now.
		private, public, err := generateX25519Pair()
		if err != nil {
			return err
		}
		srv.RealityPrivateKey, srv.RealityPublicKey, srv.RealityShortIDs = private, public, randomShortID()
		srv.RealityServerName = cmp.Or(link.ServerName, defaults.DefaultRealityServerName)
		srv.RealityTarget = defaults.DefaultRealityTarget
		p.newReality, p.placeholder = true, true
		if srv.IsTransportProfileEnabled(model.TransportProfileXHTTPTLS) {
			p.lost = append(p.lost, "links for "+model.TransportProfileXHTTPTLS+": their secret path comes from the lost REALITY key. After a deploy people need new ones")
		}
		p.lost = append(p.lost, "the REALITY key: this server does not use REALITY. It gets the key of this workspace, or a new one until you adopt a server that has the key")
	}
	return nil
}

func realityPublicKey(private string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(xraycfg.NormalizeRealityKey(private))
	if err == nil {
		var key *ecdh.PrivateKey
		if key, err = ecdh.X25519().NewPrivateKey(raw); err == nil {
			return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), nil
		}
	}
	return "", errors.New("the REALITY key on the server is not readable")
}

// vlessClientEncryption computes the half of a VLESS Encryption pair that links need from the half that
// the server has, as `xray vlessenc` does.
func vlessClientEncryption(decryption string) (string, error) {
	seed, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(decryption), model.VLESSEncryptionServerPrefix))
	if err == nil && model.IsValidVLESSEncryptionServerValue(decryption) {
		var key *mlkem.DecapsulationKey768
		if key, err = mlkem.NewDecapsulationKey768(seed); err == nil {
			return model.VLESSEncryptionClientPrefix + base64.RawURLEncoding.EncodeToString(key.EncapsulationKey().Bytes()), nil
		}
	}
	return "", errors.New("the VLESS Encryption key on the server has a form that this version does not know, so links for it cannot be made")
}

// readUsers takes the users from the agent. It knows also those without access, whom the configuration
// leaves out.
func (p *adoptPlan) readUsers(config adoptedConfig, raw []byte) error {
	var answer model.UserStatusResponse
	if len(raw) == 0 || json.Unmarshal(raw, &answer) != nil {
		return errors.New("xraykeeper-agent does not answer on the server. Only it knows limits, end dates and who has no access, so nothing was saved. Look at `sudo docker ps` and `sudo docker logs xraykeeper-agent` there")
	}
	inbounds, err := config.clients()
	if err != nil {
		return err
	}
	live := map[string]adoptedClient{}
	for _, clients := range inbounds {
		for email, client := range clients {
			if email == proxyServiceEmail() {
				return fmt.Errorf("%s belongs to an HA pool. Only a VPN server without a pool can be adopted; restore a copy of the workspace, or detach it on the computer that manages the pool", p.server.Host)
			}
			if known, ok := live[email]; ok && known.id != client.id {
				return errors.New("the configuration on the server has a user with two keys; repair it before")
			}
			live[email] = client
		}
	}
	var unlimited []string
	for _, status := range answer.Users {
		p.status[status.Email] = status
		u := &model.User{Username: status.Username, UUID: status.UUID, Email: status.Email, Enabled: status.Enabled, ExpiryDate: cloneTimePtr(status.ExpiryAt), QuotaEnabled: true}
		if status.QuotaPolicyKnown {
			u.QuotaEnabled = status.QuotaEnabled
			if limit := status.Window30DQuotaByte; limit != stats.DefaultWindow30DQuotaBytes {
				u.TrafficLimitByte = &limit
			}
			u.QuotaBlocked, u.QuotaBlockedAt = status.BlockedByQuota, status.BlockedAt
		} else if !effectiveUserEnabled(*u) {
			unlimited = append(unlimited, u.Username)
		}
		if client, ok := live[u.Email]; ok && client.id != u.UUID {
			u.UUID = client.id
			p.differ("user %s: the configuration and the agent have different keys; the one of the configuration is kept", u.Username)
		}
		p.users = append(p.users, u)
	}
	for _, email := range slices.Sorted(maps.Keys(live)) {
		if _, ok := p.status[email]; ok {
			continue
		}
		name := strings.TrimSuffix(email, strings.TrimPrefix(defaultUserEmail("x"), "x"))
		p.users = append(p.users, &model.User{Username: name, UUID: live[email].id, Email: email, Enabled: true, QuotaEnabled: true})
	}
	slices.SortFunc(p.users, func(a, b *model.User) int { return strings.Compare(a.Username, b.Username) })
	if len(unlimited) > 0 {
		slices.Sort(unlimited)
		p.lost = append(p.lost, "traffic limits of users without access: "+strings.Join(unlimited, ", ")+". They get the default limit if you give them access again")
	}
	for i, u := range p.users {
		if !printable(u.Username + u.Email) {
			return fmt.Errorf("user %q on the server has characters that are not allowed in a name", u.Username)
		}
		if !adoptedUserIDForm.MatchString(u.UUID) {
			return fmt.Errorf("the key of user %q on the server is not a UUID", u.Username)
		}
		check := *u
		check.ServerID = 1
		if err := check.Validate(); err != nil {
			return fmt.Errorf("user %q on the server: %w", u.Username, err)
		}
		if i > 0 && p.users[i-1].Username == u.Username {
			return fmt.Errorf("the server has two users with the name %q; repair that before", u.Username)
		}
	}
	return nil
}

// compare checks the server against the others of this workspace. Users, keys and the agent token are
// the same on all servers of one workspace.
func (p *adoptPlan) compare(a *App) error {
	servers, err := a.store.ListServers(a.ctx)
	if err != nil {
		return err
	}
	conflict := func(format string, args ...any) { p.conflicts = append(p.conflicts, fmt.Sprintf(format, args...)) }
	if p.token != "" {
		if own := strings.TrimSpace(os.Getenv("XRAYKEEPER_AGENT_TOKEN")); own != "" && own != p.token {
			conflict("the agent token differs from the variable XRAYKEEPER_AGENT_TOKEN")
		} else if own == "" && len(servers) > 0 {
			saved, err := readOptionalFile(filepath.Join(a.dataDir, "secrets", agentTokenFileName))
			if err != nil {
				return err
			}
			if own = strings.TrimSpace(string(saved)); own != "" && own != p.token {
				conflict("the agent token differs from the one of this workspace")
			}
		}
	}
	srv := &p.server
	var waiting []model.Server
	for _, peer := range servers {
		differences, err := a.store.AdoptDifferences(a.ctx, peer.ID)
		if err != nil {
			return err
		}
		used := peer.Enabled || len(differences) > 0
		if len(differences) > 0 {
			waiting = append(waiting, peer)
		}
		if !peer.IsVPN() {
			continue
		}
		placeholder, err := a.store.HasPlaceholderReality(a.ctx, peer.ID)
		if err != nil {
			return err
		}
		// Nobody connects with a key that was made up, as long as the server does not use REALITY.
		placeholder = placeholder && !usesRealityTarget(peer)
		var names []string
		same := func(name, one, two string) {
			if strings.TrimSpace(one) != strings.TrimSpace(two) {
				names = append(names, name)
			}
		}
		switch {
		case placeholder && !p.placeholder:
			p.realityFor = append(p.realityFor, peer.ID)
		case used:
			if p.newReality {
				srv.RealityPrivateKey, srv.RealityPublicKey, srv.RealityShortIDs = peer.RealityPrivateKey, peer.RealityPublicKey, peer.RealityShortIDs
				p.placeholder = placeholder
			}
			same("REALITY key", xraycfg.NormalizeRealityKey(srv.RealityPrivateKey), xraycfg.NormalizeRealityKey(peer.RealityPrivateKey))
			same("REALITY short IDs", srv.RealityShortIDs, peer.RealityShortIDs)
		}
		// A deploy checks this key on all servers, also on those out of use.
		if srv.VLESSServerDecryption == "" {
			srv.VLESSServerDecryption, srv.VLESSClientEncryption = peer.VLESSServerDecryption, peer.VLESSClientEncryption
		} else if peer.VLESSServerDecryption != "" {
			same("VLESS Encryption key", srv.VLESSServerDecryption, peer.VLESSServerDecryption)
		}
		if len(names) > 0 {
			conflict("server %s has another %s", peer.Name, strings.Join(names, ", "))
		} else if used && !slices.Contains(p.realityFor, peer.ID) {
			// An older version saved the same key in another spelling, and all servers must agree on it.
			srv.RealityPrivateKey, srv.RealityPublicKey = peer.RealityPrivateKey, peer.RealityPublicKey
		}
	}
	known, err := a.canonicalGlobalUsers()
	if err != nil {
		return err
	}
	// A server that waits must fit too, but only the servers in use decide what a deploy changes.
	for _, peer := range waiting {
		users, err := a.store.ListUsers(a.ctx, peer.ID)
		if err != nil {
			return err
		}
		for _, u := range users {
			if _, ok := known[u.Username]; !ok {
				known[u.Username] = u
			}
		}
	}
	p.compareUsers(known, conflict)
	return nil
}

// compareUsers finds users who are somebody else in this workspace. known are its users.
func (p *adoptPlan) compareUsers(known map[string]model.User, conflict func(string, ...any)) {
	names := slices.Sorted(maps.Keys(known))
	for _, u := range p.users {
		other, ok := known[u.Username]
		if !ok {
			for _, name := range names {
				if known[name].UUID == u.UUID {
					conflict("user %s has the key of %s in this workspace", u.Username, name)
				} else if model.SameToXray(known[name].Email, u.Email) || model.SameToXray(name, u.Username) {
					conflict("user %s has the email or the name of %s in this workspace", u.Username, name)
				}
			}
			continue
		}
		u.Notes, u.TagsCSV = other.Notes, other.TagsCSV
		for _, field := range diffGlobalIdentityFields(other, *u) {
			switch field {
			case "uuid":
				conflict("user %s has another key in this workspace", u.Username)
			case "enabled":
				conflict("user %s: access is %s on the server and %s in this workspace", u.Username, onOff(u.Enabled), onOff(other.Enabled))
			case "expiry_date":
				conflict("user %s: the end date is %s on the server and %s in this workspace", u.Username, expiryPreview(u.ExpiryDate), expiryPreview(other.ExpiryDate))
			default:
				conflict("user %s has another %s in this workspace", u.Username, field)
			}
		}
		if !p.status[u.Email].QuotaPolicyKnown {
			u.QuotaEnabled, u.TrafficLimitByte = other.QuotaEnabled, cloneInt64Ptr(other.TrafficLimitByte)
		}
	}
}

func onOff(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}

func adoptedLimit(u model.User) string {
	if !u.QuotaEnabled {
		return "off"
	}
	return formatTrafficBytes(cmp.Or(limitOf(u), stats.DefaultWindow30DQuotaBytes))
}

// save writes the plan into the workspace, all or nothing.
func (p *adoptPlan) save(a *App, hostKey string) error {
	known := filepath.Join(a.dataDir, "known_hosts")
	p.server.SSHKnownHostsFile = known
	return a.store.SaveAdopted(a.ctx, local.Adopted{Server: &p.server, Users: p.users, Differences: p.differences, Change: p.change, Settings: p.settings, PlaceholderReality: p.placeholder, RealityFor: p.realityFor, Files: func() (func(), error) {
		if err := addKnownHost(known, hostKey); err != nil {
			return nil, err
		}
		return agentTokenFile(a.dataDir, p.token)()
	}})
}

// addKnownHost saves a host key that the operator confirmed.
func addKnownHost(path, line string) error {
	saved, err := readOptionalFile(path)
	if err != nil || slices.Contains(strings.Split(string(saved), "\n"), line) {
		return err
	}
	if len(saved) > 0 && !strings.HasSuffix(string(saved), "\n") {
		line = "\n" + line
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(line + "\n")
	return errors.Join(err, file.Close())
}

// agentTokenFile saves the agent token of a server as the one of the workspace.
func agentTokenFile(dataDir, token string) func() (func(), error) {
	return func() (func(), error) {
		nothing := func() {}
		if token == "" {
			return nothing, nil
		}
		path := filepath.Join(dataDir, "secrets", agentTokenFileName)
		saved, err := readOptionalFile(path)
		if err != nil || strings.TrimSpace(string(saved)) == token {
			return nothing, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		write := func(content []byte) error {
			fresh := path + ".new"
			if err := os.WriteFile(fresh, content, 0o600); err != nil {
				return err
			}
			return os.Rename(fresh, path)
		}
		undo := func() {
			if saved == nil {
				_ = os.Remove(path)
			} else {
				_ = write(saved)
			}
		}
		return undo, write([]byte(token + "\n"))
	}
}

func readOptionalFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- a file of the workspace.
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

// access describes a user for the operator.
func (p *adoptPlan) access(u model.User) string {
	switch {
	case !u.Enabled:
		return "disabled"
	case model.IsExpiredAt(u.ExpiryDate, time.Now().UTC()):
		return "expired"
	case u.QuotaBlocked:
		return "over the limit"
	}
	return "on"
}
