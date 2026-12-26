package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/stats"
	"xraykeeper/internal/store/local"
)

// adoptTarget is what a deploy from this workspace makes of a server.
type adoptTarget struct {
	server model.Server
	users  []model.User
	token  string
	// settings are the ones that this workspace keeps for the server.
	settings map[string]string
	// others are the users of the servers in use; nil when no server is in use.
	others map[string]model.User
}

// adoptTarget gives a server that is out of use the users that it gets when it is taken into use.
func (a *App) adoptTarget(srv model.Server, users []model.User, token string, settings map[string]string) (adoptTarget, error) {
	target := adoptTarget{server: srv, users: users, token: token, settings: settings}
	if a.store == nil {
		return target, nil
	}
	servers, err := a.listEnabledServers()
	if err != nil || len(servers) == 0 {
		return target, err
	}
	if target.others, err = a.canonicalUsersFromServers(servers, nil); err != nil {
		return target, err
	}
	// The checks of the store ask for a number, and a new server has none yet.
	srv.Enabled, srv.ID = false, max(srv.ID, 1)
	users = slices.Clone(users)
	for i := range users {
		users[i].ServerID = srv.ID
	}
	wanted, err := mergeCanonicalUsers(srv, users, target.others, true, extraUsersKeep)
	target.users = wanted.users
	return target, err
}

// replacedTokens names the saved tokens that differ from the ones of the server. A deploy sends a token
// only when it is marked as changed, so the acceptance marks these.
func replacedTokens(found *deploy.Installation, settings map[string]string) []string {
	var names []string
	for _, token := range []struct {
		name string
		live []byte
	}{{setAdminToken, found.AdminToken}, {setBotToken, found.BotToken}} {
		if saved := settings[token.name]; saved != "" && saved != strings.TrimSpace(string(token.live)) {
			names = append(names, token.name)
		}
	}
	return names
}

// describe lists what a deploy would change. It is the same at adopt and at the acceptance, so equal
// states give equal lists. scratch is a folder that an interrupt removes.
func (p *adoptPlan) describe(a *App, found *deploy.Installation, target adoptTarget, scratch string) error {
	p.compareTargetUsers(target)
	bundle, err := p.render(a, target, scratch)
	if err != nil {
		return err
	}
	defer deploy.CleanupBundle(bundle)
	if err := p.compareConfig(target, found.Config, bundle.ConfigRaw); err != nil {
		return err
	}
	env, err := os.ReadFile(filepath.Join(bundle.Dir, ".env"))
	if err != nil {
		return err
	}
	p.compareEnv(parseServerEnv(found.Env), parseServerEnv(env))
	// The deploy after an acceptance sends the tokens that are saved here.
	for _, name := range replacedTokens(found, target.settings) {
		p.differ("setting %s: the server has another token, and a deploy replaces it", name)
	}
	raw, err := os.ReadFile(filepath.Join(bundle.Dir, "monitoring", "telegram-bot", "link-config.json"))
	if err != nil {
		return err
	}
	var before, after linkSettings
	if err := json.Unmarshal(raw, &after); err != nil {
		return err
	}
	if len(found.Link) > 0 && json.Unmarshal(found.Link, &before) != nil {
		return errors.New("the link settings on the server are not readable")
	}
	switch {
	case before.Address == "" && after.Address == target.server.Host:
		p.differ("domain: it is not known, because the server does not have it, and a deploy sets the address %s. If links use a domain, set it with --domain", after.Address)
	case before.Address != "" && before.Address != after.Address:
		p.differ("domain: links of the server use %s, and a deploy sets %s", before.Address, after.Address)
	}
	return nil
}

