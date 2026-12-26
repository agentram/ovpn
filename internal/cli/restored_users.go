package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/store/local"
)

// A backup brings the users of its time back in three places: the running Xray, its configuration
// file, which counts at the next restart, and the database of the agent, which can add users again.
// People without access now must leave all three. Everything else waits for a deploy: the settings
// saved here can be the ones that the server just failed with.

// policyRetries bounds the wait for an agent that has just started again.
const policyRetries = 5

// alignRestoredUsers compares a restored server with the wanted users and takes away the access of
// people who were removed or disabled since the backup. It returns the names of all users that
// differ; an error means that some of these people can still have access.
func (a *App) alignRestoredUsers(srv model.Server) ([]string, error) {
	if err := a.refuseOtherInstall(srv); err != nil {
		return nil, err
	}
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	find := func(uuid, email string) *model.User {
		if i := slices.IndexFunc(users, func(u model.User) bool { return u.UUID == uuid && u.Email == email }); i >= 0 {
			return &users[i]
		}
		return nil
	}
	hasAccess := func(uuid, email string) bool {
		u := find(uuid, email)
		return u != nil && effectiveUserEnabled(*u)
	}

	var changes local.UserChanges
	var names []string
	var remove []model.User
	differs := func(username, uuid, email string) {
		if slices.ContainsFunc(changes.Pending, func(p local.PendingUserChange) bool { return p.UUID == uuid && p.Email == email }) {
			return
		}
		changes.Pending = append(changes.Pending, local.PendingUserChange{ServerID: srv.ID, Username: username, UUID: uuid, Email: email, Access: true, Quota: true})
		if !slices.Contains(names, username) {
			names = append(names, username)
		}
		if !hasAccess(uuid, email) {
			remove = append(remove, model.User{ServerID: srv.ID, Username: username, UUID: uuid, Email: email})
		}
	}
	status, statusErr := a.fetchUserStatus(srv)
	config, configErr := a.readServerConfig(srv)
	for _, live := range status.Users {
		if live.UUID != "" && live.Email != proxyServiceEmail() && find(live.UUID, live.Email) == nil {
			differs(live.Username, live.UUID, live.Email)
		}
	}
	if statusErr == nil {
		for _, u := range users {
			if i := slices.IndexFunc(status.Users, func(s model.UserAccessStatus) bool { return s.UUID == u.UUID && s.Email == u.Email }); i < 0 || !userApplied(u, status.Users[i]) {
				differs(u.Username, u.UUID, u.Email)
			}
		}
	}
	dropped := config.dropUsers(func(uuid, email string) bool { return email == proxyServiceEmail() || hasAccess(uuid, email) })
	for _, u := range dropped {
		name := u.Email
		if known := find(u.UUID, u.Email); known != nil {
			name = known.Username
		}
		differs(name, u.UUID, u.Email)
	}
	if err := a.store.SaveUserChanges(a.ctx, changes); err != nil {
		return nil, err
	}

	var failed error
	if statusErr != nil {
		failed = errors.Join(failed, fmt.Errorf("read the users of the server: %w", statusErr))
	}
	if configErr != nil {
		failed = errors.Join(failed, configErr)
	}
	if len(remove) == 0 {
		return names, failed
	}
	if err := a.markChange(srv); err != nil {
		failed = errors.Join(failed, err)
	}
	if len(dropped) > 0 {
		raw, err := json.MarshalIndent(config.root, "", "  ")
		if err == nil {
			err = a.writeServerConfig(srv, raw)
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("take them out of the Xray configuration: %w", err))
		}
	}
	// The backup can have other profiles than the ones saved here.
	live := config.withItsProfiles(srv)
	var gone []model.User
	if len(config.profiles()) == 0 {
		// Nobody knows which ones, and the configuration still has these people: the agent has to take
		// them out again after a restart of Xray.
		live, gone = withProfiles(srv, allProfiles()), remove
	}
	// The policies go first, so that the agent cannot add a removed user again.
	if statusErr == nil {
		if err := a.syncRestoredPolicies(live, gone, func(uuid, email string) bool {
			return slices.ContainsFunc(status.Users, func(s model.UserAccessStatus) bool { return s.UUID == uuid && s.Email == email })
		}); err != nil {
			failed = errors.Join(failed, fmt.Errorf("tell xraykeeper-agent about them: %w", err))
		}
	}
	for _, u := range remove {
		if err := a.applyRuntimeUser(live, u, false); err != nil {
			failed = errors.Join(failed, fmt.Errorf("user %s: %w", u.Username, err))
		}
	}
	return names, failed
}

