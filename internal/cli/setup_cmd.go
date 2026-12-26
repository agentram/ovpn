package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/realitytarget"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

type setupOptions struct {
	host, name, domain, country string
	sshUser, sshIdentity        string
	sshPort                     int
	fingerprint, username       string
}

// setup takes an operator from an empty server to a QR code. It only runs the commands that it
// prints, and it looks at what exists already, so it can be stopped and started again.
type setup struct {
	*App
	setupOptions
	answers      *bufio.Reader // nil when nobody can answer
	readPassword func() (string, error)
	hostKeyLine  string
	step         int
	// program is what to run again after a stop; `xraykeeper setup` when empty.
	program string
}

const setupSteps = 5

func (a *App) setupCmd() *cobra.Command {
	var options setupOptions
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Set up a server and the first person step by step",
		Long: `Set up a server and the first person step by step: from an empty server to a QR code.

It asks for the address of the server and the name of the first person, and shows every command that
it runs. You can stop it and start it again: it goes on where it was. Every question has a flag.`,
		Example: "  xraykeeper setup\n  xraykeeper setup --host 203.0.113.10 --trust-fingerprint SHA256:... --username anna",
		Args:    cobra.NoArgs,
		// The commands that it runs open the workspace themselves, one after another.
		Annotations: map[string]string{"xraykeeper.local-state": "none", sshMuxAnnotation: "per-job"},
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if a.dryRun {
			return errors.New("setup has no --dry-run preview; `xraykeeper server test <server>` checks a server without changes")
		}
		s := &setup{App: a, setupOptions: options, readPassword: readTerminalPassword}
		if term.IsTerminal(int(os.Stdin.Fd())) {
			s.answers = bufio.NewReader(os.Stdin)
		}
		return s.run()
	}
	flags := cmd.Flags()
	flags.StringVar(&options.host, "host", "", "Address of the server")
	flags.StringVar(&options.name, "name", "", `Name for the server (default "main")`)
	flags.StringVar(&options.domain, "domain", "", "Domain that points to the server (default: its address)")
	flags.StringVar(&options.country, "country", "", "Two-letter country code whose flag client profiles show, or none (default: detected)")
	flags.StringVar(&options.sshUser, "ssh-user", "root", "SSH user: root, or one with passwordless sudo")
	flags.IntVar(&options.sshPort, "ssh-port", 22, "SSH port")
	flags.StringVar(&options.sshIdentity, "ssh-identity", "", "SSH private key (default: your usual keys, then a new one)")
	flags.StringVar(&options.fingerprint, "trust-fingerprint", "", "SHA256 fingerprint of the server that you compared with the console of the provider")
	flags.StringVar(&options.username, "username", "", "Name of the first person")
	return cmd
}

// readTerminalPassword shows the typed text again also when the command is interrupted here.
func readTerminalPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if state, err := term.GetState(fd); err == nil {
		signals := make(chan os.Signal, 1)
		done := make(chan struct{})
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		defer func() { signal.Stop(signals); close(done) }()
		go func() {
			select {
			case <-signals:
				_ = term.Restore(fd, state)
				fmt.Fprintln(os.Stderr)
				exitOnSignal(130)
			case <-done:
			}
		}()
	}
	raw, err := term.ReadPassword(fd)
	return string(raw), err
}

func (s *setup) say(format string, args ...any) { fmt.Fprintf(s.output(), format+"\n", args...) }

func (s *setup) begin(title string) {
	s.step++
	s.say("\n[%d/%d] %s", s.step, setupSteps, title)
}

// ask returns the value of a flag, or the answer to the question.
func (s *setup) ask(value *string, flag, question string) error {
	for strings.TrimSpace(*value) == "" {
		if s.answers == nil {
			return fmt.Errorf("add --%s: nobody can answer questions here, because this is not a terminal", flag)
		}
		fmt.Fprintf(s.output(), "%s: ", question)
		line, err := s.answers.ReadString('\n')
		*value = strings.TrimSpace(line)
		if err != nil && *value == "" {
			return fmt.Errorf("stopped; run `%s` again to go on", cmp.Or(s.program, "xraykeeper setup"))
		}
	}
	*value = strings.TrimSpace(*value)
	return nil
}

// command runs one command as if the operator had typed it, and shows it first.
func (s *setup) command(out io.Writer, args ...string) error {
	shown := make([]string, len(args))
	for i, arg := range args {
		shown[i] = arg
		if arg == "" || strings.ContainsAny(arg, " \t'\"$&;|<>()*?") {
			shown[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
		}
	}
	s.say("  $ xraykeeper %s", strings.Join(shown, " "))
	child := newRootCmd(&App{dataDir: s.dataDir, writer: out, remoteExecHook: s.remoteExecHook})
	child.SetArgs(append([]string{"--data-dir", s.dataDir, "--log-level", "error"}, args...))
	child.SetOut(out)
	child.SetErr(out)
	return child.ExecuteContext(progress.With(s.ctx, s.report))
}

// quiet runs a command and shows only its warnings.
func (s *setup) quiet(args ...string) error {
	var out bytes.Buffer
	err := s.command(&out, args...)
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(strings.ToLower(line), "warning:") {
			s.say("    %s", line)
		}
	}
	return err
}

