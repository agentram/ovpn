package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/stats"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/telegrambot"
)

// A user change is saved for all servers first: the local database holds the wanted state,
// and pending_user_changes lists the servers that may still run an older one. Each server
// then applies everything that waits for it, so a server that was down catches up with the
// same command, with the next change or with a deploy, and nobody returns from it.

// userChange is one change of a user that applies to every enabled server.
type userChange struct {
	action   string // name of the user command
	username string
	user     model.User // the new user of "add"
	expiry   *time.Time
	quota    *int64
	enforce  bool // of "quota-set"
	// skipMissing leaves out servers without the user, as disabling a subscription does.
	skipMissing bool
}

// apply returns u as the change wants it.
func (c userChange) apply(u model.User, now time.Time) model.User {
	switch c.action {
	case "enable", "disable":
		u.Enabled = c.action == "enable"
	case "expiry-set", "expiry-clear":
		u, _ = userAfterExpiryUpdate(u, c.expiry, now)
	case "quota-set":
		u.QuotaEnabled, u.TrafficLimitByte = c.enforce, cloneInt64Ptr(c.quota)
		if !u.QuotaEnabled {
			u.QuotaBlocked, u.QuotaBlockedAt = false, nil
		}
	}
	return u
}

// repairs lists the fields that may differ between servers before the change, because it sets
// them everywhere. Older versions could leave such a difference when a server was down.
func (c userChange) repairs(field string) bool {
	switch c.action {
	case "rm":
		return true
	case "enable", "disable":
		return field == "enabled"
	case "expiry-set", "expiry-clear":
		return field == "expiry_date" || field == "enabled" && (c.expiry == nil || c.expiry.After(time.Now()))
	}
	return false
}

// runUserChange previews, saves or applies a change, depending on how the command runs. The
// operation coordinator saves it once for all servers and then applies it server by server.
func (a *App) runUserChange(change userChange) error {
	targets, err := a.userChangeTargets(change)
	if err != nil {
		return err
	}
	if a.operationTarget == 0 {
		changes, err := a.planUserChange(change, targets)
		if err != nil {
			return err
		}
		if a.dryRun {
			return a.previewUserChange(change, targets, changes)
		}
		if err := a.saveUserChanges(changes); err != nil {
			return err
		}
		if a.savingUserChange {
			return nil
		}
	}
	for _, srv := range targets {
		err := a.applyPendingUsers(srv)
		a.notifyUserChange(srv, change, err)
		if err != nil {
			return fmt.Errorf("%s: %w", srv.Name, err)
		}
		if a.operationTarget == 0 {
			// The coordinator forgets the change only after it verified the server.
			if err := a.clearAppliedUsers(); err != nil {
				return err
			}
		}
	}
	where := ""
	if len(targets) > 1 {
		where = fmt.Sprintf(" on %d servers", len(targets))
	}
	switch change.action {
	case "add":
		fmt.Fprintf(a.output(), "user added%s: %s\n", where, change.username)
	case "rm":
		fmt.Fprintf(a.output(), "user removed%s\n", where)
	case "enable", "disable":
		fmt.Fprintf(a.output(), "user %s %sd%s\n", change.username, change.action, where)
	case "expiry-set":
		fmt.Fprintf(a.output(), "expiry updated for user %s%s\n", change.username, where)
	case "expiry-clear":
		fmt.Fprintf(a.output(), "expiry cleared for user %s%s\n", change.username, where)
	case "quota-set":
		fmt.Fprintf(a.output(), "quota updated for user %s%s\n", change.username, where)
	}
	return nil
}

func (a *App) userChangeTargets(change userChange) ([]model.Server, error) {
	if len(a.changeTargets) == 0 {
		return a.resolveChangeServers(change.username, change.repairs)
	}
	targets := make([]model.Server, 0, len(a.changeTargets))
	for _, id := range a.changeTargets {
		srv, err := a.store.GetServerByID(a.ctx, id)
		if err != nil {
			return nil, err
		}
		targets = append(targets, *srv)
	}
	return targets, nil
}