// syncRestoredPolicies sends the present users and limits to the agent of a restored server. Users
// that the backup does not have stay out: they get access with the next deploy, and until then the
// agent must not report that they have it.
func (a *App) syncRestoredPolicies(srv model.Server, gone []model.User, restored func(uuid, email string) bool) error {
	users, err := a.userPolicies(srv, gone...)
	if err != nil {
		return err
	}
	quotas, err := a.quotaPolicies(srv)
	if err != nil {
		return err
	}
	users["users"] = slices.DeleteFunc(users["users"].([]model.UserPolicy), func(p model.UserPolicy) bool { return !restored(p.UUID, p.Email) })
	quotas["users"] = slices.DeleteFunc(quotas["users"].([]model.QuotaUserPolicy), func(p model.QuotaUserPolicy) bool { return !restored(p.UUID, p.Email) })
	for attempt := 1; ; attempt++ {
		_, err := a.postRemoteAgentAll(srv, agentPost{"/users/sync", users}, agentPost{"/quota/sync", quotas})
		if err == nil || attempt == policyRetries || a.ctx.Err() != nil {
			return err
		}
		a.sleep(policyRetryDelay)
	}
}

// serverConfig is the Xray configuration of a server as it is there. Unknown parts stay as they are.
type serverConfig struct{ root map[string]any }

const serverConfigEnd = "XRAYKEEPER_CONFIG_END"

func serverConfigCommand() string {
	return fmt.Sprintf("set -e; sudo -n cat %s/xray/config.json; echo; echo %s", deploy.RemoteDir, serverConfigEnd)
}

func (a *App) readServerConfig(srv model.Server) (serverConfig, error) {
	runner := a.newReader()
	runner.HideOutput = true // it has the private key and the user IDs
	res, err := a.execRemote(runner, sshFromServer(srv), settingsReadTimeout, serverConfigCommand())
	if err != nil {
		return serverConfig{}, fmt.Errorf("read the Xray configuration: %w", err)
	}
	raw, _, whole := strings.Cut(res.Stdout, serverConfigEnd)
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var config serverConfig
	if !whole || decoder.Decode(&config.root) != nil {
		return serverConfig{}, errors.New("the Xray configuration of the server could not be read")
	}
	return config, nil
}

func (a *App) writeServerConfig(srv model.Server, raw []byte) error {
	_, err := a.newRunner("persist_config").ExecInput(a.ctx, sshFromServer(srv), persistConfigCommand(deploy.RemoteDir, deploy.XrayRuntimeGID, raw), bytes.NewReader(raw))
	return err
}

// userInbounds calls fn for every inbound that has a list of users.
func (c serverConfig) userInbounds(fn func(tag string, settings map[string]any, clients []any)) {
	inbounds, _ := c.root["inbounds"].([]any)
	for _, item := range inbounds {
		inbound, _ := item.(map[string]any)
		settings, _ := inbound["settings"].(map[string]any)
		if clients, ok := settings["clients"].([]any); ok {
			tag, _ := inbound["tag"].(string)
			fn(tag, settings, clients)
		}
	}
}

// dropUsers takes the users out that keep refuses, and returns each of them once.
func (c serverConfig) dropUsers(keep func(uuid, email string) bool) []model.User {
	var dropped []model.User
	c.userInbounds(func(_ string, settings map[string]any, clients []any) {
		settings["clients"] = slices.DeleteFunc(clients, func(item any) bool {
			client, _ := item.(map[string]any)
			uuid, ok := client["id"].(string)
			if !ok {
				uuid, _ = client["auth"].(string) // Hysteria2
			}
			email, _ := client["email"].(string)
			if keep(uuid, email) {
				return false
			}
			if !slices.ContainsFunc(dropped, func(u model.User) bool { return u.UUID == uuid && u.Email == email }) {
				dropped = append(dropped, model.User{UUID: uuid, Email: email})
			}
			return true
		})
	})
	return dropped
}

// withItsProfiles returns the server with the profiles that this configuration has.
func (c serverConfig) withItsProfiles(srv model.Server) model.Server {
	return withProfiles(srv, c.profiles())
}

// profiles lists the profiles that this configuration has.
func (c serverConfig) profiles() []string {
	var profiles []string
	c.userInbounds(func(tag string, _ map[string]any, _ []any) {
		for _, profile := range model.SupportedTransportProfiles() {
			if profile.InboundTag == tag && !slices.Contains(profiles, profile.Name) {
				profiles = append(profiles, profile.Name)
			}
		}
	})
	return profiles
}