var setupProgress = map[string]string{
	"preflight":      "checking what the server has",
	"install.docker": "installing Docker, if it is missing (up to a few minutes)",
	"upload":         "copying the programs",
	"start":          "downloading and starting the services (up to a few minutes)",
	"policy.users":   "sending the users",
}

func (s *setup) report(e progress.Event) {
	if text := setupProgress[e.Step]; text != "" && e.State == progress.Started {
		s.say("    %s...", text)
	}
}

func (s *setup) open() (*local.Store, error) {
	if _, err := os.Stat(s.dataDir); errors.Is(err, os.ErrNotExist) {
		if err := util.EnsurePrivateDir(s.dataDir); err != nil {
			return nil, err
		}
	}
	return local.Open(s.ctx, s.dataDir)
}

func (s *setup) servers() ([]model.Server, error) {
	store, err := s.open()
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return store.ListServers(s.ctx)
}

func (s *setup) run() error {
	if s.ctx == nil {
		s.ctx = context.Background()
	}
	if s.dataDir == "" {
		s.dataDir = util.DefaultDataDir()
	}
	s.say("This sets up a VPN server and access for the first person. Nothing is changed before you confirm the server.")

	s.begin("The server")
	if err := s.ask(&s.host, "host", "Address of the server (IP or name)"); err != nil {
		return err
	}
	servers, err := s.servers()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(servers, func(srv model.Server) bool { return !srv.Enabled && strings.EqualFold(srv.Host, s.host) })
	if i >= 0 {
		if err := s.refuseWhileServersWait(servers[i : i+1]); err != nil {
			return err
		}
	}
	srv, err := s.findServer(servers)
	if err != nil {
		return err
	}
	if srv == nil {
		if srv, err = s.register(servers); err != nil {
			return err
		}
	} else {
		s.say("  %s is in your workspace already as %s.", s.host, srv.Name)
	}

	s.begin("Check the server")
	installed := srv.LastDeployAt != nil
	switch {
	case installed:
		s.say("  XrayKeeper is installed there already.")
	default:
		if err := s.command(s.output(), "server", "test", srv.Name); err != nil {
			return err
		}
		first, err := s.nobodyYet(srv.Name)
		if err != nil {
			return err
		}
		if first {
			if err := s.chooseTarget(*srv); err != nil {
				return err
			}
		}
	}

	s.begin("Install XrayKeeper")
	if !installed {
		if err := s.quiet("server", "init", srv.Name); err != nil {
			return err
		}
	}
	if err := s.healthy(srv.Name); err != nil {
		return err
	}

	s.begin("The first person")
	if err := s.person(); err != nil {
		return err
	}
	if err := s.probe(srv.Name); err != nil {
		return err
	}

	s.begin("Connect")
	if err := s.command(s.output(), "user", "link", "--server", srv.Name, "--username", s.username); err != nil {
		return err
	}
	s.say("\nScan the code with a VPN app that knows VLESS. The link and the code are secret: they give access as %s.", s.username)
	s.say("Apps for each system: https://github.com/agentram/xraykeeper/blob/main/docs/clients.md")
	s.say("Next person: xraykeeper user add --username <name>")
	s.say("Keep a copy of the keys and users on another drive: xraykeeper workspace export <folder>")
	return nil
}

// nobodyYet reports whether this is the only server and nobody has a link, so its settings may still
// change. It also holds in a run that goes on after an interruption.
func (s *setup) nobodyYet(name string) (bool, error) {
	store, err := s.open()
	if err != nil {
		return false, err
	}
	defer store.Close()
	servers, err := store.ListServers(s.ctx)
	if err != nil || len(servers) != 1 || servers[0].Name != name {
		return false, err
	}
	users, err := store.ListUsers(s.ctx, servers[0].ID)
	return len(users) == 0, err
}

