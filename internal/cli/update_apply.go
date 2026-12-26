package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/haproxy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

// updateRollbackTimeout bounds the return to the backup after a failed update or deploy.
const updateRollbackTimeout = 25 * time.Minute

// updateReconnects and updateReconnectDelay bound the wait for a server that stopped answering
// during its update or deploy.
const (
	updateReconnects     = 30
	updateReconnectDelay = 10 * time.Second
)

// updateCheckRetries and updateCheckDelay give services that have just started time to settle.
const (
	updateCheckRetries = 4
	updateCheckDelay   = 5 * time.Second
)

// say reports a step of an update or deploy as it happens: a server takes minutes.
func (a *App) say(server, format string, args ...any) {
	out := a.output()
	if a.live != nil {
		out = a.live
	}
	fmt.Fprintf(out, "%s: %s\n", server, fmt.Sprintf(format, args...))
}

// warn is say for a text that the operator must see also when the operation fails: only the live
// output shows the steps of a failed operation.
func (a *App) warn(server, format string, args ...any) {
	a.say(server, format, args...)
	if a.live == nil {
		a.warnings = append(a.warnings, server+": "+fmt.Sprintf(format, args...))
	}
}

// updateServer updates one server under the operation lock, after the operation has made and
// verified its backup. A failure after the runtime changed returns the server to that backup.
func (a *App) updateServer(srv model.Server) error {
	u, err := a.updateState(srv)
	if err != nil {
		return err
	}
	switch u.State {
	case updateCurrent:
		a.say(srv.Name, "already up to date")
		return nil
	case updateAvailable:
	default:
		return errors.New(u.summary())
	}
	a.say(srv.Name, "checking before the update")
	known := a.certificateProblem(srv)
	if err := a.updateHealth(srv.Name, 1, known); err != nil {
		return fmt.Errorf("%s was not changed: it already has a problem: %w; fix it first, see `xraykeeper doctor %s`", srv.Name, err, srv.Name)
	}
	pools, err := a.updatePools(srv, u.targetXray)
	if err != nil {
		return fmt.Errorf("%s was not changed: %w", srv.Name, err)
	}
	if a.restoreArchive == "" {
		return fmt.Errorf("%s was not changed: it changed while the update started and has no fresh backup; run the update again", srv.Name)
	}
	before, err := a.newRestorePoint(srv)
	if err != nil {
		return fmt.Errorf("%s was not changed: %w", srv.Name, err)
	}

	a.say(srv.Name, "updating: %s", strings.TrimPrefix(u.summary(), srv.Name+": "))
	next := srv
	if next.XrayVersion != u.targetXray {
		next.XrayVersion = u.targetXray
		if err := a.store.UpdateServer(a.ctx, &next); err != nil {
			return err
		}
	}
	err = a.deployUnchecked(next, false)
	if err != nil && !a.runtimeChanged {
		if e := a.keepingContext(func() error { return a.store.UpdateServer(a.ctx, &srv) }); e != nil {
			return errors.Join(err, fmt.Errorf("restore the saved Xray version %s: %w", srv.XrayVersion, e))
		}
		return fmt.Errorf("%s was not changed: %w", srv.Name, err)
	}
	if err == nil {
		a.say(srv.Name, "checking after the update")
		err = a.verifyUpdate(next, pools, known)
	}
	if err == nil {
		a.say(srv.Name, "updated")
		return nil
	}
	return a.returnToBackup("update", srv, before, err, func() error { return a.store.UpdateServer(a.ctx, &srv) })
}

// keepingContext runs fn with a context that a lost connection or a canceled command does not end.
func (a *App) keepingContext(fn func() error) error {
	previous := a.ctx
	ctx, cancel := context.WithTimeout(context.WithoutCancel(previous), updateRollbackTimeout)
	defer cancel()
	a.ctx = ctx
	defer func() { a.ctx = previous }()
	return fn()
}

// doctorProblems runs doctor and returns what fails, each with its text. The key of a service is the
// same in every state; another problem of a check has another key.
func (a *App) doctorProblems(name string) (map[string]string, error) {
	report, err := a.runDoctor(name, doctorOptions{})
	if err != nil {
		return nil, err
	}
	problems := map[string]string{}
	for _, check := range report.Checks {
		// A service that restarts again and again is only a warning for doctor.
		for part, state := range check.Failing {
			problems[check.Name+": "+part] = fmt.Sprintf("%s: %s %s", check.Name, part, state)
		}
		if text := check.Name + ": " + check.Message; check.Status == doctor.StatusFail && len(check.Failing) == 0 {
			problems[text] = text
		}
	}
	return problems, nil
}

