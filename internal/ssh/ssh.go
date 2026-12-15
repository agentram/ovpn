package ssh

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

var vlessCmdPattern = regexp.MustCompile(`vless://\S+`)

type Config struct {
	User            string
	Host            string
	Port            int
	IdentityFile    string
	KnownHostsFile  string
	StrictHostKey   bool
	ConnectTimeoutS int
}

// Runner executes SSH/SCP operations with optional dry-run logging.
type Runner struct {
	DryRun bool
	Logger *slog.Logger
}

type Result struct {
	Stdout string
	Stderr string
}

// Exec runs a remote command over SSH and returns its captured stdout/stderr.
func (r *Runner) Exec(ctx context.Context, cfg Config, remoteCmd string) (Result, error) {
	args := sshArgs(cfg)
	args = append(args, target(cfg), remoteCmd)
	log := r.logger().With(
		"component", "ssh",
		"operation", "exec",
		"host", cfg.Host,
		"user", cfg.User,
	)
	// Remote commands may contain inline JSON payloads; sanitize before logging.
	log.Debug("running remote command", "command", sanitizeRemoteCmd(remoteCmd), "dry_run", r.DryRun)
	if r.DryRun {
		return Result{Stdout: fmt.Sprintf("DRY-RUN ssh %s", strings.Join(args, " "))}, nil
	}
	return r.run(ctx, cfg, log, append(withMux(ctx, cfg, sshArgs(cfg)), target(cfg), remoteCmd), nil)
}

// ExecInput runs a remote command over SSH with input on its stdin, so a file and the
// command that installs it travel in one session instead of an scp and an ssh.
func (r *Runner) ExecInput(ctx context.Context, cfg Config, remoteCmd string, input io.Reader) (Result, error) {
	log := r.logger().With(
		"component", "ssh",
		"operation", "exec_input",
		"host", cfg.Host,
		"user", cfg.User,
	)
	log.Debug("running remote command with input", "command", sanitizeRemoteCmd(remoteCmd), "dry_run", r.DryRun)
	if r.DryRun {
		return Result{Stdout: fmt.Sprintf("DRY-RUN ssh %s", strings.Join(append(sshArgs(cfg), target(cfg), remoteCmd), " "))}, nil
	}
	return r.run(ctx, cfg, log, append(withMux(ctx, cfg, sshArgs(cfg)), target(cfg), remoteCmd), input)
}

func (r *Runner) run(ctx context.Context, cfg Config, log *slog.Logger, args []string, input io.Reader) (Result, error) {
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = input
	cmd.WaitDelay = pipeWaitDelay
	var out bytes.Buffer
	var errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := ignoreWaitDelay(cmd.Run())
	res := Result{Stdout: out.String(), Stderr: errBuf.String()}
	if err != nil {
		stderr := trimForError(res.Stderr)
		stdout := trimForError(res.Stdout)
		log.Error("remote command failed", "stderr", stderr, "stdout", stdout)
		return res, fmt.Errorf("ssh exec on %s failed: %w (stderr=%q)", cfg.Host, err, stderr)
	}
	log.Debug("remote command completed")
	return res, nil
}

// CopyFile uploads a local file to the remote host via scp.
func (r *Runner) CopyFile(ctx context.Context, cfg Config, localPath, remotePath string) error {
	args := scpArgs(cfg)
	args = append(args, localPath, fmt.Sprintf("%s:%s", target(cfg), remotePath))
	log := r.logger().With(
		"component", "ssh",
		"operation", "copy_file",
		"host", cfg.Host,
		"user", cfg.User,
		"local_path", localPath,
		"remote_path", remotePath,
	)
	log.Debug("copying file", "dry_run", r.DryRun)
	if r.DryRun {
		return nil
	}
	args = append(withMux(ctx, cfg, scpArgs(cfg)), args[len(scpArgs(cfg)):]...)
	cmd := exec.CommandContext(ctx, "scp", args...)
	cmd.WaitDelay = pipeWaitDelay
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := ignoreWaitDelay(cmd.Run()); err != nil {
		errOut := trimForError(stderr.String())
		log.Error("scp failed", "stderr", errOut)
		if strings.Contains(errOut, `stat local "22"`) {
			return fmt.Errorf("scp to %s failed: %w (stderr=%q); hint: this usually indicates an outdated ovpn binary with incorrect scp port handling, rebuild ovpn and retry", cfg.Host, err, errOut)
		}
		return fmt.Errorf("scp to %s failed: %w (stderr=%q)", cfg.Host, err, errOut)
	}
	log.Debug("file copied")
	return nil
}

// ExecStream runs a remote command over SSH, streaming its output to the given writers.
func (r *Runner) ExecStream(ctx context.Context, cfg Config, remoteCmd string, stdout, stderr io.Writer) error {
	args := sshArgs(cfg)
	args = append(args, target(cfg), remoteCmd)
	log := r.logger().With(
		"component", "ssh",
		"operation", "exec_stream",
		"host", cfg.Host,
		"user", cfg.User,
	)
	log.Debug("starting streamed remote command", "command", sanitizeRemoteCmd(remoteCmd), "dry_run", r.DryRun)
	if r.DryRun {
		_, _ = io.WriteString(stdout, fmt.Sprintf("DRY-RUN ssh %s\n", strings.Join(args, " ")))
		return nil
	}

	args = append(withMux(ctx, cfg, sshArgs(cfg)), target(cfg), remoteCmd)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.WaitDelay = pipeWaitDelay
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		// The command succeeded, but a writer that stalled past the delay may have
		// lost the end of the stream.
		log.Warn("streamed remote command output closed after its wait delay")
		err = nil
	}
	if err != nil {
		log.Error("streamed remote command failed", "error", err)
		return fmt.Errorf("ssh streamed exec on %s failed: %w", cfg.Host, err)
	}
	log.Debug("streamed remote command completed")
	return nil
}