// findServer returns the saved server with the address or the name, or nil for a new one.
func (s *setup) findServer(servers []model.Server) (*model.Server, error) {
	for i, srv := range servers {
		if strings.EqualFold(srv.Host, s.host) {
			if s.name != "" && s.name != srv.Name {
				return nil, fmt.Errorf("%s is in your workspace already as %s; a second name would install over it", s.host, srv.Name)
			}
			if srv.IsProxy() {
				return nil, fmt.Errorf("%s is an entry server; setup installs only VPN servers", srv.Name)
			}
			if !srv.Enabled {
				return nil, fmt.Errorf("%s is out of use; run `xraykeeper server enable %s` first", srv.Name, srv.Name)
			}
			return &servers[i], nil
		}
	}
	taken := func(name string) bool {
		return slices.ContainsFunc(servers, func(srv model.Server) bool { return srv.Name == name })
	}
	if s.name != "" {
		if taken(s.name) {
			return nil, fmt.Errorf("the name %s belongs to a server with another address; choose another --name", s.name)
		}
		return nil, nil
	}
	s.name = "main"
	for i := 2; taken(s.name); i++ {
		s.name = "server-" + strconv.Itoa(i)
	}
	return nil, nil
}

func (s *setup) refuseWhileServersWait(servers []model.Server) error {
	store, err := s.open()
	if err != nil {
		return err
	}
	defer store.Close()
	reader := &App{ctx: s.ctx, store: store}
	for _, srv := range servers {
		if err := reader.refuseUnacceptedServer(srv); err != nil {
			return err
		}
	}
	return nil
}

// register confirms the host key, finds a key that logs in, and saves the server.
func (s *setup) register(servers []model.Server) (*model.Server, error) {
	// A new server would get keys of its own, and one that waits must come first.
	if err := s.refuseWhileServersWait(servers); err != nil {
		return nil, err
	}
	if err := s.confirmHost(); err != nil {
		return nil, err
	}
	identity, err := s.login()
	if err != nil {
		return nil, err
	}
	domain := s.domain
	if domain == "" {
		domain = s.host
	}
	args := []string{"server", "add", "--name", s.name, "--host", s.host, "--domain", domain, "--ssh-user", s.sshUser}
	if s.sshPort != 22 {
		args = append(args, "--ssh-port", strconv.Itoa(s.sshPort))
	}
	// An empty identity stands for the SSH agent; without the flag the usual key file would be saved.
	args = append(args, "--ssh-identity", identity, "--trust-fingerprint", s.fingerprint)
	if s.country != "" {
		args = append(args, "--country", s.country)
	}
	if err := s.quiet(args...); err != nil {
		return nil, err
	}
	all, err := s.servers()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(srv model.Server) bool { return srv.Name == s.name })
	if i < 0 {
		return nil, &local.NotFoundError{Kind: "server", Name: s.name}
	}
	s.say("  Saved as %s.", s.name)
	return &all[i], nil
}

// confirmHost shows one host key and waits until the operator has compared it. Only a key that was
// compared is trusted: a server in between can show the real key of one type next to its own of another.
func (s *setup) confirmHost() error {
	cmd := &cobra.Command{}
	cmd.SetContext(s.ctx)
	keys, err := scanHostKeysFn(cmd, s.host, s.sshPort)
	if err != nil {
		return err
	}
	if s.fingerprint == "" {
		if s.answers == nil {
			return s.ask(&s.fingerprint, "trust-fingerprint", "")
		}
		shown := preferredHostKey(keys)
		s.say("  The server shows this SSH fingerprint:\n    %s", shown.Fingerprint)
		s.say("  Compare it with the one in the console or in the letter of your provider. If you see another one there,\n  paste that one here instead of yes. If you see none, you trust the network between you and the server now.")
		answer := ""
		if err := s.ask(&answer, "trust-fingerprint", "Is this your server? [yes/no]"); err != nil {
			return err
		}
		switch {
		case slices.Contains([]string{"y", "yes"}, strings.ToLower(answer)):
			s.fingerprint = shown.Fingerprint
		case strings.HasPrefix(answer, "SHA256:"):
			s.fingerprint = answer
		default:
			return errors.New("stopped: the server is not confirmed; nothing was changed")
		}
	}
	s.hostKeyLine, err = confirmedHostKey(keys, s.host, s.fingerprint)
	return err
}