// planUserChange compares the change with the local state of the targets. It changes nothing.
func (a *App) planUserChange(change userChange, targets []model.Server) (local.UserChanges, error) {
	var changes local.UserChanges
	rows := make([]*model.User, len(targets))
	var on, missing []string
	var identities []model.User
	for i, srv := range targets {
		u, err := a.store.GetUser(a.ctx, srv.ID, change.username)
		if isNotFoundErr(err) {
			missing = append(missing, srv.Name)
			continue
		}
		if err != nil {
			return changes, err
		}
		rows[i] = u
		on = append(on, srv.Name)
		if !slices.ContainsFunc(identities, func(v model.User) bool { return v.UUID == u.UUID && v.Email == u.Email }) {
			identities = append(identities, *u)
		}
	}
	waiting, err := a.serversWaitingFor(change.username, targets)
	if err != nil {
		return changes, err
	}
	if !a.resumingChange && !change.skipMissing {
		if err := assignmentConflict(change.action, change.username, on, missing, waiting); err != nil {
			return changes, err
		}
	}
	now := time.Now().UTC()
	unchanged := map[int]model.Server{}
	pending := func(srv model.Server, u model.User, access bool) {
		changes.Pending = append(changes.Pending, local.PendingUserChange{ServerID: srv.ID, Username: u.Username, UUID: u.UUID, Email: u.Email, Access: access, Quota: change.action == "quota-set"})
	}
	for i, srv := range targets {
		u := rows[i]
		switch {
		case change.action == "add" && u == nil:
			add := change.user
			add.ServerID = srv.ID
			// As the store saves it, so a preview fails where the change would.
			add.QuotaEnabled = true
			if err := add.Validate(); err != nil {
				return changes, err
			}
			changes.Add = append(changes.Add, &add)
			pending(srv, add, true)
		case change.action == "add":
			if u.UUID != change.user.UUID {
				return changes, &codedError{code: "IDENTITY_CONFLICT", detail: fmt.Errorf("user %s on %s has another ID", change.username, srv.Name)}
			}
		case change.action == "rm" && u != nil:
			changes.Delete = append(changes.Delete, *u)
			pending(srv, *u, true)
		case change.action == "rm":
			// A server without a record may still run the user of an older partial removal.
			for _, identity := range identities {
				pending(srv, identity, true)
			}
		case u != nil:
			after := change.apply(*u, now)
			if sameUser(*u, after) {
				unchanged[i] = srv
				continue
			}
			changes.Update = append(changes.Update, &after)
			pending(srv, after, effectiveUserEnabled(*u) != effectiveUserEnabled(after))
		}
	}
	if change.action == "rm" {
		if err := a.removeFromDisabledServers(change.username, &changes); err != nil {
			return changes, err
		}
	}
	if !a.resumingChange && (len(changes.Update) > 0 || len(waiting) == 0) {
		// The record can already say what the change wants while the server does not, for example
		// after an older version failed there. Only a repeat that finishes other servers skips it.
		for i, srv := range unchanged {
			pending(srv, *rows[i], change.action != "quota-set")
		}
	}
	return changes, nil
}

// removeFromDisabledServers saves the removal for servers out of use as well, so the user does
// not return with them.
func (a *App) removeFromDisabledServers(username string, changes *local.UserChanges) error {
	servers, err := a.store.ListServers(a.ctx)
	if err != nil {
		return err
	}
	for _, srv := range servers {
		if srv.Enabled || slices.ContainsFunc(changes.Delete, func(u model.User) bool { return u.ServerID == srv.ID }) {
			continue
		}
		u, err := a.store.GetUser(a.ctx, srv.ID, username)
		if isNotFoundErr(err) {
			continue
		}
		if err != nil {
			return err
		}
		changes.Delete = append(changes.Delete, *u)
		changes.Pending = append(changes.Pending, local.PendingUserChange{ServerID: srv.ID, Username: u.Username, UUID: u.UUID, Email: u.Email, Access: true})
	}
	return nil
}

func sameUser(a, b model.User) bool {
	return a.Enabled == b.Enabled && a.QuotaEnabled == b.QuotaEnabled && a.QuotaBlocked == b.QuotaBlocked &&
		limitOf(a) == limitOf(b) && normalizeTimePtr(a.ExpiryDate) == normalizeTimePtr(b.ExpiryDate)
}

