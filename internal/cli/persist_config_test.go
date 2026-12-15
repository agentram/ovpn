package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runPersistConfig runs the install command with a local shell, as the remote
// login shell would, with sudo replaced by a stub that only drops the prefix.
func runPersistConfig(t *testing.T, remoteDir string, config, input []byte) error {
	t.Helper()
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is not available")
	}
	bin := t.TempDir()
	stub := "#!/bin/sh\ncase \"$1\" in chown) exit 0 ;; esac\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", persistConfigCommand(remoteDir, 0, config))
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdin = bytes.NewReader(input)
	return cmd.Run()
}

func TestPersistConfigCommandInstallsOnlyCompleteInput(t *testing.T) {
	remote := t.TempDir()
	target := filepath.Join(remote, "xray", "config.json")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	old := []byte(`{"old":true}`)
	if err := os.WriteFile(target, old, 0o640); err != nil {
		t.Fatal(err)
	}
	config := []byte(`{"inbounds":[{"tag":"vless"}],"outbounds":[]}`)

	if err := runPersistConfig(t, remote, config, config[:len(config)/2]); err == nil {
		t.Fatal("truncated input was accepted")
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, old) {
		t.Fatalf("config after truncated input = %q, %v; want the previous config", got, err)
	}
	assertNoTempConfig(t, remote)

	if err := runPersistConfig(t, remote, config, config); err != nil {
		t.Fatalf("complete input: %v", err)
	}
	got, err = os.ReadFile(target)
	if err != nil || !bytes.Equal(got, config) {
		t.Fatalf("config after complete input = %q, %v", got, err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o640 {
		t.Fatalf("config mode = %o, want 640", mode)
	}
	assertNoTempConfig(t, remote)
}

func TestPersistConfigCommandCreatesMissingDirectory(t *testing.T) {
	remote := t.TempDir()
	config := []byte(`{}`)
	if err := runPersistConfig(t, remote, config, config); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(remote, "xray", "config.json")); err != nil || !bytes.Equal(got, config) {
		t.Fatalf("config = %q, %v", got, err)
	}
}

func assertNoTempConfig(t *testing.T, remote string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(remote, "xray"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".config.json.") {
			t.Fatalf("temporary file %s was left behind", e.Name())
		}
	}
}
