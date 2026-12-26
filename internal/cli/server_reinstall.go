package cli

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
	"xraykeeper/internal/xraycfg"
)

const presenceTimeout = 30 * time.Second

// quotaStatusError marks a render that stopped because the agent did not report who is over
// the traffic limit.
type quotaStatusError struct{ error }

func (e *quotaStatusError) Unwrap() error { return e.error }

// serverPresence asks the server how much of XrayKeeper it has. An SSH failure is an error, never an
// empty server.
func (a *App) serverPresence(srv model.Server) (deploy.Presence, error) {
	res, err := a.execRemote(a.newRunner("server.detect"), sshFromServer(srv), presenceTimeout, deploy.PresenceCommand())
	if err != nil {
		return deploy.PresenceUnknown, fmt.Errorf("check whether XrayKeeper is installed on %s: %w", srv.Host, err)
	}
	return deploy.ParsePresence(res.Stdout), nil
}

// prepareReinstall lets an install start from the local state when the server was deployed before
// and has nothing of XrayKeeper now: the provider reinstalled it, or `server set-host` moved the record
// to a new host. The traffic state is gone together with the agent, so there is nothing to ask
// for. The saved deploy record is dropped, so an install that fails halfway can be repeated.
// The result tells whether a server that was deployed before still has parts of XrayKeeper.
func (a *App) prepareReinstall(srv *model.Server) (bool, error) {
	if srv.LastDeployAt == nil || a.dryRun {
		return false, nil
	}
	presence, err := a.serverPresence(*srv)
	if err != nil {
		return false, err
	}
	if presence != deploy.PresenceAbsent {
		return true, nil
	}
	delivers, err := a.store.SubscriptionDelivery(a.ctx, srv.ID)
	if err != nil {
		return false, err
	}
	if err := a.store.ClearDeploy(a.ctx, srv.ID); err != nil {
		return false, err
	}
	srv.LastDeployAt = nil
	out := a.output()
	fmt.Fprintf(out, "nothing of XrayKeeper is on %s (%s): installing it again from the state on this computer, with the same users and keys\n", srv.Name, srv.Host)
	if settings, err := a.settingsOf(*srv); err == nil && !settings.recorded {
		fmt.Fprintln(out, "warning: the settings of the old installation (Telegram bot, security profile, diagnostics, images) were not saved in this workspace; this one uses the variables of this terminal and the default values")
	}
	fmt.Fprintln(out, "warning: the traffic counters of this server are lost; every user starts from zero, and users who were over their traffic limit have access again")
	if delivers {
		fmt.Fprintln(out, "subscriptions are copied to the server again; device activations made since the last sync are lost")
	}
	return false, nil
}

// refuseOtherInstall stops a change on a server that was not installed from here yet and already runs
// for another workspace: it would end every link of the users there. An install of this workspace that
// was interrupted may continue.
func (a *App) refuseOtherInstall(srv model.Server) error {
	if srv.LastDeployAt != nil || a.dryRun || a.offlineSSH {
		return nil
	}
	if err := a.refuseUnacceptedServer(srv); err != nil {
		return err
	}
	return a.requireOwnServer(srv)
}

// requireOwnServer passes for a server without XrayKeeper and for one with the REALITY key or the agent
// token of this workspace. Either is enough: a profile set may have no REALITY, and keys can be changed.
func (a *App) requireOwnServer(srv model.Server) error {
	res, err := a.execRemote(a.newRunner("server.detect"), sshFromServer(srv), presenceTimeout, deploy.OwnerCommand())
	if err != nil {
		return fmt.Errorf("check whether XrayKeeper is installed on %s: %w", srv.Host, err)
	}
	token, err := a.agentToken()
	if err != nil {
		return err
	}
	found := strings.Fields(res.Stdout)
	for _, own := range []string{"none", util.SHA256Bytes([]byte(xraycfg.NormalizeRealityKey(srv.RealityPrivateKey))), util.SHA256Bytes([]byte(token))} {
		if slices.Contains(found, own) {
			return nil
		}
	}
	return &detailedError{code: "SERVER_IN_USE", detail: fmt.Errorf("%s already runs XrayKeeper that this workspace did not install; nothing was changed there. Installing over it would end every link of its users", srv.Host)}
}

// refuseEmptyServer stops a deploy to a server without XrayKeeper: only `server init` prepares Docker
// and says what is lost.
func refuseEmptyServer(srv model.Server) error {
	return fmt.Errorf("nothing of XrayKeeper is on %s (%s): it is new or was reinstalled; install it with `xraykeeper server init %s`", srv.Name, srv.Host, srv.Name)
}

// explainNotEmpty says why init did not treat the server as reinstalled.
func explainNotEmpty(srv model.Server, err error) error {
	var status *quotaStatusError
	if !errors.As(err, &status) {
		return err
	}
	return fmt.Errorf("%w; %s was not installed anew, because it is not proven empty and users over their traffic limit could get access back. Start XrayKeeper there with `xraykeeper restart %s` or restore a backup; for a reinstalled server see docs/upgrades.md", err, srv.Name, srv.Name)
}

// explainHostKey adds what to do when the server shows an SSH host key that is not trusted,
// which is expected after a reinstall.
func explainHostKey(srv model.Server, cause error) error {
	if !strings.Contains(cause.Error(), "Host key verification failed") {
		return fmt.Errorf("%s: %w", srv.Name, cause)
	}
	port := ""
	if srv.SSHPort != 0 && srv.SSHPort != 22 {
		port = fmt.Sprintf(" --ssh-port %d", srv.SSHPort)
	}
	return &detailedError{code: cmp.Or(errtext.Code(cause), "SSH_HOST_KEY_CHANGED"), detail: fmt.Errorf("the SSH host key of %s (%s) is not the trusted one. This is expected only after a reinstall: run `xraykeeper server inspect --host %s%s`, compare the fingerprint with the provider's console, then run `xraykeeper server set-ssh %s --trust-fingerprint <SHA256:...>`", srv.Name, srv.Host, srv.Host, port, srv.Name)}
}
