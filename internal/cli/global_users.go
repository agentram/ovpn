package cli

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"
)

// canonicalGlobalUsers returns canonical users keyed by username.
// It enforces cross-server identity consistency for fields that must stay equal cluster-wide.
func (a *App) canonicalGlobalUsers() (map[string]model.User, error) {
	servers, err := a.listEnabledServers()
	if err != nil {
		return nil, err
	}
	return a.canonicalUsersFromServers(servers, nil)
}

// canonicalUsersFromServers resolves canonical users from provided server list. A difference
// that accepts reports true for does not count, because the caller is about to remove it.
func (a *App) canonicalUsersFromServers(servers []model.Server, accepts func(username, field string) bool) (map[string]model.User, error) {
	canonical := make(map[string]model.User)
	sourceByUsername := make(map[string]string)
	var conflicts []string

	for _, srv := range servers {
		users, err := a.store.ListUsers(a.ctx, srv.ID)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			key := strings.TrimSpace(u.Username)
			if key == "" {
				continue
			}
			prev, ok := canonical[key]
			if !ok {
				canonical[key] = u
				sourceByUsername[key] = srv.Name
				continue
			}
			for _, field := range diffGlobalIdentityFields(prev, u) {
				if accepts != nil && accepts(key, field) {
					continue
				}
				if field == "uuid" {
					// The ID is a credential, so messages leave it out.
					conflicts = append(conflicts, fmt.Sprintf("user %q has different IDs on %s and %s", key, sourceByUsername[key], srv.Name))
					continue
				}
				conflicts = append(conflicts, fmt.Sprintf(
					"user %q field %q differs: %s=%q, %s=%q",
					key,
					field,
					sourceByUsername[key],
					globalIdentityFieldValue(prev, field),
					srv.Name,
					globalIdentityFieldValue(u, field),
				))
			}
		}
	}

	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return nil, fmt.Errorf("users differ between servers:\n- %s\nset the access or the end date of such a user again, or copy the users of one server with `xraykeeper user reconcile --from-server <server> --all`", strings.Join(conflicts, "\n- "))
	}
	return canonical, nil
}

// ensureRealityParity verifies that cluster-critical REALITY identity parameters are equal on all registered servers.
// The external target and SNI are intentionally per-server so operators can test or rotate them independently.
func (a *App) ensureRealityParity() error {
	for _, role := range []string{model.ServerRoleVPN, model.ServerRoleProxy} {
		servers, err := a.listEnabledServersByRole(role)
		if err != nil {
			return err
		}
		if err := ensureRealityParityForServers(servers); err != nil {
			return err
		}
	}
	return nil
}

// ensureTransportKeyParity verifies cluster-wide transport identities.
func (a *App) ensureTransportKeyParity() error {
	if err := a.ensureRealityParity(); err != nil {
		return err
	}
	return a.ensureVLESSEncryptionParity()
}

// ensureRealityParityForServers verifies REALITY parity for provided servers.
func ensureRealityParityForServers(servers []model.Server) error {
	if len(servers) <= 1 {
		return nil
	}
	base := servers[0]
	var issues []string
	for _, srv := range servers[1:] {
		diff := realityParityDiff(base, srv, false)
		if len(diff) == 0 {
			continue
		}
		issues = append(issues, fmt.Sprintf("server %s differs from %s in: %s", srv.Name, base.Name, strings.Join(diff, ", ")))
	}
	if len(issues) > 0 {
		sort.Strings(issues)
		return fmt.Errorf("REALITY parity check failed:\n- %s", strings.Join(issues, "\n- "))
	}
	return nil
}

