package deploy

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadInstallation runs the real script on a synthetic directory.
func TestReadInstallation(t *testing.T) {
	bin := t.TempDir()
	curl := "#!/bin/sh\n[ \"$FAKE_AGENT\" = down ] && exit 7\nprintf '%s\\n' \"$*\" > \"$FAKE_CURL_LOG\"\nprintf '{\"users\":[]}'\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "curl.log")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_CURL_LOG", log)
	old := t.TempDir()
	read := func(dir string) (*Installation, string, error) {
		out, err := exec.Command("sh", "-c", readInstallationScript(dir, old)).Output()
		if err != nil {
			t.Fatal(err)
		}
		in, err := ParseInstallation(string(out))
		return in, string(out), err
	}
	dir := t.TempDir()
	if _, _, err := read(dir); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("an empty server: %v", err)
	}
	if err := os.WriteFile(filepath.Join(old, "docker-compose.yml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := read(dir); !errors.Is(err, ErrOldInstallation) {
		t.Errorf("a server with version 1.x: %v", err)
	}
	config := "{\n  \"text\": \"'quotes' $HOME\"\n}\n" + strings.Repeat("x", 5000)
	for name, content := range map[string]string{
		"xray/config.json": config, ".env": "XRAYKEEPER_AGENT_TOKEN=abc\nXRAYKEEPER_AGENT_HOST_PORT=19123\n",
		"docker-compose.yml": "services:\n  xraykeeper-delivery:\n    image: x\n    environment:\n      XRAYKEEPER_DELIVERY_PUBLIC_URL: \"https://sub.example.test\"\n",
		"last-change":        "abc 2026-01-02T03:04:05Z\n", "monitoring/secrets/telegram_bot_token": "1:synthetic\nsecond line\n", "monitoring/secrets/telegram_admin_token": "", "monitoring/telegram-bot/link-config.json": "{}",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := treeOf(t, dir)
	in, out, err := read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if string(in.Config) != config || string(in.Link) != "{}" || string(in.Users) != `{"users":[]}` || !in.Delivery || in.HAProxy {
		t.Errorf("read %+v", in)
	}
	if strings.TrimSpace(string(in.BotToken)) != "1:synthetic" || len(in.AdminToken) > 0 || !strings.Contains(string(in.DeliveryOrigin), `XRAYKEEPER_DELIVERY_PUBLIC_URL: "https://sub.example.test"`) {
		t.Errorf("tokens %q, %q, address %q", in.BotToken, in.AdminToken, in.DeliveryOrigin)
	}
	// A change made during the reading must have an ID that was not read.
	if string(in.Change) != "abc 2026-01-02T03:04:05Z\n" || !strings.HasPrefix(out, "change ") {
		t.Errorf("the last change is %q, or it is not read first", in.Change)
	}
	if call, err := os.ReadFile(log); err != nil || !strings.Contains(string(call), "Bearer abc") || !strings.Contains(string(call), "127.0.0.1:19123/users/status") || strings.Contains(string(call), "POST") {
		t.Errorf("the agent was asked with %q, %v", call, err)
	}
	if after := treeOf(t, dir); after != before {
		t.Errorf("the script changed the server:\n%s\n%s", before, after)
	}
	t.Setenv("FAKE_AGENT", "down")
	if in, _, err := read(dir); err != nil || len(in.Users) != 0 {
		t.Errorf("without the agent: %v", err)
	}
	for _, cut := range []string{out[:len(out)-5], out[:len(out)/2], ""} {
		if _, err := ParseInstallation(cut); err == nil {
			t.Error("a cut answer was accepted")
		}
	}
}

func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var tree strings.Builder
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		raw, _ := os.ReadFile(path)
		fmt.Fprintf(&tree, "%s %s %s %x\n", path, info.Mode(), info.ModTime(), sha256.Sum256(raw))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tree.String()
}
