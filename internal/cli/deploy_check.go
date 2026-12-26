package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"xraykeeper/internal/backup"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/telegrambot"
	"xraykeeper/internal/util"
)

// returnsToBackup lists the operations that replace the stack of a server. When one of them breaks
// a working server, or is interrupted in the middle, the server returns to the backup first.
func returnsToBackup(action string) bool {
	switch action {
	case "update.apply", "deploy", "server.init", "server.ha-apply", "server.monitor.telegram-setup":
		return true
	}
	return false
}

// initOrDeployServer deploys and checks the server before and after. A deploy that breaks a working
// server returns it to the backup of the same operation. Without such a backup there is nothing to
// return to: a preview and the first installation.
func (a *App) initOrDeployServer(srv model.Server, bootstrap bool) error {
	if err := a.checkedDeploy(srv, bootstrap); err != nil {
		return err
	}
	if !a.dryRun {
		fmt.Fprintln(a.output(), "deploy complete")
	}
	return nil
}

func (a *App) checkedDeploy(srv model.Server, bootstrap bool) error {
	if a.dryRun || a.restoreArchive == "" {
		return a.deployUnchecked(srv, bootstrap)
	}
	a.say(srv.Name, "checking before the deploy")
	before, err := a.deployHealth(srv)
	if err != nil {
		return err
	}
	point, err := a.newRestorePoint(srv)
	if err != nil {
		return err
	}
	a.say(srv.Name, "deploying")
	err = a.deployUnchecked(srv, bootstrap)
	if err != nil && !a.runtimeChanged {
		return err
	}
	if err == nil && before.works {
		a.say(srv.Name, "checking after the deploy")
		err = a.verifyDeploy(srv, before)
	}
	if err != nil && !before.works {
		return fmt.Errorf("the deploy of %s failed: %w; Xray or xraykeeper-agent did not answer before it, so the server was not returned to that state. To return to it, run `xraykeeper server restore %s --remote-path %s`", srv.Name, err, srv.Name, point.archive)
	}
	if err == nil {
		return nil
	}
	return a.returnToBackup("deploy", srv, point, err, nil)
}

// deployHealth is the state of a server before a deploy. A deploy is often the repair of a
// problem, so it does not stop for one; it only must not add another.
type deployHealth struct {
	works   bool              // Xray and the agent answer
	failing map[string]string // what doctor finds already
	pool    updatePool        // of an entry: the servers it can use
}

func (a *App) deployHealth(srv model.Server) (deployHealth, error) {
	health := deployHealth{works: a.runtimeAnswers(srv)}
	if !health.works {
		a.say(srv.Name, "Xray or xraykeeper-agent does not answer now, so a failed deploy does not return to this state")
		return health, nil
	}
	var err error
	if health.failing, err = a.doctorProblems(srv.Name); err != nil {
		return health, err
	}
	a.dropNewDemands(srv, health.failing)
	for _, key := range sortedKeys(health.failing) {
		a.say(srv.Name, "already before the deploy: %s", health.failing[key])
	}
	if !srv.IsProxy() {
		// A changed key or profile of a pool server reaches its entry with the next deploy of the
		// entry, so an entry that loses this server now is not a failure.
		return health, nil
	}
	available, supported, err := a.availableBackends(srv)
	if err != nil || !supported {
		return health, nil
	}
	backends, err := a.attachedBackendServers(srv)
	if err != nil {
		return health, err
	}
	health.pool = updatePool{entry: srv, need: map[string]string{}}
	for _, backend := range backends {
		if key := poolServerID(backend.ID); available[key] {
			health.pool.need[key] = backend.Name
		}
	}
	return health, nil
}

