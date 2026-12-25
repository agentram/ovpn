package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/observation"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh"

	"github.com/spf13/cobra"
	cryptossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type hostKey struct {
	Fingerprint string `json:"fingerprint"`
	Line        string `json:"line"`
}

func scanHostKeys(cmd *cobra.Command, host string, port int) ([]hostKey, error) {
	if strings.TrimSpace(host) != host || host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, " \t\r\n/") || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid SSH address")
	}
	if net.ParseIP(host) == nil {
		for _, r := range host {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' {
				return nil, fmt.Errorf("invalid SSH address")
			}
		}
	}
	if runtime.GOOS == "windows" {
		return readHostKeys(cmd.Context(), net.JoinHostPort(host, strconv.Itoa(port)))
	}
	out, err := exec.CommandContext(cmd.Context(), "ssh-keyscan", "-T", "5", "-p", strconv.Itoa(port), host).Output()
	if err != nil {
		return nil, fmt.Errorf("SSH_HOST_UNREACHABLE")
	}
	keys := []hostKey{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		_, _, key, _, _, err := cryptossh.ParseKnownHosts([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("SSH_HOST_UNREACHABLE")
		}
		keys = append(keys, hostKey{Fingerprint: cryptossh.FingerprintSHA256(key), Line: line})
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("SSH_HOST_UNREACHABLE")
	}
	return keys, nil
}

// readHostKeys asks a server for its host keys without ssh-keyscan: the one in Windows cannot
// agree on a key exchange with current servers.
func readHostKeys(ctx context.Context, address string) ([]hostKey, error) {
	keys := []hostKey{}
	for _, algorithms := range [][]string{
		{cryptossh.KeyAlgoED25519},
		{cryptossh.KeyAlgoECDSA256, cryptossh.KeyAlgoECDSA384, cryptossh.KeyAlgoECDSA521},
		{cryptossh.KeyAlgoRSASHA512, cryptossh.KeyAlgoRSASHA256},
	} {
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
		if err != nil {
			break
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		// The callback runs after the server has proved that it holds the key. Its error ends the
		// connection there, before any attempt to log in.
		_, _, _, _ = cryptossh.NewClientConn(conn, address, &cryptossh.ClientConfig{
			HostKeyAlgorithms: algorithms,
			HostKeyCallback: func(_ string, _ net.Addr, key cryptossh.PublicKey) error {
				keys = append(keys, hostKey{Fingerprint: cryptossh.FingerprintSHA256(key), Line: knownhosts.Line([]string{address}, key)})
				return errHostKeyRead
			},
		})
		_ = conn.Close()
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("SSH_HOST_UNREACHABLE")
	}
	return keys, nil
}

var errHostKeyRead = errors.New("host key read")

func (a *App) newServerInspectCmd() *cobra.Command {
	var host string
	var port int
	cmd := &cobra.Command{Use: "inspect", Short: "Show SSH host fingerprints before trusting a new server", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		keys, err := scanHostKeys(cmd, host, port)
		if err != nil {
			return err
		}
		a.sharedData, _ = json.Marshal(keys)
		for _, key := range keys {
			fmt.Fprintln(a.output(), key.Fingerprint)
		}
		return nil
	}}
	cmd.Flags().StringVar(&host, "host", "", "Server address")
	cmd.Flags().IntVar(&port, "ssh-port", 22, "SSH port")
	_ = cmd.MarkFlagRequired("host")
	return cmd
}

// scanHostKeysFn is replaced in tests that cannot reach a real SSH server.
var scanHostKeysFn = scanHostKeys

func (a *App) trustServerHost(cmd *cobra.Command, host string, port int, expected string) (string, error) {
	if a.dryRun {
		// Pinning appends to known_hosts in the data directory (#110).
		return "", fmt.Errorf("%s pins the host key in local state and has no --dry-run preview; known_hosts was not changed, run it without --dry-run to apply it", cmd.CommandPath())
	}
	keys, err := scanHostKeysFn(cmd, host, port)
	if err != nil {
		return "", err
	}
	if err = observation.PrivateDir(a.dataDir); err != nil {
		return "", err
	}
	for _, key := range keys {
		if key.Fingerprint == expected {
			// Pin only the reviewed key, rather than trusting every key returned by the peer.
			path := filepath.Join(a.dataDir, "known_hosts")
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				return "", err
			}
			_, err = fmt.Fprintln(f, key.Line)
			e := f.Close()
			if err == nil {
				err = e
			}
			return path, err
		}
	}
	return "", fmt.Errorf("SSH_HOST_KEY_CHANGED")
}
func (a *App) newServerTestCmd() *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{Use: "test <server>", Short: "Check SSH access and server requirements", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		server, err := a.store.GetServerByName(a.ctx, args[0])
		if err != nil {
			return err
		}
		report, sshErr := a.testServer(*server)
		if err := printDoctorReport(report, jsonOutput, a.verbose || a.debug, a.output()); err != nil {
			return err
		}
		if sshErr != nil {
			return accessFailure(sshErr)
		}
		if err := preflightError(report); err != nil {
			return err
		}
		if !jsonOutput && report.OverallStatus != doctor.StatusSkip {
			fmt.Fprintln(a.output(), "SSH access verified. The server is ready for installation.")
		}
		return nil
	}}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print the report as JSON")
	return cmd
}

