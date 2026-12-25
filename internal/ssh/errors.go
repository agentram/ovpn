package ssh

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// AccessError means that the command did not run, because the connection, the login or sudo
// failed. Its code is stable; the text keeps what ssh printed.
type AccessError struct {
	Host, code, cause, stderr string
	err                       error
}

func (e *AccessError) Error() string {
	text := fmt.Sprintf("ssh to %s: %s", e.Host, e.cause)
	if e.stderr != "" {
		text += fmt.Sprintf(" (%s)", e.stderr)
	}
	return text
}
func (e *AccessError) Unwrap() error { return e.err }

// Code names the cause for other programs.
func (e *AccessError) Code() string { return e.code }

// sshFailed is the exit status that ssh keeps for its own failures.
const sshFailed = 255

var accessCauses = []struct {
	code, cause string
	own         bool // only a failure of ssh itself, not of the remote command
	texts       []string
}{
	{"SSH_HOST_KEY_CHANGED", "the host key is not the saved one", true, []string{"REMOTE HOST IDENTIFICATION HAS CHANGED", "Offending "}},
	{"SSH_HOST_KEY_UNKNOWN", "the host key is not trusted yet", true, []string{"host key is known for", "Host key verification failed"}},
	{"SSH_ACCESS_FAILED", "the server refused the login", true, []string{"Permission denied", "Too many authentication failures"}},
	{"SSH_HOST_UNREACHABLE", "the address of the server was not found", true, []string{"Could not resolve hostname"}},
	{"SSH_HOST_UNREACHABLE", "nothing accepts SSH connections on this address and port", true, []string{"Connection refused"}},
	{"SSH_HOST_UNREACHABLE", "the server did not answer", true, []string{"timed out", "No route to host", "Network is unreachable", "Host is down"}},
	{"SSH_HOST_UNREACHABLE", "the connection was closed", true, []string{"Connection closed", "Connection reset", "closed by remote host", "Broken pipe", "banner exchange", "kex_exchange_identification"}},
	{"SSH_SUDO_REQUIRED", "the user cannot run sudo without a password", false, []string{"sudo: a password is required", "sudo: a terminal is required", "sudo: command not found", "sudo: not found", "is not in the sudoers file", "not allowed to execute"}},
}

// accessError returns the reason that a command did not run, or nil when it ran and failed.
func accessError(host string, err error, stderr string) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return nil
	}
	for _, c := range accessCauses {
		if c.own && exit.ExitCode() != sshFailed {
			continue
		}
		for _, text := range c.texts {
			if strings.Contains(stderr, text) {
				return &AccessError{Host: host, code: c.code, cause: c.cause, stderr: lastLine(stderr), err: err}
			}
		}
	}
	return nil
}

// lastLine is where ssh says why it gave up; a changed host key prints a page before it.
func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return trimForError(lines[len(lines)-1])
}