// dropNewDemands removes the problems that exist only because doctor checks the settings saved here,
// which the server does not run yet: a deploy that brings a new service must also bring it to work.
func (a *App) dropNewDemands(srv model.Server, problems map[string]string) {
	var ran []doctor.ServiceState
	res, err := a.execRemote(a.newRunner("deploy.services"), sshFromServer(srv), 25*time.Second, composeStatesCommand())
	if err == nil {
		ran, err = doctor.ParseComposePS(res.Stdout)
	}
	hadService := func(name string) bool {
		return err != nil || slices.ContainsFunc(ran, func(s doctor.ServiceState) bool { return s.Service == name })
	}
	maps.DeleteFunc(problems, func(key, text string) bool {
		name, _, _ := strings.Cut(key, ": ")
		switch name {
		case composeCheckName:
			return strings.HasSuffix(text, " "+serviceMissing)
		case filesCheckName, identityCheckName:
			return true // every deploy writes them
		case deliveryCheckName:
			return !hadService(deliveryServiceName)
		case certificateCheckName:
			return !a.usedCertificate(srv)
		}
		return false
	})
}

const deliveryServiceName = "xraykeeper-delivery"

// usedCertificate reports whether the server has a profile with a certificate already. A server that
// does not tell counts as one that has.
func (a *App) usedCertificate(srv model.Server) bool {
	live, err := a.deployedServer(srv)
	return err != nil || live.UsesCertificate()
}

// runtimeAnswers tells whether Xray and the agent are up. One lost answer is no reason to leave the
// server without a return to its backup.
func (a *App) runtimeAnswers(srv model.Server) bool {
	for attempt := range 3 {
		if attempt > 0 {
			a.sleep(updateCheckDelay)
		}
		raw, err := a.fetchRemoteAgent(srv, "GET", a.agentURL("/health"), nil)
		var health agentHealth
		if err == nil && json.Unmarshal(raw, &health) == nil && health.XrayAPIReachable != nil && *health.XrayAPIReachable {
			return true
		}
	}
	return false
}

func (a *App) verifyDeploy(srv model.Server, before deployHealth) error {
	if err := a.verifyServerOperation(); err != nil {
		return errors.New("one of Xray and xraykeeper-agent did not become ready")
	}
	if err := a.updateHealth(srv.Name, updateCheckRetries, before.failing); err != nil {
		return err
	}
	if len(before.pool.need) == 0 {
		return nil
	}
	return a.waitForPool(before.pool)
}

// restorePoint is what a return to the backup needs.
type restorePoint struct {
	archive  string    // on the server
	started  time.Time // by the wall clock, which goes on while the computer sleeps
	deployed local.DeployRecord
	revision *model.DeployRevision
	routes   []int64 // backends that the entry may use
}

func (a *App) newRestorePoint(srv model.Server) (restorePoint, error) {
	point := restorePoint{archive: a.restoreArchive, started: time.Now().Round(0)}
	var err error
	if point.deployed, err = a.store.DeployRecord(a.ctx, srv.ID); err != nil {
		return point, err
	}
	// The deploy can add users that the backup does not have. After the return the server then
	// differs from the local record, so its state is not known. The deploy reports an error here.
	if wanted, err := a.canonicalUsersOnServer(srv); err != nil || !wanted.changes.Empty() {
		point.deployed.Settings = ""
	}
	if point.routes, err = a.store.ProxyRoutes(a.ctx, srv.ID); err != nil {
		return point, err
	}
	point.revision, err = a.store.LatestDeployRevision(a.ctx, srv.ID)
	return point, err
}

// returnToBackup ends a failed update or deploy: the server gets the backup of this operation. undo,
// if set, takes back what the operation saved locally.
func (a *App) returnToBackup(what string, srv model.Server, before restorePoint, cause error, undo func() error) error {
	a.warn(srv.Name, "the %s failed; returning to the backup", what)
	lease := a.ctx
	var access error
	if e := a.keepingContext(func() (err error) {
		access, err = a.rollback(lease, what, srv, before, undo)
		return err
	}); e != nil {
		return fmt.Errorf("the %s of %s failed: %w; the return to the backup failed too: %w; restore it with `xraykeeper server restore %s --remote-path %s`", what, srv.Name, cause, e, srv.Name, before.archive)
	}
	if access != nil && a.live == nil {
		// Desk shows the warnings of a failed operation, but not its error.
		a.warnings = append(a.warnings, srv.Name+": "+accessWarning(srv, access))
	}
	a.warn(srv.Name, "works again as before the %s", what)
	if access != nil {
		cause = fmt.Errorf("%w; %s", cause, accessWarning(srv, access))
	}
	if what == "deploy" {
		return fmt.Errorf("the deploy of %s failed and was rolled back: %w; the server works as before, and the settings saved on this computer stay: correct them if they are the reason and run `xraykeeper deploy %s` again", srv.Name, cause, srv.Name)
	}
	return fmt.Errorf("the %s of %s failed and was rolled back: %w", what, srv.Name, cause)
}