// codedError keeps a stable code for XrayKeeper Desk and scripts, and the details for a person.
type codedError struct {
	code   string
	detail error
}

func (e *codedError) Error() string { return e.code }
func (e *codedError) Unwrap() error { return e.detail }

// Code names the cause for other programs.
func (e *codedError) Code() string { return e.code }

// errorDetail returns a coded error with its text for a person, or err itself.
func errorDetail(err error) error {
	var coded *codedError
	if errors.As(err, &coded) && coded.detail != nil {
		return &detailedError{code: coded.code, detail: coded.detail}
	}
	return err
}

// detailedError prints its detail and keeps the code.
type detailedError struct {
	code   string
	detail error
}

func (e *detailedError) Error() string { return e.detail.Error() }
func (e *detailedError) Unwrap() error { return e.detail }
func (e *detailedError) Code() string  { return e.code }

// assignmentConflict refuses a change that does not fit where the user exists now.
func assignmentConflict(action, username string, on, missing, waiting []string) error {
	var detail error
	switch {
	case action == "add" && len(on) > 0:
		detail = fmt.Errorf("user %s already exists on %s", username, strings.Join(on, ", "))
		if len(waiting) > 0 {
			detail = fmt.Errorf("%w; the last change still waits on %s: run %s", detail, strings.Join(waiting, ", "), deployCommands(waiting))
		}
	case action == "add", action == "rm" && len(on)+len(waiting) > 0:
		return nil
	case len(on) == 0:
		detail = fmt.Errorf("user %s does not exist", username)
	case action != "rm" && len(missing) > 0:
		detail = fmt.Errorf("user %s does not exist on %s; %s adds the user there", username, strings.Join(missing, ", "), deployCommands(missing))
	default:
		return nil
	}
	return &codedError{code: "USER_ASSIGNMENT_CONFLICT", detail: detail}
}

func deployCommands(servers []string) string {
	commands := make([]string, len(servers))
	for i, name := range servers {
		commands[i] = "`xraykeeper deploy " + name + "`"
	}
	return strings.Join(commands, " and ")
}

// serversWaitingFor names the targets that have not applied the last change of the user.
func (a *App) serversWaitingFor(username string, targets []model.Server) ([]string, error) {
	rows, err := a.store.ListPendingUserChanges(a.ctx, 0)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, srv := range targets {
		if slices.ContainsFunc(rows, func(p local.PendingUserChange) bool { return p.ServerID == srv.ID && p.Username == username }) {
			names = append(names, srv.Name)
		}
	}
	return names, nil
}

func (a *App) saveUserChanges(changes local.UserChanges) error {
	if changes.Empty() {
		return nil
	}
	if a.changedSincePlan && len(changes.Add)+len(changes.Update)+len(changes.Delete) > 0 {
		return operations.ErrStale
	}
	if a.beforeUserSave != nil {
		if err := a.beforeUserSave(); err != nil {
			return fmt.Errorf("back up the workspace before the change: %w", err)
		}
	}
	if err := a.store.SaveUserChanges(a.ctx, changes); err != nil {
		return err
	}
	a.log().Info("user change saved in local state", "added", len(changes.Add), "updated", len(changes.Update), "removed", len(changes.Delete))
	return nil
}