func realityParityDiff(base model.Server, srv model.Server, includeProxyServiceUUID bool) []string {
	var diff []string
	if strings.TrimSpace(srv.RealityPrivateKey) != strings.TrimSpace(base.RealityPrivateKey) {
		diff = append(diff, "reality_private_key")
	}
	if strings.TrimSpace(srv.RealityPublicKey) != strings.TrimSpace(base.RealityPublicKey) {
		diff = append(diff, "reality_public_key")
	}
	if strings.TrimSpace(srv.RealityShortIDs) != strings.TrimSpace(base.RealityShortIDs) {
		diff = append(diff, "reality_short_ids")
	}
	if includeProxyServiceUUID && strings.TrimSpace(srv.ProxyServiceUUID) != strings.TrimSpace(base.ProxyServiceUUID) {
		diff = append(diff, "proxy_service_uuid")
	}
	return diff
}

// resolveUserMutationServers resolves target servers for mutating user operations.
// Users are always distributed across all enabled servers.
func (a *App) resolveUserMutationServers() ([]model.Server, error) {
	return a.resolveChangeServers("", nil)
}

// resolveChangeServers also accepts differences of the changed user that the change repairs.
func (a *App) resolveChangeServers(username string, repairs func(field string) bool) ([]model.Server, error) {
	if a.operationTarget != 0 {
		srv, err := a.store.GetServerByID(a.ctx, a.operationTarget)
		if err != nil {
			return nil, err
		}
		return []model.Server{*srv}, nil
	}
	servers, err := a.listEnabledServers()
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, fmt.Errorf("no enabled servers found")
	}
	if len(servers) > 1 {
		if err := a.ensureTransportKeyParity(); err != nil {
			return nil, err
		}
		if _, err := a.canonicalUsersFromServers(servers, func(name, field string) bool {
			return repairs != nil && name == username && repairs(field)
		}); err != nil {
			return nil, err
		}
	}
	return servers, nil
}

