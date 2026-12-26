package ssh

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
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
	// OnlyIdentity offers IdentityFile and no other key of the SSH agent.
	OnlyIdentity bool
}

// Runner executes SSH operations with optional dry-run logging.
type Runner struct {
	DryRun bool
	Logger *slog.Logger
	// MaxOutput ends a command that prints more bytes than this; 0 sets no limit.
	MaxOutput int
	// HideOutput keeps the output of a failed command out of the log, for commands that print
	// secrets or data of users.
	HideOutput bool
}

// ErrTooMuchOutput means that a command printed more than Runner.MaxOutput.
var ErrTooMuchOutput = errors.New("the answer of the server is too long")

// limitedBuffer keeps at most max bytes and then fails, which closes the pipe of the command.
type limitedBuffer struct {
	// Not embedded: io.Copy would read past the limit with the ReadFrom of the buffer.
	data   bytes.Buffer
	max    int
	stop   func()
	passed bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.max > 0 && b.data.Len()+len(p) > b.max {
		b.passed = true
		b.stop()
		return 0, ErrTooMuchOutput
	}
	return b.data.Write(p)
}

type Result struct {
	Stdout string
	Stderr string
}

// Exec runs a remote command over SSH and returns its captured stdout/stderr.
func (r *Runner) Exec(ctx context.Context, cfg Config, remoteCmd string) (Result, error) {
	args := sshArgs(cfg)
	args = append(args, "--", target(cfg), remoteCmd)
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
	remoteCmd, input := commandInput(remoteCommand(ctx, cfg, remoteCmd), runtime.GOOS)
	return r.run(ctx, cfg, log, append(withMux(ctx, cfg, sshArgs(cfg)), "--", target(cfg), remoteCmd), input)
}

// windowsCommandLimit leaves room for the other arguments: Windows starts no program whose
// whole command line is longer than 32767 characters.
const windowsCommandLimit = 24000

// commandInput moves a long command to the input of a remote shell where the local system could
// not start ssh with it.
func commandInput(remoteCmd, goos string) (string, io.Reader) {
	if goos != "windows" || len(remoteCmd) <= windowsCommandLimit {
		return remoteCmd, nil
	}
	// The script is read to its end first, so a program in it cannot consume the rest.
	return `sh -c "$(cat)"`, strings.NewReader(remoteCmd)
}

// optionPath quotes a path with spaces for an ssh option, which splits its value at them. A value
// whose folder does not exist stays as it is: it may be a list of files or quoted already.
func optionPath(path string) string {
	if strings.ContainsAny(path, " \t") {
		if _, err := os.Stat(filepath.Dir(path)); err == nil {
			return `"` + filepath.ToSlash(path) + `"`
		}
	}
	return path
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
		return Result{Stdout: fmt.Sprintf("DRY-RUN ssh %s", strings.Join(append(sshArgs(cfg), "--", target(cfg), remoteCmd), " "))}, nil
	}
	return r.run(ctx, cfg, log, append(withMux(ctx, cfg, sshArgs(cfg)), "--", target(cfg), remoteCommand(ctx, cfg, remoteCmd)), input)
}

func (r *Runner) run(ctx context.Context, cfg Config, log *slog.Logger, args []string, input io.Reader) (Result, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = input
	cmd.WaitDelay = pipeWaitDelay
	out, errBuf := limitedBuffer{max: r.MaxOutput, stop: stop}, limitedBuffer{max: r.MaxOutput, stop: stop}
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := ignoreWaitDelay(cmd.Run())
	if out.passed || errBuf.passed {
		return Result{}, ErrTooMuchOutput
	}
	res := Result{Stdout: out.data.String(), Stderr: errBuf.data.String()}
	if err != nil {
		stderr := trimForError(res.Stderr)
		stdout := trimForError(res.Stdout)
		if access := accessError(cfg.Host, err, res.Stderr); access != nil {
			log.Debug("remote command did not run", "stderr", stderr)
			return res, access
		}
		if r.HideOutput {
			stdout = "[hidden]"
		}
		log.Error("remote command failed", "stderr", stderr, "stdout", stdout)
		return res, fmt.Errorf("ssh exec on %s failed: %w (stderr=%q)", cfg.Host, err, stderr)
	}
	log.Debug("remote command completed")
	return res, nil
}

// UploadVar names the shell variable that holds the uploaded file in an ExecFile script.
const UploadVar = "XRAYKEEPER_UPLOAD"

// ExecFile sends a local file and runs script with it on the host in one session. The
// script finds the file at "$XRAYKEEPER_UPLOAD": a private temporary file that is removed when
// the script ends, fails or loses its connection.
func (r *Runner) ExecFile(ctx context.Context, cfg Config, localPath, script string) (Result, error) {
	file, err := os.Open(localPath)
	if err != nil {
		return Result{}, err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return Result{}, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return Result{}, err
	}
	return r.ExecInput(ctx, cfg, UploadScript(hex.EncodeToString(sum.Sum(nil)), script), file)
}

