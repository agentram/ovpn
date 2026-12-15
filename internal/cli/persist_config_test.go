package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runPersistConfig runs the install command with a local shell, as the remote
// login shell would. Stubs log the privileged steps and the rename in order; the
// sudo stub skips chown, which needs root.
func runPersistConfig(t *testing.T, remoteDir string, config, input []byte) ([]string, error) {
	t.Helper()
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is not available")
	}
	mv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "calls.log")
	stubs := map[string]string{
		"sudo": "#!/bin/sh\n[ \"$1\" = -n ] || exit 1\nshift\necho \"$1\" >> \"$STUB_LOG\"\ncase \"$1\" in chown) exit 0 ;; esac\nexec \"$@\"\n",
		"mv":   "#!/bin/sh\necho mv >> \"$STUB_LOG\"\nexec " + mv + " \"$@\"\n",
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", "-c", persistConfigCommand(remoteDir, 0, config))
	cmd.Env = append(os.Environ(), "STUB_LOG="+log, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdin = bytes.NewReader(input)
	err = cmd.Run()
	raw, _ := os.ReadFile(log)
	return strings.Fields(string(raw)), err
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

	if calls, err := runPersistConfig(t, remote, config, config[:len(config)/2]); err == nil || len(calls) != 0 {
		t.Fatalf("truncated input was accepted: %v, ran %v", err, calls)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, old) {
		t.Fatalf("config after truncated input = %q, %v; want the previous config", got, err)
	}
	assertNoTempConfig(t, remote)

	calls, err := runPersistConfig(t, remote, config, config)
	if err != nil {
		t.Fatalf("complete input: %v", err)
	}
	// Owner and mode are set while the file is still private, then it is renamed.
	if strings.Join(calls, " ") != "chown chmod mv" {
		t.Fatalf("install steps %v, want chown chmod mv", calls)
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
	if _, err := runPersistConfig(t, remote, config, config); err != nil {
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

func TestPersistConfigCommandRemovesPartialFileWhenStopped(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is not available")
	}
	// dash, the remote /bin/sh on Debian and Ubuntu, skips the EXIT trap on a signal.
	shell, err := exec.LookPath("dash")
	if err != nil {
		shell = "sh"
	}
	remote := t.TempDir()
	cmd := exec.Command(shell, "-c", persistConfigCommand(remote, 0, []byte(`{}`)))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// A dropped session signals the shell and closes its input mid-transfer.
	if _, err := input.Write([]byte(`{`)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		matches, _ := filepath.Glob(filepath.Join(remote, "xray", ".config.json.*"))
		if len(matches) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the install did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	_ = input.Close()
	_ = cmd.Wait()
	assertNoTempConfig(t, remote)
	if _, err := os.Stat(filepath.Join(remote, "xray", "config.json")); !os.IsNotExist(err) {
		t.Fatalf("a stopped install left config.json: %v", err)
	}
}