// certificateProblem returns the names of the checks that fail because of the certificate. An update does not
// touch the certificate, and a server without a good one needs security updates like any other. But
// it restarts Xray: while Xray still has a good certificate in memory and the files are bad, the
// failed check stands and stops the update, or it would cut off everyone.
func (a *App) certificateProblem(srv model.Server) map[string]string {
	if !srv.UsesCertificate() {
		return nil
	}
	domain, now := strings.ToLower(strings.TrimSpace(srv.Domain)), time.Now()
	facts, err := a.certificateFacts(a.newRunner("doctor"), sshFromServer(srv), domain, usesSelfSNIProfile(srv))
	if err != nil {
		return nil // doctor reports it
	}
	check := judgeCertificate(srv, domain, facts, now)
	if check.Status != doctor.StatusFail || facts.serves(domain, now) && !facts.usable(domain, now) {
		return nil
	}
	a.say(srv.Name, "warning: %s; the update goes on, see `xraykeeper doctor %s`", check.Message, srv.Name)
	// Delivery is checked over HTTPS, so it fails with the certificate.
	return map[string]string{certificateCheckName: check.Message, deliveryCheckName: check.Message}
}

// updateHealth runs doctor and returns the failing checks as an error. The known ones do not count,
// but they are named. A known name without a problem stands for every problem of this check.
func (a *App) updateHealth(name string, attempts int, known map[string]string) error {
	var failed error
	for attempt := range attempts {
		if attempt > 0 {
			a.sleep(updateCheckDelay)
		}
		if err := a.ctx.Err(); err != nil {
			return errors.New("the command was interrupted or lost the connection")
		}
		failing, err := a.doctorProblems(name)
		if err != nil {
			return err
		}
		var problems, remaining []string
		for _, key := range sortedKeys(failing) {
			check, _, _ := strings.Cut(key, ": ")
			_, same := known[key]
			if _, whole := known[check]; same || whole {
				remaining = append(remaining, failing[key])
			} else {
				problems = append(problems, failing[key])
			}
		}
		if len(problems) == 0 {
			for _, text := range remaining {
				a.say(name, "still not solved: %s; see `xraykeeper doctor %s`", text, name)
			}
			return nil
		}
		failed = errors.New(strings.Join(problems, "; "))
	}
	return failed
}

func (a *App) verifyUpdate(srv model.Server, pools []updatePool, known map[string]string) error {
	if err := a.verifyServerOperation(); err != nil {
		return errors.New("one of Xray and xraykeeper-agent did not become ready")
	}
	if err := a.updateHealth(srv.Name, updateCheckRetries, known); err != nil {
		return err
	}
	if srv.IsProxy() && len(pools) == 0 {
		// The entry did not report its pool before. It does now.
		backends, err := a.attachedBackendServers(srv)
		if err != nil {
			return err
		}
		if len(backends) > 0 {
			pools = append(pools, updatePool{entry: srv, needAny: true})
		}
	}
	for _, pool := range pools {
		if err := a.waitForPool(pool); err != nil {
			return err
		}
	}
	return nil
}

// updatePool is the state of one pool entry before the update.
type updatePool struct {
	entry model.Server
	// need are the pool servers that the entry must report as available after the update.
	need map[string]string
	// needAny asks for at least one available server when the state before is not known.
	needAny bool
}

func poolServerID(id int64) string { return fmt.Sprintf("node-%d", id) }

// availableBackends asks an entry which pool servers it can use now. The second result is
// false when the entry was deployed by a version that does not report them.
func (a *App) availableBackends(entry model.Server) (map[string]bool, bool, error) {
	body, err := a.fetchRemoteAgent(entry, "GET", a.agentURL("/ha/status"), nil)
	var answer *agentError
	if errors.As(err, &answer) && answer.status == http.StatusNotFound {
		return nil, false, nil // an agent from before 1.13.0
	}
	if err != nil {
		return nil, false, err
	}
	var status haproxy.Status
	if err := json.Unmarshal(body, &status); err != nil {
		return nil, false, err
	}
	if !status.Supported || status.Code == "HA_CONFIG_UPDATE_REQUIRED" {
		return nil, false, nil
	}
	if status.Code != "" {
		return nil, false, fmt.Errorf("the pool state is unknown (%s)", status.Code)
	}
	available := map[string]bool{}
	for _, backend := range status.Backends {
		available[backend.ServerID] = backend.Available != nil && *backend.Available
	}
	return available, true, nil
}

