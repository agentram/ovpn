package ssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBaseArgs(t *testing.T) {
	t.Parallel()

	args := sshArgs(Config{
		Port:            2222,
		IdentityFile:    "/tmp/id",
		KnownHostsFile:  "/tmp/known_hosts",
		StrictHostKey:   true,
		ConnectTimeoutS: 15,
	})
	joined := strings.Join(args, " ")
	for _, part := range []string{"-p 2222", "ConnectTimeout=15", "-i /tmp/id", "UserKnownHostsFile=/tmp/known_hosts", "StrictHostKeyChecking=yes", "BatchMode=yes"} {
		if !strings.Contains(joined, part) {
			t.Fatalf("expected %q in args: %q", part, joined)
		}
	}
}

func TestTarget(t *testing.T) {
	t.Parallel()

	if got := target(Config{User: "debian", Host: "1.2.3.4"}); got != "debian@1.2.3.4" {
		t.Fatalf("unexpected target: %q", got)
	}
	if got := target(Config{Host: "1.2.3.4"}); got != "1.2.3.4" {
		t.Fatalf("unexpected target without user: %q", got)
	}
}

func TestExecDryRun(t *testing.T) {
	t.Parallel()

	r := &Runner{DryRun: true}
	res, err := r.Exec(context.Background(), Config{User: "debian", Host: "127.0.0.1"}, "echo ok")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(res.Stdout, "DRY-RUN ssh") || !strings.Contains(res.Stdout, "echo ok") {
		t.Fatalf("unexpected dry-run output: %q", res.Stdout)
	}
}

func TestSanitizeRemoteCmdRedactsJSONHeredoc(t *testing.T) {
	t.Parallel()

	raw := "cat <<'JSON' | curl -fsS -d @- http://127.0.0.1:9090/runtime/user/add\n{\"email\":\"alice@example.com\"}\nJSON"
	if got := sanitizeRemoteCmd(raw); got != "JSON payload command (redacted)" {
		t.Fatalf("expected redacted marker, got %q", got)
	}
}

func TestSanitizeRemoteCmdRedactsBatchedPayloads(t *testing.T) {
	t.Parallel()

	raw := "xraykeeper_post 'http://127.0.0.1:9090/users/sync' <<'JSON'\n{\"uuid\":\"secret\"}\nJSON"
	if got := sanitizeRemoteCmd(raw); strings.Contains(got, "secret") {
		t.Fatalf("payload logged: %q", got)
	}
}

func TestSanitizeRemoteCmdTruncatesLongCommand(t *testing.T) {
	t.Parallel()

	raw := strings.Repeat("x", 800)
	got := sanitizeRemoteCmd(raw)
	if !strings.HasSuffix(got, "...(truncated)") {
		t.Fatalf("expected truncated suffix, got %q", got)
	}
	if len(got) <= 500 {
		t.Fatalf("expected truncated command to keep prefix + suffix, got len=%d", len(got))
	}
}

func TestSanitizeRemoteCmdRedactsVLESSURL(t *testing.T) {
	t.Parallel()

	raw := "echo vless://uuid@example.com:443?security=reality#alice"
	got := sanitizeRemoteCmd(raw)
	if strings.Contains(got, "uuid@example.com") {
		t.Fatalf("expected VLESS URL redacted, got %q", got)
	}
	if !strings.Contains(got, "vless://[REDACTED]") {
		t.Fatalf("expected redacted marker, got %q", got)
	}
}

func TestTrimForErrorKeepsHeadAndTail(t *testing.T) {
	t.Parallel()

	input := "HEAD-MARKER-" + strings.Repeat("a", 260) + strings.Repeat("b", 260) + "-TAIL-MARKER"
	got := trimForError(input)
	if !strings.Contains(got, "...(truncated)...") {
		t.Fatalf("expected truncation marker, got %q", got)
	}
	if !strings.Contains(got, "HEAD-MARKER-") {
		t.Fatalf("expected head details to be preserved, got %q", got)
	}
	if !strings.Contains(got, "-TAIL-MARKER") {
		t.Fatalf("expected tail details to be preserved, got %q", got)
	}
	if len(got) >= len(strings.TrimSpace(input)) {
		t.Fatalf("expected output to be shorter than input")
	}
}

func TestTimeoutCtxUsesDefaultWhenDurationNonPositive(t *testing.T) {
	t.Parallel()

	ctx, cancel := TimeoutCtx(context.Background(), 0)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatalf("expected deadline to be set")
	}
	remaining := time.Until(deadline)
	if remaining < 25*time.Second || remaining > 31*time.Second {
		t.Fatalf("expected default timeout around 30s, got %s", remaining)
	}
}

func TestTimeoutCtxUsesProvidedDuration(t *testing.T) {
	t.Parallel()

	ctx, cancel := TimeoutCtx(context.Background(), 5*time.Second)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatalf("expected deadline to be set")
	}
	remaining := time.Until(deadline)
	if remaining < 4*time.Second || remaining > 6*time.Second {
		t.Fatalf("expected timeout around 5s, got %s", remaining)
	}
}

