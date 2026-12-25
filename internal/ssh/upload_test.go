package ssh

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xraykeeper/internal/util"
)

// runUpload runs the wrapped script with input as the host's shell would.
func runUpload(t *testing.T, sum, script, input string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is not installed")
	}
	cmd := exec.Command("sh", "-c", UploadScript(sum, script))
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestUploadScriptRunsWithTheWholeFileAndRemovesIt(t *testing.T) {
	content := "bundle\x00data\n"
	seen := filepath.Join(t.TempDir(), "path")
	// The script's own exit trap must not replace the one that removes the upload.
	script := `trap 'echo inner' EXIT; printf '%s' "$` + UploadVar + `" > '` + seen + `'; cat "$` + UploadVar + `"`
	out, err := runUpload(t, util.SHA256Bytes([]byte(content)), script, content)
	if err != nil || out != content+"inner\n" {
		t.Fatalf("output %q, %v", out, err)
	}
	path, err := os.ReadFile(seen)
	if err != nil || !strings.HasPrefix(string(path), "/tmp/xraykeeper-upload.") {
		t.Fatalf("upload path %q, %v", path, err)
	}
	if _, err := os.Stat(string(path)); !os.IsNotExist(err) {
		t.Fatalf("the upload was left behind: %v", err)
	}
}

func TestUploadScriptStopsOnIncompleteInputAndFailure(t *testing.T) {
	content := "complete"
	if out, err := runUpload(t, util.SHA256Bytes([]byte(content)), "echo ran", content[:4]); err == nil || strings.Contains(out, "ran") {
		t.Fatalf("truncated input was used: %q, %v", out, err)
	}
	if out, err := runUpload(t, util.SHA256Bytes([]byte(content)), "false\necho ran", content); err == nil || strings.Contains(out, "ran") {
		t.Fatalf("the script continued after a failure: %q, %v", out, err)
	}
}