// previewUserChange prints what the change would do.
func (a *App) previewUserChange(change userChange, targets []model.Server, changes local.UserChanges) error {
	names := map[int64]string{}
	servers, err := a.store.ListServers(a.ctx)
	if err != nil {
		return err
	}
	for _, srv := range servers {
		names[srv.ID] = srv.Name
	}
	for _, u := range changes.Add {
		fmt.Fprintf(a.output(), "dry-run: would add user %s (%s) on %s: enabled=%t expiry=%s quota=%s\n",
			u.Username, u.Email, names[u.ServerID], u.Enabled, expiryPreview(u.ExpiryDate), quotaPreview(*u))
	}
	for _, u := range changes.Delete {
		fmt.Fprintf(a.output(), "dry-run: would remove user %s (%s) from %s\n", u.Username, u.Email, names[u.ServerID])
	}
	for _, srv := range targets {
		u, err := a.store.GetUser(a.ctx, srv.ID, change.username)
		if err != nil || change.action == "add" || change.action == "rm" {
			continue
		}
		after := change.apply(*u, time.Now().UTC())
		switch change.action {
		case "enable", "disable":
			fmt.Fprintf(a.output(), "dry-run: would set user %s on %s: enabled %t -> %t\n", u.Username, srv.Name, u.Enabled, after.Enabled)
		case "expiry-set", "expiry-clear":
			fmt.Fprintf(a.output(), "dry-run: would set user %s on %s: expiry %s -> %s, enabled %t -> %t\n",
				u.Username, srv.Name, expiryPreview(u.ExpiryDate), expiryPreview(after.ExpiryDate), u.Enabled, after.Enabled)
		case "quota-set":
			fmt.Fprintf(a.output(), "dry-run: would set user %s on %s: quota %s -> %s\n", u.Username, srv.Name, quotaPreview(*u), quotaPreview(after))
		}
	}
	waiting, err := a.serversWaitingFor(change.username, targets)
	if err != nil {
		return err
	}
	if len(waiting) > 0 {
		fmt.Fprintf(a.output(), "dry-run: would finish an earlier change of user %s on %s\n", change.username, strings.Join(waiting, ", "))
	}
	a.dryRunSummary()
	return nil
}

// applyPendingUsers brings a server to the wanted state of every user that waits there and
// remembers in a.appliedUsers what it applied.
func (a *App) applyPendingUsers(srv model.Server) error {
	a.appliedUsers = nil
	pending, err := a.store.ListPendingUserChanges(a.ctx, srv.ID)
	if err != nil || len(pending) == 0 {
		return err
	}
	if err := a.refuseOtherInstall(srv); err != nil {
		return err
	}
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil {
		return err
	}
	var remove, add, quotas []model.User
	for _, p := range pending {
		wanted := model.User{ServerID: p.ServerID, Username: p.Username, UUID: p.UUID, Email: p.Email}
		i := slices.IndexFunc(users, func(u model.User) bool { return u.Username == p.Username && u.UUID == p.UUID && u.Email == p.Email })
		effective := i >= 0 && effectiveUserEnabled(users[i])
		if effective {
			wanted = users[i]
		}
		switch {
		case p.Access && effective:
			add = append(add, wanted)
		case p.Access:
			remove = append(remove, wanted)
		}
		if p.Quota && effective {
			quotas = append(quotas, wanted)
		}
	}
	redeploy := func(u model.User, cause error) error {
		a.log().Warn("runtime user change failed, running deploy fallback", "server", srv.Name, "username", u.Username, "error", cause)
		if err := a.initOrDeployServer(srv, false); err != nil {
			return fmt.Errorf("fallback deploy failed: %w", err)
		}
		return a.releaseChangedQuotas(srv, quotas)
	}
	// Removals go first: a new identity can reuse the email of a removed one.
	for _, u := range remove {
		if err := a.applyRuntimeUser(srv, u, false); err != nil {
			return redeploy(u, err)
		}
	}
	if len(quotas) > 0 {
		// The limits go before the configuration, which leaves out users that are over them.
		if err := a.syncQuotaPolicy(srv); err != nil {
			return err
		}
		if err := a.releaseChangedQuotas(srv, quotas); err != nil {
			return err
		}
	}
	if err := a.persistAndSyncPolicies(srv); err != nil {
		return err
	}
	// The agent refuses to add a user whom its policy still calls disabled, so additions
	// follow the policies.
	for _, u := range add {
		err := a.applyRuntimeUser(srv, u, true)
		if err != nil && !errors.Is(err, errRuntimeQuotaBlocked) {
			// Xray refuses an email it already has. Replace that user before the last resort,
			// which restarts Xray for everybody.
			if err = a.applyRuntimeUser(srv, u, false); err == nil {
				err = a.applyRuntimeUser(srv, u, true)
			}
		}
		if errors.Is(err, errRuntimeQuotaBlocked) {
			a.log().Info("runtime add skipped because user is blocked by quota", "server", srv.Name, "username", u.Username)
			continue
		}
		if err != nil {
			return redeploy(u, err)
		}
	}
	a.appliedUsers = pending
	return nil
}

