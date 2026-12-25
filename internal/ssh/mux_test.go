package ssh

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/ssh/sshtest"
)

func TestMuxSharesOneConnectionPerServerAndCleansUp(t *testing.T) {
	log := sshtest.Install(t)
	stdin := filepath.Join(t.TempDir(), "stdin")
	t.Setenv("FAKE_SSH_STDIN", stdin)
	mux := NewMux()
	ctx := WithMux(context.Background(), mux)
	r := &Runner{}
	main := Config{User: "root", Host: "203.0.113.5", Port: 22, KnownHostsFile: "/k/main", StrictHostKey: true}
	other := main
	other.KnownHostsFile = "/k/other"

	for i := 0; i < 3; i++ {
		if _, err := r.Exec(ctx, main, "true"); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("config"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ExecInput(ctx, main, "true", strings.NewReader("other")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ExecFile(ctx, main, file, "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Exec(ctx, other, "true"); err != nil {
		t.Fatal(err)
	}
	if got := sshtest.Count(t, log, "session"); got != 6 {
		t.Fatalf("sessions: %d, want 6", got)
	}
	// One master per distinct connection setting: the host-key file differs.
	if got := sshtest.Count(t, log, "handshake"); got != 2 {
		t.Fatalf("handshakes: %d, want 2", got)
	}
	raw, _ := os.ReadFile(log)
	if !strings.Contains(string(raw), "StrictHostKeyChecking=yes") || !strings.Contains(string(raw), "ControlMaster=auto") {
		t.Fatalf("master lost the host-key policy or mux options:\n%s", raw)
	}
	if b, err := os.ReadFile(stdin); err != nil || string(b) != "config" {
		t.Fatalf("input not passed on stdin: %q %v", b, err)
	}

	dir := mux.dir
	mux.Close()
	if got := sshtest.Count(t, log, "control exit"); got != 2 {
		t.Fatalf("masters stopped: %d, want 2", got)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("socket directory left behind: %v", err)
	}
	// After Close every call connects on its own again.
	if _, err := r.Exec(ctx, main, "true"); err != nil {
		t.Fatal(err)
	}
	if got := sshtest.Count(t, log, "handshake"); got != 3 {
		t.Fatalf("handshakes after close: %d, want 3", got)
	}
}

func TestMuxSocketDirectoryIsPrivateAndShort(t *testing.T) {
	mux := NewMux()
	defer mux.Close()
	opts := strings.Join(mux.options(Config{User: "root", Host: "example.invalid"}), " ")
	info, err := os.Stat(mux.dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("socket directory mode %v", info.Mode().Perm())
	}
	path := mux.socket(Config{User: "root", Host: "example.invalid"})
	// ssh appends a 17-byte suffix while it binds; Unix socket paths stop at 104 bytes on macOS.
	if len(path)+17 >= 104 || !strings.Contains(opts, "ControlPath="+path) {
		t.Fatalf("socket path %q (%d bytes), options %q", path, len(path), opts)
	}
}

func TestMuxCanBeTurnedOff(t *testing.T) {
	log := sshtest.Install(t)
	t.Setenv(MultiplexEnv, "off")
	mux := NewMux()
	if mux != nil {
		t.Fatal("expected no mux")
	}
	ctx := WithMux(context.Background(), mux)
	r := &Runner{}
	for i := 0; i < 2; i++ {
		if _, err := r.Exec(ctx, Config{Host: "203.0.113.5"}, "true"); err != nil {
			t.Fatal(err)
		}
	}
	mux.Close()
	if got := sshtest.Count(t, log, "handshake"); got != 2 {
		t.Fatalf("handshakes: %d, want 2", got)
	}
}

func TestDryRunExecInputDoesNotConnect(t *testing.T) {
	log := sshtest.Install(t)
	r := &Runner{DryRun: true}
	res, err := r.ExecInput(WithMux(context.Background(), NewMux()), Config{Host: "203.0.113.5"}, "cat > /tmp/x", strings.NewReader("x"))
	if err != nil || !strings.HasPrefix(res.Stdout, "DRY-RUN ssh") {
		t.Fatalf("dry run: %q %v", res.Stdout, err)
	}
	if got := sshtest.Count(t, log, "session"); got != 0 {
		t.Fatalf("dry run connected %d times", got)
	}
}

func TestWithoutMuxOpensItsOwnConnection(t *testing.T) {
	log := sshtest.Install(t)
	mux := NewMux()
	defer mux.Close()
	ctx := WithMux(context.Background(), mux)
	r := &Runner{}
	cfg := Config{User: "root", Host: "203.0.113.5", Port: 22, KnownHostsFile: "/k/main", StrictHostKey: true}
	for i := 0; i < 2; i++ {
		if _, err := r.Exec(ctx, cfg, "true"); err != nil {
			t.Fatal(err)
		}
	}
	if got := sshtest.Count(t, log, "handshake"); got != 1 {
		t.Fatalf("handshakes through the shared connection: %d, want 1", got)
	}
	// An access check must authenticate again rather than ride the shared master.
	if _, err := r.Exec(WithoutMux(ctx), cfg, "true"); err != nil {
		t.Fatal(err)
	}
	if got := sshtest.Count(t, log, "handshake"); got != 2 {
		t.Fatalf("handshakes after an access check: %d, want 2", got)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	first := lines[0]
	if !strings.Contains(first, "ServerAliveInterval=10") || !strings.Contains(first, "ServerAliveCountMax=3") {
		t.Fatalf("shared connection without keepalives: %s", first)
	}
	var check string
	for _, line := range lines {
		if strings.HasPrefix(line, "handshake") {
			check = line
		}
	}
	if strings.Contains(check, "ControlPath") {
		t.Fatalf("access check used the shared connection: %s", check)
	}
}

func TestIgnoreWaitDelayKeepsRealFailures(t *testing.T) {
	if err := ignoreWaitDelay(exec.ErrWaitDelay); err != nil {
		t.Fatalf("wait delay after success: %v", err)
	}
	failed := exec.Command("sh", "-c", "exit 3")
	failed.WaitDelay = time.Second
	if err := ignoreWaitDelay(failed.Run()); err == nil {
		t.Fatal("a failed command was reported as success")
	}
}