// login returns a private key that the server accepts. Without one it asks for the password once
// and installs a key of this workspace.
func (s *setup) login() (string, error) {
	own := workspaceKey(s.dataDir)
	identities := []string{s.sshIdentity}
	if s.sshIdentity == "" {
		identities = nil
		for _, path := range []string{own, filepath.Join(util.HomeDir(), ".ssh", "id_ed25519"), filepath.Join(util.HomeDir(), ".ssh", "id_ecdsa"), filepath.Join(util.HomeDir(), ".ssh", "id_rsa")} {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				identities = append(identities, path)
			}
		}
		if os.Getenv("SSH_AUTH_SOCK") != "" {
			identities = append(identities, "")
		}
	} else if strings.HasPrefix(s.sshIdentity, "~/") {
		identities[0] = filepath.Join(util.HomeDir(), s.sshIdentity[2:])
	}
	known, err := os.CreateTemp("", "xraykeeper-known-host-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(known.Name())
	_, err = known.WriteString(s.hostKeyLine + "\n")
	if err := errors.Join(err, known.Close()); err != nil {
		return "", err
	}
	try := func(identity string) error {
		// Without OnlyIdentity a key of the SSH agent could open the server in the name of this file.
		return s.verifyLogin(ssh.Config{Host: s.host, User: s.sshUser, Port: s.sshPort, IdentityFile: identity, KnownHostsFile: known.Name(), StrictHostKey: true, OnlyIdentity: true})
	}
	for _, identity := range identities {
		err := try(identity)
		if err == nil {
			from := "the key " + identity
			if identity == "" {
				from = "a key of your SSH agent"
			}
			s.say("  Logged in as %s with %s.", s.sshUser, from)
			return identity, nil
		}
		// Only a refused login is about the key. ErrSSHAccessFailed names a failure without a known cause.
		if errtext.Code(err) != "SSH_ACCESS_FAILED" || errors.Is(err, operations.ErrSSHAccessFailed) || s.sshIdentity != "" {
			return "", err
		}
	}
	if s.answers == nil {
		return "", &detailedError{code: "SSH_ACCESS_FAILED", detail: fmt.Errorf("none of your SSH keys opens %s@%s; add one with --ssh-identity", s.sshUser, s.host)}
	}
	s.say("  None of your SSH keys opens %s@%s. Type its password once: XrayKeeper installs a key and uses only the key\n  after that. The password is not saved.", s.sshUser, s.host)
	for attempt := 1; ; attempt++ {
		fmt.Fprintf(s.output(), "Password of %s@%s (not shown): ", s.sshUser, s.host)
		password, err := s.readPassword()
		s.say("")
		if err != nil || password == "" {
			return "", errors.New("stopped; run `xraykeeper setup` again to go on")
		}
		_, err = installAccess(s.ctx, s.dataDir, ssh.Config{Host: s.host, Port: s.sshPort, User: s.sshUser}, password, s.hostKeyLine)
		if err == nil {
			break
		}
		if errtext.Code(err) != "SSH_PASSWORD_REFUSED" || attempt == 3 {
			return "", err
		}
		s.say("  The server refused this password.")
	}
	if err := try(own); err != nil {
		return "", fmt.Errorf("the key was installed, but does not work: %w", err)
	}
	s.say("  Logged in with the new key %s.", own)
	return own, nil
}

// chooseTarget replaces the default REALITY target when this server cannot use it. The first server
// has no users yet, so no link changes.
func (s *setup) chooseTarget(srv model.Server) error {
	if !usesRealityTarget(srv) {
		return nil
	}
	s.say("  Checking the site that the VPN imitates...")
	results := s.checkRealityTargets(srv, []realitytarget.Target{currentRealityTarget(srv)})
	if len(results) == 0 || results[0].Status != realitytarget.StatusProblem {
		return nil
	}
	report := s.suggestRealityTarget(srv)
	if report.Suggested == nil || report.Command == "" {
		s.say("  %s does not answer as it should, and no other known site does. Going on with it; check it later with\n  `xraykeeper server reality suggest %s`.", srv.RealityTarget, srv.Name)
		return nil
	}
	args := strings.Fields(strings.TrimPrefix(report.Command, "xraykeeper "))
	return s.quiet(args...)
}

// healthy runs doctor and shows only what needs attention.
func (s *setup) healthy(name string) error {
	var out bytes.Buffer
	err := s.command(&out, "doctor", name)
	if err != nil {
		s.say("%s", out.String())
		return err
	}
	s.say("  The server works.")
	if strings.Contains(out.String(), "\n[WARN]") {
		s.say("  There are remarks: `xraykeeper doctor %s` shows them.", name)
	}
	return nil
}

func (s *setup) person() error {
	if err := s.ask(&s.username, "username", "Name of the first person (Latin letters, for example anna)"); err != nil {
		return err
	}
	store, err := s.open()
	if err != nil {
		return err
	}
	users, err := (&App{ctx: s.ctx, store: store}).canonicalGlobalUsers()
	store.Close()
	if err != nil {
		return err
	}
	if _, ok := users[s.username]; ok {
		s.say("  %s has access already.", s.username)
		return nil
	}
	return s.command(s.output(), "user", "add", "--username", s.username)
}

// probe opens a site through the VPN, as an app would.
func (s *setup) probe(server string) error {
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(setupProbePause)
		}
		var out bytes.Buffer
		if err = s.command(&out, "user", "probe", "--server", server, "--username", s.username); err == nil {
			s.say("  The connection works: a site opened through the VPN.")
			return nil
		}
	}
	return fmt.Errorf("the server is installed, but a connection through it fails: %w. Often the firewall of the provider blocks port 443: allow incoming TCP 443 in its panel, then run `xraykeeper setup` again", err)
}

var setupProbePause = 3 * time.Second