// updatePools reads the pools that the update of srv touches. It refuses to restart a pool
// server while no other one can take its users.
func (a *App) updatePools(srv model.Server, targetXray string) ([]updatePool, error) {
	entries := []int64{srv.ID}
	if !srv.IsProxy() {
		var err error
		if entries, err = a.store.BackendEntryServers(a.ctx, srv.ID); err != nil {
			return nil, err
		}
	}
	var pools []updatePool
	for _, id := range entries {
		entry, err := a.store.GetServerByID(a.ctx, id)
		if err != nil {
			return nil, err
		}
		if !entry.Enabled || entry.LastDeployAt == nil {
			continue
		}
		if !srv.IsProxy() && entryTooOld(*entry, targetXray) {
			return nil, fmt.Errorf("the entry %s runs Xray %s, which cannot connect to the new one; run `xraykeeper update apply %s` first", entry.Name, entry.XrayVersion, entry.Name)
		}
		backends, err := a.attachedBackendServers(*entry)
		if err != nil {
			return nil, err
		}
		available, supported, err := a.availableBackends(*entry)
		if err != nil {
			return nil, fmt.Errorf("pool entry %s does not report its servers: %w; see `xraykeeper doctor %s`", entry.Name, err, entry.Name)
		}
		if !supported {
			a.say(srv.Name, "entry %s does not report its pool yet, so the pool is not checked", entry.Name)
			continue
		}
		pool := updatePool{entry: *entry, need: map[string]string{}}
		others := 0
		for _, backend := range backends {
			key := poolServerID(backend.ID)
			switch {
			case srv.IsProxy():
				if available[key] {
					pool.need[key] = backend.Name
				}
			case backend.ID == srv.ID:
				pool.need[key] = backend.Name
			case available[key]:
				others++
			}
		}
		if !srv.IsProxy() && others == 0 {
			if len(backends) > 1 {
				return nil, fmt.Errorf("no other server of the pool behind %s is available, so the update would disconnect its users", entry.Name)
			}
			a.say(srv.Name, "it is the only server behind %s; its users are disconnected for a moment", entry.Name)
		}
		pools = append(pools, pool)
	}
	return pools, nil
}

// waitForPool waits until the entry can use the pool servers again.
func (a *App) waitForPool(pool updatePool) error {
	deadline := time.Now().Add(haVerifyTimeout)
	for {
		available, supported, err := a.availableBackends(pool.entry)
		var missing []string
		for _, key := range sortedKeys(pool.need) {
			if !available[key] {
				missing = append(missing, pool.need[key])
			}
		}
		if pool.needAny && !slices.Contains(slices.Collect(maps.Values(available)), true) {
			missing = append(missing, "any server of its pool")
		}
		if err == nil && supported && len(missing) == 0 {
			return nil
		}
		if a.ctx.Err() != nil || time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("entry %s does not report its pool: %w", pool.entry.Name, err)
			}
			if !supported {
				return fmt.Errorf("entry %s does not report its pool", pool.entry.Name)
			}
			return fmt.Errorf("entry %s cannot use %s", pool.entry.Name, strings.Join(missing, ", "))
		}
		a.sleep(time.Second)
	}
}

// reconnect waits until the server answers again and returns the release of the operation lock,
// which it takes again when the connection that held it is gone.
func (a *App) reconnect(lease context.Context, srv model.Server, started time.Time) (func(), error) {
	keep := func() {}
	runner, cfg := a.newRunner("update.reconnect"), sshFromServer(srv)
	for attempt := 1; ; attempt++ {
		_, err := runner.Exec(a.ctx, cfg, "true")
		if err == nil {
			break
		}
		if attempt == updateReconnects || a.ctx.Err() != nil {
			return keep, fmt.Errorf("the server does not answer: %w", err)
		}
		if attempt == 1 {
			a.say(srv.Name, "the server does not answer; trying again for a few minutes")
		}
		a.sleep(updateReconnectDelay)
	}
	if lease.Err() == nil {
		return keep, nil
	}
	for attempt := 1; ; attempt++ {
		// The server can keep the lock of a dead connection for hours. This update had the lock
		// all the time, so a holder that is older than the update is its own lost session.
		if _, err := runner.Exec(a.ctx, cfg, dropStaleLockCommand(time.Since(started))); err != nil {
			a.log().Debug("look for a lost session with the lock", "server", srv.Name, "error", err)
		}
		_, release, err := runner.Lock(a.ctx, cfg)
		if err == nil {
			return release, nil
		}
		if attempt == updateReconnects || a.ctx.Err() != nil {
			return keep, errors.New("another command changes this server now")
		}
		a.sleep(updateReconnectDelay)
	}
}

// dropStaleLockCommand ends the processes that hold the operation lock and are at least that old.
func dropStaleLockCommand(age time.Duration) string {
	return fmt.Sprintf(`sudo -n sh -c 'for d in /proc/[0-9]*; do for f in "$d"/fd/*; do
if [ "$f" -ef %s ]; then
  age=$(ps -o etimes= -p "${d#/proc/}" | tr -d " ")
  if [ "${age:-0}" -gt %d ]; then kill "${d#/proc/}"; fi
  break
fi
done; done'`, ssh.LockFile, int(age.Seconds())+1)
}