// releaseChangedQuotas lifts the traffic block of users whose limit changed.
func (a *App) releaseChangedQuotas(srv model.Server, users []model.User) error {
	for _, u := range users {
		blocked, err := a.isUserBlockedByQuota(srv, u.Email)
		if err != nil {
			return err
		}
		if u.QuotaEnabled && !blocked {
			continue
		}
		if _, err := a.fetchRemoteAgent(srv, "POST", a.agentURL("/quota/reset"), map[string]string{"email": u.Email}); err != nil {
			return err
		}
	}
	return nil
}

// clearAppliedUsers forgets what the last apply or deploy of this command finished.
func (a *App) clearAppliedUsers() error {
	applied := a.appliedUsers
	a.appliedUsers = nil
	return a.store.ClearPendingUserChanges(a.ctx, applied)
}

// notifyUserChange reports an added or removed user to Telegram.
func (a *App) notifyUserChange(srv model.Server, change userChange, err error) {
	event := map[string]string{"add": "user_add", "rm": "user_remove"}[change.action]
	if event == "" || err == nil && len(a.appliedUsers) == 0 {
		// Another command, or a repeat that found nothing to do on this server.
		return
	}
	if errtext.Code(err) == "SERVER_IN_USE" {
		return // the bot there belongs to another workspace
	}
	note := telegrambot.NotifyEvent{Event: event, Status: "success", Severity: "info", Source: "xraykeeper-cli", Message: fmt.Sprintf("server=%s username=%s", srv.Name, change.username)}
	if err != nil {
		note.Status, note.Severity, note.Message = "failure", "error", err.Error()
	}
	a.sendTelegramNotifyEvent(srv, note)
}

// pendUsersAfterRestore compares the users of a restored server with the wanted state. People
// who were removed since the backup leave the running Xray at once; the configuration of the
// backup still has them, so every difference waits for a deploy.
func (a *App) pendUsersAfterRestore(srv model.Server) ([]string, error) {
	if err := a.refuseOtherInstall(srv); err != nil {
		return nil, err
	}
	status, err := a.fetchUserStatus(srv)
	if err != nil {
		return nil, err
	}
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	var changes local.UserChanges
	var names []string
	pending := func(username, uuid, email string) {
		changes.Pending = append(changes.Pending, local.PendingUserChange{ServerID: srv.ID, Username: username, UUID: uuid, Email: email, Access: true, Quota: true})
		if !slices.Contains(names, username) {
			names = append(names, username)
		}
	}
	for _, live := range status.Users {
		if live.UUID == "" || live.Email == proxyServiceEmail() || slices.ContainsFunc(users, func(u model.User) bool { return u.UUID == live.UUID && u.Email == live.Email }) {
			continue
		}
		pending(live.Username, live.UUID, live.Email)
	}
	for _, u := range users {
		if i := slices.IndexFunc(status.Users, func(s model.UserAccessStatus) bool { return s.UUID == u.UUID && s.Email == u.Email }); i < 0 || !userApplied(u, status.Users[i]) {
			pending(u.Username, u.UUID, u.Email)
		}
	}
	if err := a.store.SaveUserChanges(a.ctx, changes); err != nil {
		return nil, err
	}
	for _, p := range changes.Pending {
		if i := slices.IndexFunc(users, func(u model.User) bool { return u.UUID == p.UUID && u.Email == p.Email }); i >= 0 && effectiveUserEnabled(users[i]) {
			continue
		}
		if err := a.applyRuntimeUser(srv, model.User{Username: p.Username, UUID: p.UUID, Email: p.Email}, false); err != nil {
			return names, err
		}
	}
	return names, nil
}

// savedChangeStopped tells an operator who stopped the command that the change is saved.
func (a *App) savedChangeStopped(plan operations.Plan) error {
	ctx := context.WithoutCancel(a.ctx) // Ctrl-C has ended the command's own context
	store, err := local.OpenReadOnly(ctx, a.dataDir)
	if err != nil {
		return nil
	}
	defer store.Close()
	reader := &App{ctx: ctx, store: store}
	servers, err := reader.listEnabledServers()
	if err != nil {
		return nil
	}
	username := strings.TrimSpace(plan.Request.Values["username"])
	waiting, err := reader.serversWaitingFor(username, servers)
	if err != nil || len(waiting) == 0 {
		return nil
	}
	return fmt.Errorf("stopped; the change of user %s is saved and waits on %s: finish it with %s", username, strings.Join(waiting, ", "), deployCommands(waiting))
}

