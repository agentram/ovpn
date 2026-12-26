package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"
	"xraykeeper/internal/workspacecopy"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const adoptTimeout = 90 * time.Second

// adoption takes a server that XrayKeeper installed from another workspace into this one.
type adoption struct {
	*setup
	accept string
	yes    bool
	// scratch returns the folder for previews, which hold keys. It is the one of the command, so an
	// interrupt removes it.
	scratch func() (string, error)
}

func (a *App) newServerAdoptCmd() *cobra.Command {
	var options setupOptions
	var accept string
	var yes bool
	cmd := &cobra.Command{
		Use:   "adopt",
		Short: "Rebuild the records of an installed server from the server itself",
		Long: `Rebuild the records of an installed server from the server itself, when the workspace is lost.

It reads the users, end dates, limits, keys and settings over SSH, shows them, and saves them after a
question. It changes nothing on the server. With --dry-run it saves nothing either.

If a deploy from here would change something on the server, the server is saved out of use, and deploys
are refused until you accept the differences with --accept. That reads the server again and shows what a
deploy would change now.

The server needs XrayKeeper 2.0 or later.`,
		Example: "  xraykeeper server adopt --host 203.0.113.10 --dry-run\n  xraykeeper server adopt --host 203.0.113.10 --name main\n  xraykeeper server adopt --accept main",
		Args:    cobra.NoArgs,
		// It must not create a workspace before the operator has agreed.
		Annotations: map[string]string{"xraykeeper.local-state": "none"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The checks of a preview are real: only the saving is left out.
			inner := &App{ctx: cmd.Context(), dataDir: a.dataDir, writer: a.output(), logger: a.logger, remoteExecHook: a.remoteExecHook}
			d := &adoption{setup: &setup{App: inner, setupOptions: options, program: "xraykeeper server adopt"}, accept: accept, yes: yes, scratch: a.tempDir}
			if a.stopSignals == nil {
				a.removeOnSignal()
			}
			if term.IsTerminal(int(os.Stdin.Fd())) {
				d.answers = bufio.NewReader(os.Stdin)
			}
			if accept != "" {
				if options.host != "" {
					return errors.New("use --accept alone, with the name of an adopted server")
				}
				return d.acceptDifferences(a.dryRun)
			}
			return d.run(a.dryRun)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&options.host, "host", "", "Address of the server")
	flags.StringVar(&options.name, "name", "", `Name for the server (default "main")`)
	flags.StringVar(&options.domain, "domain", "", "Domain of the server for clients (default: the one that the server uses)")
	flags.StringVar(&options.sshUser, "ssh-user", "root", "SSH user: root, or one with passwordless sudo")
	flags.IntVar(&options.sshPort, "ssh-port", 22, "SSH port")
	flags.StringVar(&options.sshIdentity, "ssh-identity", "", "SSH private key (default: your usual keys)")
	flags.StringVar(&options.fingerprint, "trust-fingerprint", "", "SHA256 fingerprint of the server that you compared with the console of the provider")
	flags.StringVar(&accept, "accept", "", "Accept the differences of this adopted server, so that it can be deployed")
	flags.BoolVar(&yes, "yes", false, "Save or accept without a question")
	return cmd
}

func (d *adoption) run(dryRun bool) error {
	if err := d.ask(&d.host, "host", "Address of the server (IP or name)"); err != nil {
		return err
	}
	if err := ssh.CheckTarget(d.sshUser, d.host); err != nil {
		return err
	}
	if err := d.checkNew(); err != nil {
		return err
	}
	if err := d.confirmHost(); err != nil {
		return err
	}
	// Now the host key is known too.
	if err := d.checkNew(); err != nil {
		return err
	}
	// Without answers a login never installs a key on the server.
	answers := d.answers
	d.answers = nil
	identity, err := d.login()
	d.answers = answers
	if err != nil {
		return err
	}
	base := model.Server{Name: d.name, Host: d.host, Domain: strings.TrimSpace(d.domain), SSHUser: d.sshUser, SSHPort: d.sshPort, SSHIdentityFile: identity, SSHStrictHostKey: true}
	found, err := d.readNew(base)
	if err != nil {
		return err
	}
	plan, err := d.plan(found, base)
	if err != nil {
		return err
	}
	d.show(plan)
	if len(plan.conflicts) > 0 {
		return &detailedError{code: "SERVER_ADOPT_CONFLICT", detail: fmt.Errorf("%s differs from this workspace:\n- %s", d.host, strings.Join(plan.conflicts, "\n- "))}
	}
	if dryRun {
		d.say("\ndry-run: nothing was saved, and nothing was changed on the server")
		return nil
	}
	if err := d.agree("Save this server in the workspace of this computer? [yes/no]", "nothing was saved"); err != nil {
		return err
	}
	if err := util.EnsurePrivateDir(d.dataDir); err != nil {
		return err
	}
	if err := operations.WithWriter(d.dataDir, func() error { return d.save(found, base, plan) }); err != nil {
		if errors.Is(err, operations.ErrBusy) {
			return err
		}
		return fmt.Errorf("nothing was saved: %w", err)
	}
	return nil
}

// checkNew picks the name and refuses a server that this workspace has already.
func (d *adoption) checkNew() error {
	close, err := d.openForReading()
	if err != nil {
		return err
	}
	defer close()
	var servers []model.Server
	if d.store != nil {
		if servers, err = d.store.ListServers(d.ctx); err != nil {
			return err
		}
	}
	if err := d.refuseKnownServer(servers); err != nil {
		return err
	}
	_, err = d.findServer(servers)
	return err
}

func (d *adoption) refuseKnownServer(servers []model.Server) error {
	for _, srv := range servers {
		if !strings.EqualFold(srv.Host, d.host) {
			continue
		}
		if err := d.refuseUnacceptedServer(srv); err != nil {
			return err
		}
		return fmt.Errorf("%s is in your workspace already as %s. To read it again, take it out of the workspace first: `%s`", d.host, srv.Name, d.removeCommand(srv.Name))
	}
	if d.hostKeyLine == "" {
		return nil
	}
	for _, srv := range servers {
		known, err := workspacecopy.ServerHostKeys(d.ctx, srv)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(known, func(line string) bool { return hostKeyOf(line) == hostKeyOf(d.hostKeyLine) }) {
			return fmt.Errorf("%s has the SSH host key of %s (%s), so it is the same server under another address, or a copy of its disk. To read it again, take it out of the workspace first: `%s`. A copy needs a host key of its own", d.host, srv.Name, srv.Host, d.removeCommand(srv.Name))
		}
	}
	return nil
}

// hostKeyOf returns the type and the key of a known_hosts line, without the names of the host.
func hostKeyOf(line string) string {
	fields := strings.Fields(line)
	if len(fields) > 0 && strings.HasPrefix(fields[0], "@") {
		fields = fields[1:]
	}
	if len(fields) < 3 {
		return line
	}
	return fields[1] + " " + fields[2]
}

// openForReading opens the workspace without creating one; the store is nil when there is none.
func (d *adoption) openForReading() (func(), error) {
	if _, err := os.Stat(filepath.Join(d.dataDir, "xraykeeper.db")); errors.Is(err, os.ErrNotExist) {
		d.store = nil
		return func() {}, nil
	}
	store, err := local.OpenReadOnly(d.ctx, d.dataDir)
	if err != nil {
		return nil, err
	}
	d.store = store
	return func() { _ = store.Close(); d.store = nil }, nil
}

// readNew reads a server whose host key the operator has just confirmed.
func (d *adoption) readNew(base model.Server) (*deploy.Installation, error) {
	known, err := os.CreateTemp("", "xraykeeper-known-host-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(known.Name())
	_, err = known.WriteString(d.hostKeyLine + "\n")
	if err := errors.Join(err, known.Close()); err != nil {
		return nil, err
	}
	base.SSHKnownHostsFile = known.Name()
	return d.read(base)
}

// read gets everything from the server with one command, which changes nothing there.
func (d *adoption) read(srv model.Server) (*deploy.Installation, error) {
	runner := d.newReader()
	runner.HideOutput = true // it holds keys and tokens
	runner.MaxOutput = deploy.MaxInstallationBytes
	d.say("Reading the installation. Nothing is changed on the server.")
	res, err := d.execRemote(runner, sshFromServer(srv), adoptTimeout, deploy.ReadInstallationCommand())
	if errors.Is(err, ssh.ErrTooMuchOutput) {
		return nil, fmt.Errorf("the answer of %s is longer than %d MB, so nothing was read. XrayKeeper never writes that much; look at the files in %s there", srv.Host, deploy.MaxInstallationBytes>>20, deploy.RemoteDir)
	}
	if err != nil {
		return nil, fmt.Errorf("read the installation on %s: %w", srv.Host, err)
	}
	found, err := deploy.ParseInstallation(res.Stdout)
	switch {
	case errors.Is(err, deploy.ErrOldInstallation):
		return nil, &detailedError{code: "SERVER_TOO_OLD", detail: fmt.Errorf("%s: %w", srv.Host, err)}
	case errors.Is(err, deploy.ErrNotInstalled):
		return nil, fmt.Errorf("%w (%s). For a new server run `xraykeeper setup`", err, srv.Host)
	case err != nil:
		return nil, fmt.Errorf("read the installation on %s: %w; run the command again", srv.Host, err)
	}
	return found, nil
}

// plan compares the installation with this workspace and with what a deploy would send.
func (d *adoption) plan(found *deploy.Installation, base model.Server) (*adoptPlan, error) {
	plan, err := planAdoption(found, base)
	if err != nil {
		return nil, err
	}
	if d.store == nil {
		close, err := d.openForReading()
		if err != nil {
			return nil, err
		}
		defer close()
	}
	if d.store != nil {
		if err := plan.compare(d.App); err != nil {
			return nil, err
		}
	}
	if len(plan.conflicts) > 0 {
		return plan, nil
	}
	users := make([]model.User, len(plan.users))
	for i, u := range plan.users {
		users[i] = *u
	}
	if err := d.describe(plan, found, plan.server, users, plan.token, plan.settings); err != nil {
		return nil, err
	}
	return plan, nil
}

// describe adds what a deploy of the server with these users would change.
func (d *adoption) describe(plan *adoptPlan, found *deploy.Installation, srv model.Server, users []model.User, token string, settings map[string]string) error {
	target, err := d.adoptTarget(srv, users, token, settings)
	if err != nil {
		return err
	}
	scratch := d.scratch
	if scratch == nil {
		scratch = d.tempDir
	}
	dir, err := scratch()
	if err != nil {
		return err
	}
	if err := plan.describe(d.App, found, target, dir); err != nil {
		return fmt.Errorf("prepare the configuration of %s for a comparison: %w", srv.Host, err)
	}
	return nil
}

func (d *adoption) save(found *deploy.Installation, base model.Server, shown *adoptPlan) error {
	store, err := local.Open(d.ctx, d.dataDir)
	if err != nil {
		return err
	}
	defer store.Close()
	d.store = store
	defer func() { d.store = nil }()
	// The workspace may have changed while the question waited.
	servers, err := store.ListServers(d.ctx)
	if err != nil {
		return err
	}
	if err := d.refuseKnownServer(servers); err != nil {
		return err
	}
	plan, err := d.plan(found, base)
	if err != nil {
		return err
	}
	if !slices.Equal(plan.conflicts, shown.conflicts) || !slices.Equal(plan.differences, shown.differences) {
		return errWorkspaceChanged()
	}
	if err := plan.save(d.App, d.hostKeyLine); err != nil {
		return err
	}
	program, name := d.programName(), quoted(d.name)
	if len(plan.differences) == 0 {
		d.say("\nSaved as %s. The configuration on the server is the one that this workspace makes, so the server is in use.", d.name)
		d.say("Next: `%s doctor %s`", program, name)
	} else {
		d.say("\nSaved as %s, but out of use: deploys and user changes skip it until you accept the differences above.", d.name)
		d.say("Correct a setting or a variable that has a name: `%s server set-settings %s <NAME>=<value>`\nThen read the list again and accept it: `%s server adopt --accept %s`", program, name, program, name)
	}
	d.say("If the old computer still exists, do not use it for this server any more: the two do not know about each other's changes.")
	d.say("Then make a copy of the workspace: `%s workspace export <folder>`", program)
	return nil
}

// programName is how to run the program for this workspace.
func (d *adoption) programName() string {
	if d.dataDir == util.DefaultDataDir() {
		return "xraykeeper"
	}
	return "xraykeeper --data-dir " + quoted(d.dataDir)
}

func (d *adoption) removeCommand(name string) string {
	return fmt.Sprintf("%s server remove %[2]s --confirm %[2]s", d.programName(), quoted(name))
}

func (d *adoption) agree(question, otherwise string) error {
	if d.yes {
		return nil
	}
	answer := ""
	d.say("")
	if err := d.ask(&answer, "yes", question); err != nil {
		return err
	}
	if answer = strings.ToLower(answer); answer != "y" && answer != "yes" {
		return errors.New("stopped: " + otherwise)
	}
	return nil
}

// show prints the plan without secrets.
func (d *adoption) show(p *adoptPlan) {
	srv := p.server
	d.say("\nServer %s (%s)", srv.Name, srv.Host)
	d.say("  domain:              %s", srv.Domain)
	d.say("  Xray:                %s", srv.XrayVersion)
	d.say("  connection methods:  %s", strings.Join(srv.NormalizedEnabledProfiles(), ", "))
	if !p.newReality {
		d.say("  REALITY:             %s as %s, %s, key found (not shown)", srv.RealityTarget, srv.RealityServerName, counted(len(strings.Split(srv.RealityShortIDs, ",")), "short ID"))
	}
	if srv.IsTransportProfileEnabled(model.TransportProfileVLESSEncXHTTP) {
		d.say("  VLESS Encryption:    key found (not shown)")
	}
	if len(p.settings) > 0 {
		d.say("  settings:")
		for _, s := range deploySettingList {
			if value := p.settings[s.name]; value != "" {
				d.say("    %s=%s", s.name, s.show(value))
			}
		}
	}
	d.say("\n%s", counted(len(p.users), "user"))
	if len(p.users) > 0 {
		table := tabwriter.NewWriter(d.output(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "  NAME\tACCESS\tUNTIL\tLIMIT (30 DAYS)")
		for _, u := range p.users {
			limit := adoptedLimit(*u)
			if status := p.status[u.Email]; !status.QuotaPolicyKnown {
				limit = "not known"
			}
			fmt.Fprintf(table, "  %s\t%s\t%s\t%s\n", u.Username, p.access(*u), expiryPreview(u.ExpiryDate), limit)
		}
		_ = table.Flush()
	}
	d.say("\nThe server does not have, so you have to restore or set again:")
	for _, line := range p.lost {
		d.say("  - %s", line)
	}
	if len(p.differences) > 0 {
		d.say("\nA deploy from this computer would change:")
		for _, line := range p.differences {
			d.say("  - %s", line)
		}
		d.say("Values are not shown. The present ones are on the server in %s/.env and %s/xray/config.json.", deploy.RemoteDir, deploy.RemoteDir)
	}
}

// acceptDifferences takes an adopted server into use. The saved list can be old, so it reads the server
// again and shows what a deploy would change now.
func (d *adoption) acceptDifferences(dryRun bool) error {
	if _, err := os.Stat(filepath.Join(d.dataDir, "xraykeeper.db")); err != nil {
		return &local.NotFoundError{Kind: "server", Name: d.accept}
	}
	srv, saved, err := d.waitingServer()
	if err != nil {
		return err
	}
	found, err := d.read(*srv)
	if err != nil {
		return err
	}
	close, err := d.openForReading()
	if err != nil {
		return err
	}
	now, err := d.differencesNow(found, *srv)
	close()
	if err != nil {
		return err
	}
	var fresh []string
	for _, line := range now {
		if !slices.Contains(saved, line) {
			fresh = append(fresh, line)
		}
	}
	if !slices.Equal(now, saved) {
		d.say("The server or the workspace changed since %s was adopted, so this list is new.", srv.Name)
	}
	if len(now) == 0 {
		d.say("%s (%s): a deploy changes nothing on it.", srv.Name, srv.Host)
	} else {
		d.say("%s (%s): after you accept these differences, the next deploy makes these changes:", srv.Name, srv.Host)
	}
	for _, line := range now {
		if slices.Contains(fresh, line) {
			line += " (new)"
		}
		d.say("  - %s", line)
	}
	if dryRun {
		d.say("dry-run: nothing was changed")
		return nil
	}
	if d.yes && len(fresh) > 0 {
		// Nobody has seen these. The next run with --yes accepts the list that is shown now.
		if err := operations.WithWriter(d.dataDir, func() error { return d.saveDifferences(srv.ID, saved, now) }); err != nil {
			return err
		}
		return &detailedError{code: "STALE_PLAN", detail: fmt.Errorf("%s would get changes that were not in the list before, so nothing was accepted; read the new list", srv.Name)}
	}
	if err := d.agree("Accept this and take the server into use? [yes/no]", "nothing was changed"); err != nil {
		return err
	}
	return operations.WithWriter(d.dataDir, func() error { return d.takeAdopted(found, saved, now) })
}

// differencesNow compares a fresh reading with what a deploy of the saved server would send.
func (d *adoption) differencesNow(found *deploy.Installation, srv model.Server) ([]string, error) {
	plan, err := planAdoption(found, srv)
	if err != nil {
		return nil, err
	}
	if known, err := d.store.KnowsChange(d.ctx, plan.change); err != nil {
		return nil, err
	} else if plan.change != "" && !known {
		// The records here are older than this change, and an acceptance would hide that.
		return nil, &detailedError{code: stateOutdated, detail: fmt.Errorf("%s was changed from another computer or workspace after it was adopted, so nothing was accepted. Read it again: `%s`, then `%s server adopt --host %s --name %s`", srv.Name, d.removeCommand(srv.Name), d.programName(), srv.Host, quoted(srv.Name))}
	}
	settings, _, err := d.store.DeploySettings(d.ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	users, err := d.store.ListUsers(d.ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	token, err := readOptionalFile(filepath.Join(d.dataDir, "secrets", agentTokenFileName))
	if err != nil {
		return nil, err
	}
	if err := d.describe(plan, found, srv, users, strings.TrimSpace(string(token)), settings.Values); err != nil {
		return nil, err
	}
	return plan.differences, nil
}

func (d *adoption) saveDifferences(id int64, saved, now []string) error {
	store, err := local.Open(d.ctx, d.dataDir)
	if err != nil {
		return err
	}
	defer store.Close()
	if waiting, err := store.AdoptDifferences(d.ctx, id); err != nil {
		return err
	} else if !slices.Equal(waiting, saved) {
		return errWorkspaceChanged()
	}
	return store.SetAdoptDifferences(d.ctx, id, now)
}

func errWorkspaceChanged() error {
	return &detailedError{code: "STALE_PLAN", detail: errors.New("the workspace changed while the question waited")}
}

// takeAdopted compares again under the lock of the workspace, and takes the server into use.
func (d *adoption) takeAdopted(found *deploy.Installation, saved, shown []string) error {
	store, err := local.Open(d.ctx, d.dataDir)
	if err != nil {
		return err
	}
	defer store.Close()
	d.store = store
	defer func() { d.store = nil }()
	srv, err := store.GetServerByName(d.ctx, d.accept)
	if err != nil {
		return err
	}
	waiting, err := store.AdoptDifferences(d.ctx, srv.ID)
	if err != nil {
		return err
	}
	now, err := d.differencesNow(found, *srv)
	if err != nil {
		return err
	}
	if !slices.Equal(waiting, saved) || !slices.Equal(now, shown) {
		return errWorkspaceChanged()
	}
	settings, _, err := store.DeploySettings(d.ctx, srv.ID)
	if err != nil {
		return err
	}
	for _, name := range replacedTokens(found, settings.Values) {
		if !slices.Contains(settings.Pending, name) {
			settings.Pending = append(settings.Pending, name)
		}
	}
	if err := store.SaveDeploySettings(d.ctx, srv.ID, settings); err != nil {
		return err
	}
	d.acceptingServer, d.extraUsers = true, extraUsersKeep
	if _, err := d.takeServerIntoUse(*srv); err != nil {
		return err
	}
	d.say("%s is in use. Nothing was changed on it yet.\nNext: `%s deploy %s`", srv.Name, d.programName(), quoted(srv.Name))
	return nil
}

func (d *adoption) waitingServer() (*model.Server, []string, error) {
	close, err := d.openForReading()
	if err != nil {
		return nil, nil, err
	}
	defer close()
	srv, err := d.store.GetServerByName(d.ctx, d.accept)
	if err != nil {
		return nil, nil, err
	}
	differences, err := d.store.AdoptDifferences(d.ctx, srv.ID)
	if err == nil && len(differences) == 0 {
		err = fmt.Errorf("%s has no differences to accept", srv.Name)
	}
	return srv, differences, err
}