// UploadScript wraps script so that it runs only after its input arrived whole: input cut
// short by a dropped link ends like a complete one, so the checksum decides. The script
// runs in a subshell because it may set its own exit trap, and a signal must also run the
// trap here: dash skips it on HUP and TERM unless they exit through it.
func UploadScript(sum, script string) string {
	return "set -e; " + UploadVar + "=$(mktemp /tmp/xraykeeper-upload.XXXXXX); export " + UploadVar +
		"; trap 'rm -f \"$" + UploadVar + "\"' EXIT; trap 'exit 1' HUP INT TERM; cat > \"$" + UploadVar +
		"\"; printf '%s  %s\\n' " + sum + " \"$" + UploadVar + "\" | sha256sum -c - >/dev/null\n(\n" + script + "\n)"
}

// ExecStream runs a remote command over SSH, streaming its output to the given writers.
func (r *Runner) ExecStream(ctx context.Context, cfg Config, remoteCmd string, stdout, stderr io.Writer) error {
	args := sshArgs(cfg)
	args = append(args, "--", target(cfg), remoteCmd)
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

	args = append(withMux(ctx, cfg, sshArgs(cfg)), "--", target(cfg), remoteCommand(ctx, cfg, remoteCmd))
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

// sshArgs builds the ssh argument list: port, timeout, identity, host-key policy, batch mode.
func sshArgs(cfg Config) []string {
	port := cfg.Port
	if port == 0 {
		port = 22
	}
	timeout := cfg.ConnectTimeoutS
	if timeout == 0 {
		timeout = 10
	}
	args := []string{"-p", fmt.Sprint(port), "-o", fmt.Sprintf("ConnectTimeout=%d", timeout)}
	if cfg.IdentityFile != "" {
		args = append(args, "-i", cfg.IdentityFile)
		if cfg.OnlyIdentity {
			args = append(args, "-o", "IdentitiesOnly=yes")
		}
	}
	if cfg.KnownHostsFile != "" {
		args = append(args, "-o", "UserKnownHostsFile="+optionPath(cfg.KnownHostsFile))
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

// CheckTarget refuses an SSH user or host that no server has and that ssh or a terminal could
// understand as something else.
func CheckTarget(user, host string) error {
	for _, value := range []string{user, host} {
		if strings.HasPrefix(value, "-") || strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return errors.New("the SSH user or the address of the server is not allowed")
		}
	}
	return nil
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
	if strings.Contains(trimmed, "<<'JSON'") {
		return "JSON payload command (redacted)"
	}
	trimmed = vlessCmdPattern.ReplaceAllString(trimmed, "vless://[REDACTED]")
	if len(trimmed) > 500 {
		return trimmed[:500] + "...(truncated)"
	}
	return trimmed
}

// LockFile is the lock on a server that every command which changes it takes.
const LockFile = "/var/lock/xraykeeper-control.lock"

type lockedKey struct{ target string }

func lockKey(cfg Config) lockedKey { return lockedKey{fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)} }

// Locked reports whether ctx comes from Lock of the same server. The lock is not taken twice: the
// second try would wait for the first one.
func Locked(ctx context.Context, cfg Config) bool { return ctx.Value(lockKey(cfg)) != nil }

// Lock keeps a remote kernel lock until release or context cancellation. It also
// excludes writers using another local workspace; an interrupted SSH releases it.
func (r *Runner) Lock(ctx context.Context, cfg Config) (context.Context, func(), error) {
	if r.DryRun {
		return ctx, func() {}, nil
	}
	lockCtx, cancel := context.WithCancel(context.WithValue(ctx, lockKey(cfg), true))
	args := append(withMux(ctx, cfg, sshArgs(cfg)), "--", target(cfg), remoteCommand(ctx, cfg, "sudo -n flock -n "+LockFile+" sh -c 'printf \"XRAYKEEPER_LOCKED\\n\"; cat >/dev/null'"))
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
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	if err = cmd.Start(); err != nil {
		input.Close()
		cancel()
		return nil, nil, err
	}
	ready := make(chan error, 1)
	go func() {
		line, e := bufio.NewReader(output).ReadString('\n')
		if e == nil && line != "XRAYKEEPER_LOCKED\n" {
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
		timedOut := errors.Is(err, context.DeadlineExceeded)
		if timedOut || ctx.Err() != nil {
			abort()
		} else {
			release() // ssh is ending: let it say why
		}
		reason := "another operation is running on the server"
		if access := accessError(cfg.Host, exitOf(cmd), diagnostics.String()); access != nil {
			return nil, nil, access
		}
		if text := strings.TrimSpace(diagnostics.String()); text != "" {
			reason = text
		} else if timedOut {
			reason = "the server did not answer in time"
		}
		return nil, nil, fmt.Errorf("remote writer lock unavailable: %s", reason)
	}
	go func() { _, _ = io.Copy(io.Discard, output); cancel() }()
	return lockCtx, release, nil
}

// exitOf returns how a finished command failed, or nil.
func exitOf(cmd *exec.Cmd) error {
	if cmd.ProcessState == nil || cmd.ProcessState.Success() {
		return nil
	}
	return &exec.ExitError{ProcessState: cmd.ProcessState}
}