// rollback returns the server and its local record to the state before the operation. The lease is
// the context of the operation lock; it ends when the connection is lost. access is set when the
// server works again, but people who were removed since the backup can have access to it.
func (a *App) rollback(lease context.Context, what string, srv model.Server, point restorePoint, undo func() error) (access, err error) {
	defer func() {
		event := telegrambot.NotifyEvent{Event: "restore", Status: "success", Severity: "warning", Source: "xraykeeper-cli", Message: fmt.Sprintf("server=%s host=%s %s rolled back", srv.Name, srv.Host, what)}
		if err != nil {
			event.Status, event.Severity, event.Message = "failure", "error", err.Error()
		} else if access != nil {
			event.Severity, event.Message = "error", event.Message+"; "+accessWarning(srv, access)
		}
		a.sendTelegramNotifyEvent(srv, event)
	}()
	// The local record goes back first: whatever happens next, a later deploy must not repeat
	// the version that failed.
	if undo != nil {
		if err := undo(); err != nil {
			return nil, err
		}
	}
	if err := a.store.ClearDeploySettings(a.ctx, srv.ID); err != nil {
		return nil, err
	}
	// The entry of the backup routes to the servers from before.
	if err := a.store.AddProxyRoutes(a.ctx, srv.ID, point.routes); err != nil {
		return nil, err
	}
	release, err := a.reconnect(lease, srv, point.started)
	if err != nil {
		return nil, err
	}
	defer release()
	runner, cfg := a.newRunner("operation.rollback"), sshFromServer(srv)
	a.saveActivations(srv)
	if err := backup.RemoteReturn(a.ctx, runner, cfg, srv, point.archive); err != nil {
		return nil, err
	}
	// The restore starts the VPN services only; this also recreates the monitoring stack.
	if err := deploy.UpRemote(a.ctx, runner, cfg); err != nil {
		return nil, err
	}
	if err := a.verifyServerOperation(); err != nil {
		return nil, err
	}
	if err := a.store.RestoreDeployRecord(a.ctx, srv.ID, point.deployed); err != nil {
		return nil, err
	}
	revision := &model.DeployRevision{ServerID: srv.ID, Revision: util.NowUTC().Format("20060102T150405"), AppliedAt: util.NowUTC(), Status: "rolled back"}
	if point.revision != nil {
		revision.ConfigHash, revision.AppliedBy, revision.Description = point.revision.ConfigHash, point.revision.AppliedBy, point.revision.Description
	}
	if err := a.store.AddDeployRevision(a.ctx, revision); err != nil {
		return nil, err
	}
	return a.refreshAfterRollback(srv), nil
}

// saveActivations copies the devices that were activated on the server since the backup, which the
// return would forget. The subscriptions that go back there afterwards have them.
func (a *App) saveActivations(srv model.Server) {
	if on, err := a.store.SubscriptionDelivery(a.ctx, srv.ID); err != nil || !on {
		return
	}
	if err := a.pullDeliveryClaims(srv); err != nil {
		a.warn(srv.Name, "warning: devices that were activated in the last minutes could not be saved: %v; their users need a new setup code (`xraykeeper user invite`)", err)
	}
}

// refreshAfterRollback brings back what changed between the backup and the return to it. The server
// works already, so a problem here is only reported. The error means that people who were removed
// can have access again.
func (a *App) refreshAfterRollback(srv model.Server) error {
	names, access := a.alignRestoredUsers(srv)
	if len(names) > 0 {
		a.warn(srv.Name, "changes of these users wait for the next deploy: %s", strings.Join(names, ", "))
	}
	if on, err := a.store.SubscriptionDelivery(a.ctx, srv.ID); err != nil || !on {
		return access
	}
	if err := a.pushSubscriptionDelivery(); err != nil {
		a.warn(srv.Name, "warning: subscriptions were not copied to the server; run `xraykeeper subscription sync`")
	}
	return access
}