// testServer checks the server over a new connection, for the reason given in verifySSHAccess.
func (a *App) testServer(server model.Server) (doctor.Report, error) {
	ctx := a.ctx
	a.ctx = ssh.WithoutMux(ctx)
	defer func() { a.ctx = ctx }()
	return a.preflightServer(server)
}

// A verified candidate replaces the saved SSH settings only after it works.
func (a *App) newServerSetSSHCmd() *cobra.Command {
	var user, identity, fingerprint string
	var port int
	cmd := &cobra.Command{Use: "set-ssh <server>", Short: "Update and verify SSH access", Args: cobra.ExactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		server, err := a.store.GetServerByName(a.ctx, args[0])
		if err != nil {
			return err
		}
		candidate := *server
		if cmd.Flags().Changed("ssh-user") {
			if strings.TrimSpace(user) == "" {
				return fmt.Errorf("SSH user is required")
			}
			candidate.SSHUser = strings.TrimSpace(user)
		}
		if cmd.Flags().Changed("ssh-identity") {
			candidate.SSHIdentityFile = identity
		}
		if cmd.Flags().Changed("ssh-port") {
			if port < 1 || port > 65535 {
				return fmt.Errorf("invalid SSH port")
			}
			candidate.SSHPort = port
		}
		if candidate.SSHPort != server.SSHPort && fingerprint == "" {
			return fmt.Errorf("SSH_HOST_KEY_CHANGED")
		}
		if a.dryRun {
			fmt.Fprintln(a.output(), "SSH settings unchanged in dry-run mode.")
			return nil
		}
		if fingerprint != "" {
			candidate.SSHKnownHostsFile, err = a.trustServerHost(cmd, candidate.Host, candidate.SSHPort, fingerprint)
			if err != nil {
				return err
			}
			candidate.SSHStrictHostKey = true
		}
		if err := a.verifySSHAccess(candidate); err != nil {
			return err
		}
		if err := a.store.UpdateServer(a.ctx, &candidate); err != nil {
			return err
		}
		fmt.Fprintln(a.output(), "SSH access verified and settings saved.")
		return nil
	}
	cmd.Flags().StringVar(&user, "ssh-user", "", "SSH user")
	cmd.Flags().IntVar(&port, "ssh-port", 0, "SSH port")
	cmd.Flags().StringVar(&identity, "ssh-identity", "", "SSH identity path, or empty to use the agent")
	cmd.Flags().StringVar(&fingerprint, "trust-fingerprint", "", "Reviewed SHA256 host fingerprint for a new SSH port or a reinstalled server")
	return cmd
}

func (a *App) verifySSHAccess(server model.Server) error {
	return a.verifyLogin(sshFromServer(server))
}

func (a *App) verifyLogin(cfg ssh.Config) error {
	// Prove access with a new connection: one that authenticated earlier in the same
	// command or job says nothing about the current key, host key or account.
	ctx := a.ctx
	a.ctx = ssh.WithoutSudoHelper(ssh.WithoutMux(ctx))
	defer func() { a.ctx = ctx }()
	_, err := a.execRemote(a.newRunner("server.test"), cfg, 20*time.Second, "set -e; command -v sh >/dev/null; if [ \"$(id -u)\" != 0 ] || command -v sudo >/dev/null 2>&1; then sudo -n true; fi; test -r /etc/os-release; uname -m")
	return accessFailure(err)
}

// accessFailure keeps the cause that ssh gave and names every other one a failed login.
func accessFailure(err error) error {
	var access *ssh.AccessError
	if err == nil || errors.As(err, &access) {
		return err
	}
	return fmt.Errorf("%w: %w", operations.ErrSSHAccessFailed, err)
}