func TestWindowsUsesNoSharedConnection(t *testing.T) {
	t.Setenv(MultiplexEnv, "")
	if newMux("windows") != nil {
		t.Error("OpenSSH for Windows refuses to share a connection")
	}
	if newMux("linux") == nil || newMux("darwin") == nil {
		t.Error("connections are not shared")
	}
}

func TestLongCommandsTravelAsInputOnWindows(t *testing.T) {
	long := "printf '%s' '" + strings.Repeat("x", windowsCommandLimit) + "' | wc -c; cat; echo end"
	for goos, moved := range map[string]bool{"windows": true, "linux": false} {
		if cmd, input := commandInput(long, goos); (input != nil) != moved || (cmd == long) == moved {
			t.Errorf("%s: moved %v, want %v", goos, input != nil, moved)
		}
	}
	if cmd, input := commandInput("true", "windows"); cmd != "true" || input != nil {
		t.Error("a short command was moved")
	}
	remote, input := commandInput(long, "windows")
	run := exec.Command("sh", "-c", remote)
	run.Stdin = input
	out, err := run.CombinedOutput()
	if got := strings.Fields(string(out)); err != nil || len(got) != 2 || got[0] != fmt.Sprint(windowsCommandLimit) || got[1] != "end" {
		t.Errorf("%v: %.200s", err, out)
	}
}

func TestKnownHostsPathWithSpaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anna smith", "known_hosts")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for value, want := range map[string]string{
		path:                             `"` + filepath.ToSlash(path) + `"`,
		"/etc/hosts_a /etc/hosts_b":      "/etc/hosts_a /etc/hosts_b",
		`"/home/anna smith/known_hosts"`: `"/home/anna smith/known_hosts"`,
		"/home/anna/.ssh/known_hosts":    "/home/anna/.ssh/known_hosts",
	} {
		if args := sshArgs(Config{Host: "203.0.113.5", KnownHostsFile: value}); !slices.Contains(args, "UserKnownHostsFile="+want) {
			t.Errorf("%q has no %s", args, want)
		}
	}
}

func TestTargetIsNeverAnOption(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$FAKE_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_LOG", log)
	if _, err := (&Runner{}).Exec(context.Background(), Config{Host: "-oProxyCommand=x"}, "true"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil || !strings.HasSuffix(string(raw), "\n--\n-oProxyCommand=x\ntrue\n") {
		t.Errorf("arguments %q, %v", raw, err)
	}
	for _, bad := range [][2]string{{"-x", "h"}, {"root", "-x"}, {"ro ot", "h"}, {"root", "h\x1b"}} {
		if CheckTarget(bad[0], bad[1]) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if err := errors.Join(CheckTarget("root", "2001:db8::1"), CheckTarget("", "vpn.example.test"), CheckTarget("domain\\user", "fe80::1%en0")); err != nil {
		t.Error(err)
	}
}

func TestExecStopsAnAnswerThatIsTooLong(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nif [ \"$ENDLESS\" ]; then exec yes 'a long answer'; fi\nhead -c 3000 /dev/zero\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := Config{User: "root", Host: "203.0.113.10"}
	for _, limit := range []int{0, 3000} {
		if res, err := (&Runner{MaxOutput: limit}).Exec(t.Context(), cfg, "x"); err != nil || len(res.Stdout) != 3000 {
			t.Errorf("limit %d: %d bytes, %v", limit, len(res.Stdout), err)
		}
	}
	if res, err := (&Runner{MaxOutput: 2999}).Exec(t.Context(), cfg, "x"); !errors.Is(err, ErrTooMuchOutput) || res.Stdout != "" {
		t.Errorf("%d bytes, %v", len(res.Stdout), err)
	}
	t.Setenv("ENDLESS", "1")
	start := time.Now()
	if _, err := (&Runner{MaxOutput: 1 << 20}).Exec(t.Context(), cfg, "x"); !errors.Is(err, ErrTooMuchOutput) || time.Since(start) > 10*time.Second {
		t.Errorf("an endless answer: %v after %s", err, time.Since(start))
	}
}

// The connection can break in the middle of an answer that has secrets.
func TestHiddenOutputIsNotLogged(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\necho synthetic-user-id\necho broken pipe >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, hide := range []bool{true, false} {
		var log bytes.Buffer
		r := &Runner{Logger: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})), HideOutput: hide}
		_, err := r.Exec(context.Background(), Config{Host: "192.0.2.1", User: "root"}, "cat config.json")
		if err == nil || strings.Contains(err.Error(), "synthetic-user-id") || !strings.Contains(log.String(), "broken pipe") || strings.Contains(log.String(), "synthetic-user-id") == hide {
			t.Fatalf("hidden %t: err = %v\n%s", hide, err, log.String())
		}
	}
}