// takeServerIntoUse gives a disabled server the users of the enabled ones and enables it.
func (a *App) takeServerIntoUse(srv model.Server) (removed []string, err error) {
	peers, err := a.listEnabledServersByRole(srv.NormalizedRole())
	if err != nil {
		return nil, err
	}
	peers = append(peers, srv)
	if err := ensureRealityParityForServers(peers); err != nil {
		return nil, err
	}
	if srv.IsVPN() {
		if err := ensureVLESSEncryptionParityForServers(peers); err != nil {
			return nil, err
		}
	}
	wanted, err := a.canonicalUsersOnServer(srv)
	if err != nil {
		return nil, err
	}
	changes := wanted.changes
	changes.EnableServer = srv.ID
	for _, u := range changes.Delete {
		removed = append(removed, u.Username)
	}
	if a.dryRun {
		return removed, nil
	}
	return removed, a.store.SaveUserChanges(a.ctx, changes)
}

// partialUserChange explains a user change that did not reach every server. It returns nil when
// the servers are not the reason that the job failed.
func (a *App) partialUserChange(plan operations.Plan, job operations.Job, cause func(job, target string) error) error {
	store, err := local.OpenReadOnly(a.ctx, a.dataDir)
	if err != nil {
		return nil
	}
	defer store.Close()
	reader := &App{ctx: a.ctx, store: store}
	username := strings.TrimSpace(plan.Request.Values["username"])
	saved := savedUserChange(plan.Action)
	var done, failed, waiting []string
	for _, step := range job.Steps {
		raw, node := strings.CutPrefix(step.Target.ID, "node-")
		if !node {
			continue
		}
		if step.State == "queued" {
			// The job stopped before it saved the change or reached this server.
			return nil
		}
		if step.State == "succeeded" {
			done = append(done, step.Target.Name)
			continue
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil
		}
		srv, err := store.GetServerByID(a.ctx, id)
		if err != nil {
			return nil
		}
		waits, err := reader.serversWaitingFor(username, []model.Server{*srv})
		if err != nil {
			return nil
		}
		label, text := "still waits", step.Code
		if saved && len(waits) == 0 {
			label = "has the change, but was not checked"
		}
		if err := cause(job.ID, step.Target.ID); err != nil {
			text = shortCause(errorDetail(err))
		}
		if srv.LastDeployAt == nil {
			text = fmt.Sprintf("XrayKeeper is not installed there yet; `xraykeeper server init %s` applies the change", srv.Name)
		} else {
			waiting = append(waiting, waits...)
		}
		failed = append(failed, fmt.Sprintf("  %s: %s (%s)", label, srv.Name, text))
	}
	if len(failed) == 0 {
		return nil
	}
	lines := []string{fmt.Sprintf("the change of user %s is saved, but not every server confirmed it", username)}
	if !saved {
		lines[0] = fmt.Sprintf("the traffic block of user %s was not removed on every server", username)
	}
	if len(done) > 0 {
		lines = append(lines, "  done: "+strings.Join(done, ", "))
	}
	lines = append(lines, failed...)
	switch {
	case !saved:
		lines = append(lines, "Run the same command again when the server answers.")
	case len(waiting) == 0:
	case subscriptionUserAction(plan.Action) == "user.add":
		lines = append(lines, "When the server answers, run "+deployCommands(waiting)+".")
	default:
		lines = append(lines, "When the server answers, run the same command again or "+deployCommands(waiting)+".")
	}
	if plan.Action == createSubscription {
		lines = append(lines, fmt.Sprintf("Then issue the subscription with `xraykeeper user subscription issue --username %s`.", username))
	}
	return errors.New(strings.Join(lines, "\n"))
}

// shortCause keeps the message of an error on one line of a sensible length.
func shortCause(err error) string {
	text := strings.Join(strings.Fields(err.Error()), " ")
	if runes := []rune(text); len(runes) > 300 {
		text = string(runes[:300]) + "..."
	}
	return text
}

