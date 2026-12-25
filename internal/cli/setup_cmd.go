package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/realitytarget"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"

	"github.com/spf13/cobra"
	cryptossh "golang.org/x/crypto/ssh"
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

func readTerminalPassword() (string, error) {
	raw, err := term.ReadPassword(int(os.Stdin.Fd()))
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
			return errors.New("stopped; run `xraykeeper setup` again to go on")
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
		if len(servers) == 0 {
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
	s.say("Keep a copy of %s: without it you cannot manage your servers.", s.dataDir)
	return nil
}

// findServer returns the saved server with the address or the name, or nil for a new one.
func (s *setup) findServer(servers []model.Server) (*model.Server, error) {
	for i, srv := range servers {
		if strings.EqualFold(srv.Host, s.host) && (s.name == "" || s.name == srv.Name) {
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

// register confirms the host key, finds a key that logs in, and saves the server.
func (s *setup) register(servers []model.Server) (*model.Server, error) {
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

// confirmHost shows the host keys and waits until the operator has compared one of them.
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
		s.say("  The server shows these SSH fingerprints:")
		for _, key := range keys {
			s.say("    %s", key.Fingerprint)
		}
		s.say("  Compare them with the ones in the console or in the letter of your provider. If you cannot see any there,\n  you trust the network between you and the server now.")
		answer := ""
		if err := s.ask(&answer, "trust-fingerprint", "Is this your server? [yes/no]"); err != nil {
			return err
		}
		if !slices.Contains([]string{"y", "yes"}, strings.ToLower(answer)) {
			return errors.New("stopped: the server is not confirmed; nothing was changed")
		}
		// All of them were shown and confirmed; ssh prefers Ed25519.
		confirmed := keys[0]
		for _, key := range keys {
			if strings.Contains(key.Line, cryptossh.KeyAlgoED25519) {
				confirmed = key
			}
		}
		s.fingerprint, s.hostKeyLine = confirmed.Fingerprint, confirmed.Line
		return nil
	}
	for _, key := range keys {
		if key.Fingerprint == s.fingerprint {
			s.hostKeyLine = key.Line
			return nil
		}
	}
	return &detailedError{code: "SSH_HOST_KEY_CHANGED", detail: fmt.Errorf("%s does not have the fingerprint %s", s.host, s.fingerprint)}
}

// login returns a private key that the server accepts. Without one it asks for the password once
// and installs a key of this workspace.
func (s *setup) login() (string, error) {
	own := filepath.Join(s.dataDir, "ssh", "id_ed25519")
	identities := []string{s.sshIdentity}
	if s.sshIdentity == "" {
		identities = nil
		for _, path := range []string{own, filepath.Join(util.HomeDir(), ".ssh", "id_ed25519"), filepath.Join(util.HomeDir(), ".ssh", "id_ecdsa"), filepath.Join(util.HomeDir(), ".ssh", "id_rsa")} {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				identities = append(identities, path)
			}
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
		return s.verifySSHAccess(model.Server{Name: s.name, Host: s.host, SSHUser: s.sshUser, SSHPort: s.sshPort, SSHIdentityFile: identity, SSHKnownHostsFile: known.Name(), SSHStrictHostKey: true})
	}
	for _, identity := range identities {
		err := try(identity)
		if err == nil {
			s.say("  Logged in as %s with the key %s.", s.sshUser, identity)
			return identity, nil
		}
		if errtext.Code(err) != "SSH_ACCESS_FAILED" || s.sshIdentity != "" {
			return "", err
		}
	}
	if s.answers == nil {
		return "", &detailedError{code: "SSH_ACCESS_FAILED", detail: fmt.Errorf("none of your SSH keys opens %s@%s; add one with --ssh-identity", s.sshUser, s.host)}
	}
	s.say("  None of your SSH keys opens %s@%s. Type its password once: XrayKeeper installs a key and uses only the key\n  after that. The password is not saved.", s.sshUser, s.host)
	public, err := ssh.EnsureKey(own)
	if err != nil {
		return "", err
	}
	for attempt := 1; ; attempt++ {
		fmt.Fprintf(s.output(), "Password of %s@%s (not shown): ", s.sshUser, s.host)
		password, err := s.readPassword()
		s.say("")
		if err != nil || password == "" {
			return "", errors.New("stopped; run `xraykeeper setup` again to go on")
		}
		err = ssh.InstallKey(s.ctx, ssh.Config{Host: s.host, Port: s.sshPort, User: s.sshUser}, password, s.hostKeyLine, public)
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
