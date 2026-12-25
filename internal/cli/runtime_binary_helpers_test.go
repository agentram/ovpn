package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh"
)

func TestEnsureRuntimeBinaryUsesOverride(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "xraykeeper-agent")
	if err := os.WriteFile(bin, []byte("agent"), 0o755); err != nil {
		t.Fatalf("write override binary: %v", err)
	}
	t.Setenv("XRAYKEEPER_AGENT_BINARY", bin)
	t.Setenv("XRAYKEEPER_AGENT_GOARCH", "bad-arch")

	got, err := (&App{repoRoot: t.TempDir()}).ensureAgentBinary(model.Server{})
	if err != nil {
		t.Fatalf("ensure agent binary: %v", err)
	}
	if got != bin {
		t.Fatalf("expected override path %q, got %q", bin, got)
	}
}

func TestEnsureRuntimeBinaryUsesTelegramBotOverride(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "xraykeeper-telegram-bot")
	if err := os.WriteFile(bin, []byte("bot"), 0o755); err != nil {
		t.Fatalf("write override binary: %v", err)
	}
	t.Setenv("XRAYKEEPER_TELEGRAM_BOT_BINARY", bin)
	t.Setenv("XRAYKEEPER_TELEGRAM_BOT_GOARCH", "bad-arch")

	got, err := (&App{repoRoot: t.TempDir()}).ensureTelegramBotBinary(model.Server{})
	if err != nil {
		t.Fatalf("ensure telegram bot binary: %v", err)
	}
	if got != bin {
		t.Fatalf("expected override path %q, got %q", bin, got)
	}
}

func TestEnsureRuntimeBinaryRejectsRelativeOverride(t *testing.T) {
	t.Setenv("XRAYKEEPER_AGENT_BINARY", "relative/xraykeeper-agent")

	_, err := (&App{repoRoot: t.TempDir()}).ensureAgentBinary(model.Server{})
	if err == nil || !strings.Contains(err.Error(), "XRAYKEEPER_AGENT_BINARY must be an absolute path") {
		t.Fatalf("expected absolute override error, got %v", err)
	}
}

func TestEnsureRuntimeBinaryRejectsUnsupportedArch(t *testing.T) {
	t.Setenv("XRAYKEEPER_AGENT_GOARCH", "bad-arch")

	_, err := (&App{repoRoot: t.TempDir()}).ensureAgentBinary(model.Server{})
	if err == nil || !strings.Contains(err.Error(), `unsupported XRAYKEEPER_AGENT_GOARCH: "bad-arch"`) {
		t.Fatalf("expected unsupported arch error, got %v", err)
	}
}

func TestEnsureRuntimeBinaryExplainsMissingEmbeddedAndSource(t *testing.T) {
	t.Setenv("XRAYKEEPER_AGENT_GOARCH", "ppc64")

	_, err := (&App{repoRoot: t.TempDir()}).ensureAgentBinary(model.Server{})
	if !errors.Is(err, operations.ErrRuntimeAssetUnavailable) {
		t.Fatal("expected missing runtime binary error", err)
	}
	for _, want := range []string{"no embedded asset", "XRAYKEEPER_AGENT_BINARY", "XRAYKEEPER_REPO_ROOT"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected error to contain %q, got %v", want, err)
		}
	}
}

func TestEnsureRuntimeBinaryFallsBackToSourceBuild(t *testing.T) {
	root := testRepoRoot(t)
	fakeBin := t.TempDir()
	fakeGo := filepath.Join(fakeBin, "go")
	script := `#!/bin/sh
set -eu
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    out="$1"
  fi
  shift || true
done
if [ -z "$out" ]; then
  echo "missing -o" >&2
  exit 1
fi
printf 'runtime-binary' > "$out"
`
	if err := os.WriteFile(fakeGo, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake go: %v", err)
	}
	t.Setenv("PATH", fakeBin)
	t.Setenv("XRAYKEEPER_AGENT_GOARCH", "riscv64")

	got, err := (&App{repoRoot: root}).ensureAgentBinary(model.Server{})
	if err != nil {
		t.Fatalf("ensure agent binary: %v", err)
	}
	raw, err := os.ReadFile(got)
	if err != nil {
		t.Fatalf("read built binary: %v", err)
	}
	if string(raw) != "runtime-binary" {
		t.Fatalf("unexpected built binary content: %q", string(raw))
	}
}

func TestServerProgramsFollowTheProcessor(t *testing.T) {
	asked := 0
	app := &App{ctx: context.Background()}
	app.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		asked++
		return ssh.Result{Stdout: "aarch64\n"}, nil
	}
	arm, x86 := model.Server{Name: "arm", Host: "192.0.2.1"}, model.Server{Name: "x86", Host: "192.0.2.2"}
	for _, env := range []string{"XRAYKEEPER_AGENT_GOARCH", "XRAYKEEPER_TELEGRAM_BOT_GOARCH"} {
		if got, err := app.serverGOARCH(arm, env); err != nil || got != "arm64" {
			t.Fatalf("%s: %q, %v", env, got, err)
		}
	}
	if asked != 1 {
		t.Fatalf("asked the server %d times", asked)
	}
	t.Setenv("XRAYKEEPER_AGENT_GOARCH", "amd64")
	if got, err := app.serverGOARCH(arm, "XRAYKEEPER_AGENT_GOARCH"); err != nil || got != "amd64" {
		t.Fatalf("the setting did not win: %q, %v", got, err)
	}
	app.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		return ssh.Result{Stdout: "sparc64\n"}, nil
	}
	if _, err := app.serverGOARCH(x86, "XRAYKEEPER_TELEGRAM_BOT_GOARCH"); err == nil || !strings.Contains(err.Error(), `"sparc64" of x86`) {
		t.Fatalf("err = %v", err)
	}
	// A preview does not connect.
	app.dryRun = true
	if got, err := app.serverGOARCH(x86, "XRAYKEEPER_TELEGRAM_BOT_GOARCH"); err != nil || got != "amd64" {
		t.Fatalf("%q, %v", got, err)
	}
}