// fetchUserStatus reads the users that the agent knows.
func (a *App) fetchUserStatus(srv model.Server) (model.UserStatusResponse, error) {
	var status model.UserStatusResponse
	raw, err := a.fetchRemoteAgent(srv, "GET", a.agentURL("/users/status"), nil)
	if err != nil {
		return status, err
	}
	if json.Unmarshal(raw, &status) != nil {
		return status, errors.New("APPLY_UNVERIFIED")
	}
	return status, nil
}

// userApplied reports whether the server runs the user as the local state wants.
func userApplied(want model.User, live model.UserAccessStatus) bool {
	effective := effectiveUserEnabled(want)
	limit := limitOf(want)
	if limit == 0 {
		limit = stats.DefaultWindow30DQuotaBytes
	}
	if effective && (live.QuotaEnabled != want.QuotaEnabled || want.QuotaEnabled && live.Window30DQuotaByte != limit) {
		return false
	}
	if live.UUID != want.UUID || live.Email != want.Email || live.Enabled != want.Enabled || live.EffectiveEnabled != effective ||
		live.ExpiryDate != model.ExpiryDateString(want.ExpiryDate) {
		return false
	}
	if !effective {
		return !live.HasRuntimeIdentity
	}
	return live.HasRuntimeIdentity || live.BlockedByQuota
}

// verifyUsers checks on the server the user of the operation and every other user that this
// step applied.
func (a *App) verifyUsers(srv model.Server, action, username string) error {
	status, err := a.fetchUserStatus(srv)
	if err != nil {
		return err
	}
	names := []string{username}
	for _, p := range a.appliedUsers {
		if !slices.Contains(names, p.Username) {
			names = append(names, p.Username)
		}
	}
	for _, name := range names {
		i := slices.IndexFunc(status.Users, func(s model.UserAccessStatus) bool { return s.Username == name })
		want, err := a.store.GetUser(a.ctx, srv.ID, name)
		if isNotFoundErr(err) && (action == "user.rm" || name != username) {
			if i >= 0 && (status.Users[i].HasRuntimeIdentity || status.Users[i].EffectiveEnabled) {
				return errors.New("APPLY_UNVERIFIED")
			}
			continue
		}
		if err != nil {
			return err
		}
		if i < 0 || !userApplied(*want, status.Users[i]) {
			return errors.New("APPLY_UNVERIFIED")
		}
	}
	return nil
}

// pendResumedChange lets a resumed step apply its user again when nothing waits for it: a job
// of an older version did not record that, and a stopped step may have changed only a part.
func (a *App) pendResumedChange(p operations.Plan) error {
	username := p.Request.Values["username"]
	pending, err := a.store.ListPendingUserChanges(a.ctx, a.operationTarget)
	if err != nil || slices.ContainsFunc(pending, func(c local.PendingUserChange) bool { return c.Username == username }) {
		return err
	}
	user, err := a.store.GetUser(a.ctx, a.operationTarget, username)
	if isNotFoundErr(err) {
		var before controlSnapshot
		if json.Unmarshal(p.Snapshot, &before) != nil {
			return operations.ErrUnavailable
		}
		i := slices.IndexFunc(before.Users, func(u model.User) bool { return u.ServerID == a.operationTarget && u.Username == username })
		if i < 0 {
			return nil
		}
		user = &before.Users[i]
	} else if err != nil {
		return err
	}
	return a.store.SaveUserChanges(a.ctx, local.UserChanges{Pending: []local.PendingUserChange{{
		ServerID: a.operationTarget, Username: username, UUID: user.UUID, Email: user.Email, Access: true, Quota: p.Action == "user.quota-set",
	}}})
}

// compareRestoredUsers reports which users a restored backup has in an older state.
func (a *App) compareRestoredUsers() string {
	srv, err := a.store.GetServerByID(a.ctx, a.operationTarget)
	if err != nil {
		return ""
	}
	names, err := a.pendUsersAfterRestore(*srv)
	if err != nil {
		a.log().Warn("users not compared after the restore", "server", srv.Name, "error", err)
		return fmt.Sprintf("warning: the users of the backup could not be compared with the current ones; people removed since then may have access until `xraykeeper deploy %s`", srv.Name)
	}
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("users that changed since this backup: %s; run `xraykeeper deploy %s` to apply their current state", strings.Join(names, ", "), srv.Name)
}