func (p *adoptPlan) compareTargetUsers(target adoptTarget) {
	here := map[string]*model.User{}
	for _, u := range p.users {
		here[u.Username] = u
	}
	stays := map[string]bool{}
	for _, next := range target.users {
		stays[next.Username] = true
		u := here[next.Username]
		if u == nil {
			if effectiveUserEnabled(next) {
				p.differ("user %s: is not on this server, and a deploy gives access there", next.Username)
			}
			continue
		}
		status, known := p.status[u.Email]
		switch {
		case !known:
			p.differ("user %s: has access, but the agent does not know this user. An end date and a limit are not known, and a deploy sets the traffic limit: %s", u.Username, adoptedLimit(next))
		case !status.QuotaPolicyKnown:
			if effectiveUserEnabled(*u) && next.QuotaEnabled {
				p.differ("user %s: the server applies no traffic limit, and a deploy sets %s", u.Username, adoptedLimit(next))
			}
		case adoptedLimit(*u) != adoptedLimit(next) || u.QuotaEnabled && limitBytes(*u) != limitBytes(next):
			p.differ("user %s: the traffic limit is %s on the server and %s in this workspace, which replaces it", u.Username, adoptedLimit(*u), adoptedLimit(next))
		}
		if u.Enabled != next.Enabled {
			p.differ("user %s: access is %s on the server and %s in this workspace, which replaces it", u.Username, onOff(u.Enabled), onOff(next.Enabled))
		}
		if known && normalizeTimePtr(u.ExpiryDate) != normalizeTimePtr(next.ExpiryDate) {
			p.differ("user %s: the end date is %s on the server and %s in this workspace, which replaces it", u.Username, expiryPreview(u.ExpiryDate), expiryPreview(next.ExpiryDate))
		}
		if _, ok := target.others[u.Username]; !ok && target.others != nil && effectiveUserEnabled(next) {
			p.differ("user %s: is only on this server, and a deploy of the others gives access there too", u.Username)
		}
	}
	for _, u := range p.users {
		if !stays[u.Username] && effectiveUserEnabled(*u) {
			p.differ("user %s: is not in this workspace, and a deploy removes the access", u.Username)
		}
	}
	for _, pair := range model.UserPairs(target.users, time.Now().UTC()) {
		p.differ("users %s and %s: Xray ignores letter case and takes them for one user. A deploy is refused until you remove one of them", pair.Kept.Username, pair.Other.Username)
	}
}

func limitBytes(u model.User) int64 { return cmp.Or(limitOf(u), stats.DefaultWindow30DQuotaBytes) }

// render makes the files of the next deploy in a temporary workspace.
func (p *adoptPlan) render(a *App, target adoptTarget, scratch string) (*deploy.Bundle, error) {
	dir, err := os.MkdirTemp(scratch, "preview-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	store, err := local.Open(a.ctx, dir)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	srv := target.server
	users := make([]*model.User, len(target.users))
	for i, u := range target.users {
		users[i] = &u
	}
	quota := model.QuotaStatusResponse{}
	for _, u := range p.users {
		quota.Users = append(quota.Users, model.QuotaUserStatus{Email: u.Email, BlockedByQuota: u.QuotaBlocked, BlockedAt: u.QuotaBlockedAt})
	}
	if err := store.SaveAdopted(a.ctx, local.Adopted{Server: &srv, Users: users, Settings: target.settings, Files: agentTokenFile(dir, target.token)}); err != nil {
		return nil, err
	}
	app := &App{ctx: a.ctx, dataDir: dir, store: store, bundleDir: scratch, offlineSSH: true, remoteHTTPHook: func(_ model.Server, method, url string, _ any) ([]byte, error) {
		if method != "GET" || !strings.HasSuffix(url, "/quota/status") {
			return nil, errors.New("not available in a preview")
		}
		return json.Marshal(quota)
	}}
	bundle, _, err := app.renderDeployBundle(srv, "", "")
	return bundle, err
}

// compareConfig compares two Xray configurations. A user whom the agent keeps out may still be in the
// one of the server: the agent takes such a user out of the running Xray.
func (p *adoptPlan) compareConfig(target adoptTarget, liveRaw, nextRaw []byte) error {
	live, err := parseAdoptedConfig(liveRaw)
	if err != nil {
		return err
	}
	next, err := parseAdoptedConfig(nextRaw)
	if err != nil {
		return err
	}
	// Users on one side only are named by compareUsers.
	names, here, there := map[string]string{}, map[string]bool{}, map[string]bool{}
	for _, u := range target.users {
		names[u.Email], there[u.Username] = u.Username, true
	}
	for _, u := range p.users {
		names[u.Email], here[u.Username] = u.Username, true
	}
	users := map[string]bool{}
	liveClients, err := live.clients()
	if err != nil {
		return err
	}
	nextClients, err := next.clients()
	if err != nil {
		return err
	}
	for tag, before := range liveClients {
		after, ok := nextClients[tag]
		if !ok {
			continue
		}
		for email, client := range before {
			got, stays := after[email]
			status := p.status[email]
			switch {
			case stays && !reflect.DeepEqual(got, client):
				users[fmt.Sprintf("user %s: a deploy changes the connection settings", names[email])] = true
			case !stays && there[names[email]] && status.EffectiveEnabled && !status.BlockedByQuota:
				users[fmt.Sprintf("user %s: loses access with a deploy", names[email])] = true
			}
		}
		for email := range after {
			status := p.status[email]
			if _, had := before[email]; !had && here[names[email]] && (!status.EffectiveEnabled || status.BlockedByQuota || !status.HasRuntimeIdentity) {
				users[fmt.Sprintf("user %s: gets access with a deploy", names[email])] = true
			}
		}
	}
	p.differences = append(p.differences, slices.Sorted(maps.Keys(users))...)

	var before, after any
	if err := errors.Join(json.Unmarshal(liveRaw, &before), json.Unmarshal(nextRaw, &after)); err != nil {
		return errors.New("the configuration on the server is not readable")
	}
	paths := map[string]bool{}
	diffSettings("", before, after, paths)
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if !printable(path) {
			path = strconv.Quote(path)
		}
		p.differ("setting %s%s", path, settingHint(path))
	}
	return nil
}