// listEnabledServers returns enabled servers in local state.
func (a *App) listEnabledServers() ([]model.Server, error) {
	servers, err := a.store.ListServers(a.ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.Server, 0, len(servers))
	for _, srv := range servers {
		if srv.Enabled {
			out = append(out, srv)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// listEnabledServersByRole returns enabled servers for the requested role.
func (a *App) listEnabledServersByRole(role string) ([]model.Server, error) {
	servers, err := a.listEnabledServers()
	if err != nil {
		return nil, err
	}
	if role == "" {
		return servers, nil
	}
	out := make([]model.Server, 0, len(servers))
	for _, srv := range servers {
		if srv.NormalizedRole() == role {
			out = append(out, srv)
		}
	}
	return out, nil
}

// materializeCanonicalUsersOnServer gives the target the users of the other servers in local
// state. The target runs them only after a deploy, so they wait for it.
func (a *App) materializeCanonicalUsersOnServer(target model.Server) error {
	wanted, err := a.canonicalUsersOnServer(target)
	if err != nil {
		return err
	}
	if target.LastDeployAt != nil && len(wanted.changes.Add) > 0 {
		names := make([]string, 0, len(wanted.changes.Add))
		for _, u := range wanted.changes.Add {
			names = append(names, u.Username)
		}
		fmt.Fprintf(a.output(), "users added to %s, because another server in use has them: %s\nif you removed one of them before, remove it again with `xraykeeper user rm --username <name>`\n", target.Name, strings.Join(names, ", "))
	}
	return a.store.SaveUserChanges(a.ctx, wanted.changes)
}

// What to do with users of a disabled server that no server in use has.
const (
	extraUsersKeep   = "keep"
	extraUsersRemove = "remove"
)

type extraUsersError struct {
	server string
	names  []string
}

func (e *extraUsersError) Error() string {
	return fmt.Sprintf("server %[1]s is out of use and has users that no server in use has: %[2]s; run `xraykeeper server enable %[1]s --extra-users keep` to give them access again, on every server after its next deploy, or `--extra-users remove` to delete them", e.server, strings.Join(e.names, ", "))
}

// serverUsers is the user list a deploy gives a server, and how its local rows differ from it.
type serverUsers struct {
	users   []model.User
	changes local.UserChanges
}

// canonicalUsersOnServer returns the target's users as materialization would leave them,
// and the rows it would change, without changing local state.
func (a *App) canonicalUsersOnServer(target model.Server) (serverUsers, error) {
	var out serverUsers
	canonical, err := a.canonicalGlobalUsers()
	if err != nil {
		return out, err
	}
	users, err := a.store.ListUsers(a.ctx, target.ID)
	if err != nil {
		return out, err
	}
	peers, err := a.listEnabledServers()
	if err != nil {
		return out, err
	}
	return mergeCanonicalUsers(target, users, canonical, len(peers) > 0, a.extraUsers)
}

// mergeCanonicalUsers gives the users of a server what the servers in use have; peers tells whether
// there are any.
func mergeCanonicalUsers(target model.Server, users []model.User, canonical map[string]model.User, peers bool, extraUsers string) (serverUsers, error) {
	var out serverUsers
	users = slices.Clone(users)
	pending := func(u model.User, access bool) {
		out.changes.Pending = append(out.changes.Pending, local.PendingUserChange{ServerID: target.ID, Username: u.Username, UUID: u.UUID, Email: u.Email, Access: access})
	}
	if !target.Enabled {
		// Removals are saved for disabled servers too, so an extra user has no known reason:
		// only the operator can tell a user to keep from one that an older version removed.
		var extra []string
		for _, u := range users {
			if _, ok := canonical[u.Username]; !ok && peers {
				extra = append(extra, u.Username)
			}
		}
		switch {
		case len(extra) == 0 || extraUsers == extraUsersKeep:
		case extraUsers == extraUsersRemove:
			users = slices.DeleteFunc(users, func(u model.User) bool {
				if !slices.Contains(extra, u.Username) {
					return false
				}
				out.changes.Delete = append(out.changes.Delete, u)
				pending(u, true)
				return true
			})
		default:
			return out, &extraUsersError{server: target.Name, names: extra}
		}
	}
	if len(canonical) == 0 {
		out.users = users
		return out, nil
	}
	current := make(map[string]int, len(users))
	for i := range users {
		current[users[i].Username] = i
	}

	usernames := make([]string, 0, len(canonical))
	for username := range canonical {
		usernames = append(usernames, username)
	}
	sort.Strings(usernames)

	for _, username := range usernames {
		want := canonical[username]
		if i, ok := current[username]; ok {
			have := users[i]
			changed := applyCanonicalIdentity(&have, want)
			// Limits set while the server was out of use did not reach its records.
			quota := !target.Enabled && applyQuota(&have, want)
			if !changed && !quota {
				continue
			}
			// Validate as UpdateUser does, so a preview fails where the deploy would.
			if err := have.Validate(); err != nil {
				return out, err
			}
			access := effectiveUserEnabled(users[i]) != effectiveUserEnabled(have)
			if users[i].UUID != have.UUID || users[i].Email != have.Email {
				pending(users[i], true)
				access = true
			}
			pending(have, access)
			out.changes.Pending[len(out.changes.Pending)-1].Quota = quota
			users[i] = have
			out.changes.Update = append(out.changes.Update, &have)
			continue
		}
		add := &model.User{
			ServerID:         target.ID,
			Username:         want.Username,
			UUID:             want.UUID,
			Email:            want.Email,
			Enabled:          want.Enabled,
			ExpiryDate:       cloneTimePtr(want.ExpiryDate),
			TrafficLimitByte: cloneInt64Ptr(want.TrafficLimitByte),
			QuotaEnabled:     want.QuotaEnabled,
			QuotaBlocked:     false,
			QuotaBlockedAt:   nil,
			Notes:            want.Notes,
			TagsCSV:          want.TagsCSV,
		}
		if err := add.Validate(); err != nil {
			return out, err
		}
		pending(*add, true)
		out.changes.Add = append(out.changes.Add, add)
		users = append(users, *add)
	}
	// Keep the order ListUsers returns, so a preview renders what a deploy would.
	sort.SliceStable(users, func(i, j int) bool { return users[i].Username < users[j].Username })
	out.users = users
	return out, nil
}

// diffGlobalIdentityFields returns differing global-identity field names between users.
func diffGlobalIdentityFields(left model.User, right model.User) []string {
	var out []string
	if strings.TrimSpace(left.UUID) != strings.TrimSpace(right.UUID) {
		out = append(out, "uuid")
	}
	if strings.TrimSpace(left.Email) != strings.TrimSpace(right.Email) {
		out = append(out, "email")
	}
	if left.Enabled != right.Enabled {
		out = append(out, "enabled")
	}
	if normalizeTimePtr(left.ExpiryDate) != normalizeTimePtr(right.ExpiryDate) {
		out = append(out, "expiry_date")
	}
	if strings.TrimSpace(left.Notes) != strings.TrimSpace(right.Notes) {
		out = append(out, "notes")
	}
	if normalizeTagsCSV(left.TagsCSV) != normalizeTagsCSV(right.TagsCSV) {
		out = append(out, "tags")
	}
	return out
}

// globalIdentityFieldValue returns printable field value for user identity fields.
func globalIdentityFieldValue(u model.User, field string) string {
	switch field {
	case "uuid":
		return strings.TrimSpace(u.UUID)
	case "email":
		return strings.TrimSpace(u.Email)
	case "enabled":
		if u.Enabled {
			return "true"
		}
		return "false"
	case "expiry_date":
		return normalizeTimePtr(u.ExpiryDate)
	case "notes":
		return strings.TrimSpace(u.Notes)
	case "tags":
		return normalizeTagsCSV(u.TagsCSV)
	default:
		return ""
	}
}

// applyCanonicalIdentity applies global identity fields and reports whether user changed.
func applyCanonicalIdentity(dst *model.User, src model.User) bool {
	changed := false
	if strings.TrimSpace(dst.UUID) != strings.TrimSpace(src.UUID) {
		dst.UUID = strings.TrimSpace(src.UUID)
		changed = true
	}
	if strings.TrimSpace(dst.Email) != strings.TrimSpace(src.Email) {
		dst.Email = strings.TrimSpace(src.Email)
		changed = true
	}
	if dst.Enabled != src.Enabled {
		dst.Enabled = src.Enabled
		changed = true
	}
	if normalizeTimePtr(dst.ExpiryDate) != normalizeTimePtr(src.ExpiryDate) {
		dst.ExpiryDate = cloneTimePtr(src.ExpiryDate)
		changed = true
	}
	if strings.TrimSpace(dst.Notes) != strings.TrimSpace(src.Notes) {
		dst.Notes = strings.TrimSpace(src.Notes)
		changed = true
	}
	if normalizeTagsCSV(dst.TagsCSV) != normalizeTagsCSV(src.TagsCSV) {
		dst.TagsCSV = normalizeTagsCSV(src.TagsCSV)
		changed = true
	}
	return changed
}

// applyQuota copies the traffic limit and reports whether it changed.
func applyQuota(dst *model.User, src model.User) bool {
	if dst.QuotaEnabled == src.QuotaEnabled && limitOf(*dst) == limitOf(src) {
		return false
	}
	dst.QuotaEnabled, dst.TrafficLimitByte = src.QuotaEnabled, cloneInt64Ptr(src.TrafficLimitByte)
	if !dst.QuotaEnabled {
		dst.QuotaBlocked, dst.QuotaBlockedAt = false, nil
	}
	return true
}

func limitOf(u model.User) int64 {
	if u.TrafficLimitByte == nil {
		return 0
	}
	return *u.TrafficLimitByte
}

// normalizeTimePtr returns RFC3339 UTC representation or empty value for nil.
func normalizeTimePtr(v *time.Time) string {
	if v == nil {
		return ""
	}
	return v.UTC().Format(time.RFC3339)
}

// normalizeTagsCSV returns normalized and sorted CSV tags.
func normalizeTagsCSV(raw string) string {
	tags := util.ParseCSV(raw)
	sort.Strings(tags)
	return util.JoinCSV(tags)
}

// cloneTimePtr clones time pointer.
func cloneTimePtr(v *time.Time) *time.Time {
	if v == nil {
		return nil
	}
	t := v.UTC()
	return &t
}

// cloneInt64Ptr clones int64 pointer.
func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