// baseArgs builds the shared ssh/scp argument list (port, timeout, identity, host-key policy, batch mode).
func baseArgs(cfg Config, portFlag string) []string {
	port := cfg.Port
	if port == 0 {
		port = 22
	}
	timeout := cfg.ConnectTimeoutS
	if timeout == 0 {
		timeout = 10
	}
	args := []string{portFlag, fmt.Sprint(port), "-o", fmt.Sprintf("ConnectTimeout=%d", timeout)}
	if cfg.IdentityFile != "" {
		args = append(args, "-i", cfg.IdentityFile)
	}
	if cfg.KnownHostsFile != "" {
		args = append(args, "-o", fmt.Sprintf("UserKnownHostsFile=%s", cfg.KnownHostsFile))
	}
	if cfg.StrictHostKey {
		args = append(args, "-o", "StrictHostKeyChecking=yes")
	} else {
		args = append(args, "-o", "StrictHostKeyChecking=no")
	}
	// BatchMode prevents hanging on interactive password prompts in automation/CI runs.
	args = append(args, "-o", "BatchMode=yes")
	return args
}

// sshArgs builds the ssh argument list for cfg.
func sshArgs(cfg Config) []string {
	return baseArgs(cfg, "-p")
}

// scpArgs builds the scp argument list for cfg (note scp uses uppercase -P for the port).
func scpArgs(cfg Config) []string {
	// scp uses uppercase -P for port; lowercase -p means "preserve file attributes".
	return baseArgs(cfg, "-P")
}

// pipeWaitDelay bounds how long a finished ssh may hold its output open: a connection
// master that ssh leaves in the background could otherwise keep Wait from returning.
const pipeWaitDelay = 5 * time.Second

// ignoreWaitDelay treats a command that succeeded but left its output open as succeeded.
func ignoreWaitDelay(err error) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

// withMux appends the shared-connection options of the Mux carried by ctx.
func withMux(ctx context.Context, cfg Config, args []string) []string {
	return append(args, MuxFrom(ctx).options(cfg)...)
}

// target returns the SSH destination, "user@host" or just the host when no user is set.
func target(cfg Config) string {
	if cfg.User == "" {
		return cfg.Host
	}
	return fmt.Sprintf("%s@%s", cfg.User, cfg.Host)
}

// TimeoutCtx derives a timeout context from parent, defaulting to 30s when d is non-positive.
func TimeoutCtx(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		d = 30 * time.Second
	}
	return context.WithTimeout(parent, d)
}

// logger returns the runner's logger, falling back to the default logger.
func (r *Runner) logger() *slog.Logger {
	if r != nil && r.Logger != nil {
		return r.Logger
	}
	return slog.Default()
}

// trimForError shortens long command output for error messages, keeping the head and tail.
func trimForError(v string) string {
	v = strings.TrimSpace(v)
	if len(v) <= 400 {
		return v
	}
	const (
		head = 220
		tail = 160
	)
	// Keep both the beginning and end so we preserve contextual setup logs (head)
	// and the terminal failure reason that tools print last (tail).
	return v[:head] + "...(truncated)..." + v[len(v)-tail:]
}

// sanitizeRemoteCmd redacts heredoc payloads and VLESS links so remote commands are safe to log.
func sanitizeRemoteCmd(cmd string) string {
	trimmed := strings.TrimSpace(cmd)
	// Redact heredoc payload commands because they often embed full config JSON.
	if strings.Contains(trimmed, "cat <<'JSON'") {
		return "JSON payload command (redacted)"
	}
	trimmed = vlessCmdPattern.ReplaceAllString(trimmed, "vless://[REDACTED]")
	if len(trimmed) > 500 {
		return trimmed[:500] + "...(truncated)"
	}
	return trimmed
}

// Lock keeps a remote kernel lock until release or context cancellation. It also
// excludes writers using another local workspace; an interrupted SSH releases it.
func (r *Runner) Lock(ctx context.Context, cfg Config) (context.Context, func(), error) {
	if r.DryRun {
		return ctx, func() {}, nil
	}
	lockCtx, cancel := context.WithCancel(ctx)
	args := append(withMux(ctx, cfg, sshArgs(cfg)), target(cfg), "sudo -n flock -n /var/lock/ovpn-control.lock sh -c 'printf \"OVPN_LOCKED\\n\"; cat >/dev/null'")
	cmd := exec.CommandContext(lockCtx, "ssh", args...)
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		cancel()
		return nil, nil, err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		cancel()
		return nil, nil, err
	}
	ready := make(chan error, 1)
	go func() {
		line, e := bufio.NewReader(output).ReadString('\n')
		if e == nil && line != "OVPN_LOCKED\n" {
			e = fmt.Errorf("unexpected remote lock response")
		}
		ready <- e
	}()
	abort := sync.OnceFunc(func() { _ = input.Close(); cancel(); _ = cmd.Wait() })
	// Release closes the input so the remote side exits and drops the lock before the
	// local client goes away; through a shared connection, killing the client first
	// could leave the lock held briefly after release returns.
	release := sync.OnceFunc(func() {
		_ = input.Close()
		stop := time.AfterFunc(3*time.Second, cancel)
		_ = cmd.Wait()
		stop.Stop()
		cancel()
	})
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case err = <-ready:
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = context.DeadlineExceeded
	}
	if err != nil {
		abort()
		return nil, nil, fmt.Errorf("remote writer lock unavailable")
	}
	go func() { _, _ = io.Copy(io.Discard, output); cancel() }()
	return lockCtx, release, nil
}