// diffSettings collects the names of settings that differ, never their values. Clients are compared
// apart, and the log level only follows --debug.
func diffSettings(path string, before, after any, out map[string]bool) {
	if strings.HasSuffix(path, ".settings.clients") || path == "log.loglevel" || reflect.DeepEqual(before, after) {
		return
	}
	one, two := settingsByName(before), settingsByName(after)
	if one == nil || two == nil {
		out[cmp.Or(path, "configuration")] = true
		return
	}
	for name := range one {
		if _, ok := two[name]; !ok {
			two[name] = nil
		}
	}
	for name, value := range two {
		child := name
		if path != "" && !strings.HasPrefix(name, "[") {
			child = path + "." + name
		} else if path != "" {
			child = path + name
		}
		diffSettings(child, one[name], value, out)
	}
}

// settingsByName returns the fields of an object, or the parts of a list that all have a tag of their
// own. A list with one tag twice is compared as a whole.
func settingsByName(value any) map[string]any {
	switch value := value.(type) {
	case map[string]any:
		return maps.Clone(value)
	case []any:
		tagged := map[string]any{}
		for _, item := range value {
			fields, _ := item.(map[string]any)
			tag, _ := fields["tag"].(string)
			if _, twice := tagged["["+tag+"]"]; tag == "" || twice {
				return nil
			}
			tagged["["+tag+"]"] = item
		}
		return tagged
	}
	return nil
}

// settingHint names the variables that decide a setting.
func settingHint(path string) string {
	for _, hint := range []struct{ part, variables string }{
		{"dns", "XRAYKEEPER_SECURITY_PROFILE and XRAYKEEPER_THREAT_DNS_SERVERS"},
		{"routing", "XRAYKEEPER_SECURITY_PROFILE"},
		{"log.access", "XRAYKEEPER_CONNECTION_DIAGNOSTICS and XRAYKEEPER_XRAY_ACCESS_LOG"},
		{"limitFallbackUpload", "XRAYKEEPER_REALITY_LIMIT_FALLBACK_UPLOAD_*"},
		{"limitFallbackDownload", "XRAYKEEPER_REALITY_LIMIT_FALLBACK_DOWNLOAD_*"},
	} {
		if strings.HasPrefix(path, hint.part) || strings.Contains(path, "."+hint.part) {
			return " (" + hint.variables + ")"
		}
	}
	return ""
}

// compareEnv names the variables that a deploy changes, removes or adds with a value. Images follow the
// version of XrayKeeper, except the one of Xray, and the log level only follows --debug. A variable that a
// later version adds with a value needs an exception here, or each server of an older version waits for
// an acceptance.
func (p *adoptPlan) compareEnv(before, after map[string]string) {
	names := maps.Clone(before)
	maps.Copy(names, after)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		was, had := before[name]
		next, stays := after[name]
		if was == next || name == "XRAYKEEPER_AGENT_LOG_LEVEL" || strings.HasSuffix(name, "_IMAGE") && name != "XRAY_IMAGE" {
			continue
		}
		if strings.HasPrefix(name, "GRAFANA_") {
			name = "XRAYKEEPER_" + name
		}
		if !printable(name) {
			name = strconv.Quote(name)
		}
		switch {
		case !stays:
			p.differ("variable %s: a deploy removes it", name)
		case !had:
			p.differ("variable %s: the server does not have it, and a deploy sets it", name)
		default:
			p.differ("variable %s", name)
		}
	}
}
