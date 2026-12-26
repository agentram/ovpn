package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"xraykeeper/internal/errtext"
)

// failingSSH answers every connection with the text and the exit status of a real failure.
func failingSSH(t *testing.T, stderr string, status int) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "text"), []byte(stderr), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\ncat '%s/text' >&2\nexit %d\n", dir, status)
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// runCLI runs a whole command line and returns what it prints to the error output.
func runCLI(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	root := NewRootCmd()
	root.SetArgs(append([]string{"--data-dir", dir}, args...))
	var stderr bytes.Buffer
	root.SetOut(&stderr)
	root.SetErr(&stderr)
	return execute(root, &stderr), stderr.String()
}

func TestConnectionErrorsNameTheirCause(t *testing.T) {
	const changed = "@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\n@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @\n@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\nHost key verification failed.\n"
	for name, tt := range map[string]struct {
		stderr string
		status int
		code   string
		says   string
	}{
		"no answer":        {"ssh: connect to host 192.0.2.10 port 22: Operation timed out\n", 255, "SSH_HOST_UNREACHABLE", "the server did not answer"},
		"closed port":      {"ssh: connect to host 192.0.2.10 port 22: Connection refused\n", 255, "SSH_HOST_UNREACHABLE", "nothing accepts SSH"},
		"unknown address":  {"ssh: Could not resolve hostname main.invalid: nodename nor servname provided, or not known\n", 255, "SSH_HOST_UNREACHABLE", "address of the server was not found"},
		"changed host key": {changed, 255, "SSH_HOST_KEY_CHANGED", "not the "},
		"unknown host key": {"No ED25519 host key is known for 192.0.2.10 and you have requested strict checking.\nHost key verification failed.\n", 255, "SSH_HOST_KEY_UNKNOWN", "trusted"},
		"wrong key":        {"root@192.0.2.10: Permission denied (publickey).\n", 255, "SSH_ACCESS_FAILED", "refused the login"},
		"no sudo":          {"sudo: a password is required\n", 1, "SSH_SUDO_REQUIRED", "cannot run sudo"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := seedRootDataDir(t)
			failingSSH(t, tt.stderr, tt.status)
			for _, args := range [][]string{{"deploy", "main"}, {"server", "test", "main"}, {"restart", "main"}} {
				status, text := runCLI(t, dir, args...)
				if status != 1 || !strings.Contains(text, tt.says) || !strings.Contains(text, "\nNext: ") || !strings.HasSuffix(text, "\nCode: "+tt.code+"\n") {
					t.Errorf("%v: exit %d:\n%s", args, status, text)
				}
				if strings.Count(text, "Error: ") != 1 || strings.Contains(text, "Usage:") {
					t.Errorf("%v printed the error more than once or the help:\n%s", args, text)
				}
			}
		})
	}
}

func TestErrorsWithoutAConnection(t *testing.T) {
	dir := seedRootDataDir(t)
	for name, tt := range map[string]struct {
		args []string
		want []string
	}{
		"unknown server":       {[]string{"deploy", "nowhere"}, []string{`Error: server "nowhere" not found`, "xraykeeper server list", "Code: SERVER_NOT_FOUND"}},
		"unknown server, read": {[]string{"server", "status", "nowhere"}, []string{`server "nowhere" not found`, "Code: SERVER_NOT_FOUND"}},
		"mistyped command":     {[]string{"server", "lst"}, []string{`unknown command "lst"`, "did you mean list", "Help: xraykeeper server --help"}},
		"mistyped top command": {[]string{"serv"}, []string{`unknown command "serv"`}},
		"unknown flag":         {[]string{"server", "list", "--nope"}, []string{"unknown flag: --nope", "Help: xraykeeper server list --help"}},
		"missing flag":         {[]string{"user", "add"}, []string{"username", "Help: "}},
		"missing argument":     {[]string{"deploy"}, []string{"Help: xraykeeper deploy --help"}},
	} {
		t.Run(name, func(t *testing.T) {
			status, text := runCLI(t, dir, tt.args...)
			if status != 1 || strings.Count(text, "Error: ") != 1 || strings.Contains(text, "Usage:") {
				t.Fatalf("exit %d:\n%s", status, text)
			}
			for _, want := range tt.want {
				if !strings.Contains(text, want) {
					t.Errorf("no %q in:\n%s", want, text)
				}
			}
		})
	}
	if status, text := runCLI(t, dir, "server"); status != 0 || !strings.Contains(text, "Available Commands:") {
		t.Fatalf("a group of commands shows its help: exit %d:\n%s", status, text)
	}
}

// Every code that a command can end with has a text, and every command in a text exists.
func TestErrorTexts(t *testing.T) {
	root := NewRootCmd()
	command := regexp.MustCompile("`xraykeeper ([^`]+)`")
	for _, code := range []string{
		"SSH_HOST_UNREACHABLE", "SSH_HOST_KEY_CHANGED", "SSH_HOST_KEY_UNKNOWN", "SSH_ACCESS_FAILED", "SSH_SUDO_REQUIRED", "SSH_PASSWORD_REFUSED", "SSH_PASSWORD_CHANGE_REQUIRED", "SSH_KEY_INSTALL_FAILED", "SERVER_IN_USE", "SERVER_NOT_ACCEPTED", "SERVER_TOO_OLD", "SERVER_ADOPT_CONFLICT", "SERVER_NOT_FOUND", "USER_NOT_FOUND",
		"NO_ENABLED_SERVERS", "IDENTITY_CONFLICT", "USER_ASSIGNMENT_CONFLICT", "SERVER_BUSY", "BACKUP_FAILED", "TOOL_UNAVAILABLE", "TRAFFIC_CONFIRMATION_REQUIRED",
		"DELIVERY_UNAVAILABLE", "DELIVERY_HOST_ACTIVE", "DELIVERY_HELD", "SUBSCRIPTION_LABELS_INVALID", "SUBSCRIPTION_NO_READY_PROFILES", "SUBSCRIPTION_NODE_UNAVAILABLE",
		"SUBSCRIPTION_USER_NOT_FOUND", "WORKSPACE_BUSY", "WORKSPACE_NEWER", "STALE_PLAN", "INVALID_PARAMS", "OPERATION_UNAVAILABLE", "RUNTIME_ASSET_UNAVAILABLE",
		"SERVER_NOT_READY", "INTERRUPTED", "APPLY_UNVERIFIED", "DEPENDENCY_FAILED", "HA_BACKENDS_REQUIRED", "HA_BACKENDS_INCOMPATIBLE",
	} {
		text, ok := errtext.Lookup(code)
		if !ok || text.Cause == "" || !strings.HasSuffix(text.Next, ".") {
			t.Errorf("%s has no text", code)
		}
		for _, match := range command.FindAllStringSubmatch(text.Next, -1) {
			words := strings.Fields(match[1])
			cmd, rest, err := root.Find(words)
			if err != nil || cmd.RunE == nil {
				t.Errorf("%s: no command `xraykeeper %s`", code, match[1])
				continue
			}
			for _, word := range rest {
				if name, _, _ := strings.Cut(strings.TrimPrefix(word, "--"), "="); strings.HasPrefix(word, "--") && cmd.Flags().Lookup(name) == nil {
					t.Errorf("%s: `xraykeeper %s` has no %s", code, match[1], word)
				}
			}
		}
	}
}
