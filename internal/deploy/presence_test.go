package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"xraykeeper/internal/util"
)

// TestPresenceCommand runs the real script with a fake sudo and docker on synthetic directories.
func TestPresenceCommand(t *testing.T) {
	const noContainers = "#!/bin/sh\nexit 0\n"
	prepared := []string{"opt/.env", "opt/xray/config.json", "opt/agent/", "opt/certs/fullchain.pem", "opt/camouflage-site/index.html", "opt/docker-compose.base.yml", "backups/"}
	for _, tc := range []struct {
		name   string
		files  []string // a name with a slash at the end is a directory
		docker string   // empty: Docker is not installed
		noSudo bool
		want   Presence
	}{
		{name: "clean system without Docker", want: PresenceAbsent},
		{name: "clean system with Docker", docker: noContainers, want: PresenceAbsent},
		{name: "containers of other software", docker: "#!/bin/sh\n[ \"$1\" != ps ] || echo web-xraykeeper-like\n", want: PresenceAbsent},
		{name: "host prepared before the first install", files: prepared, docker: noContainers, want: PresenceAbsent},
		{name: "empty directories of an interrupted init", files: []string{"opt/", "backups/"}, docker: noContainers, want: PresenceAbsent},
		{name: "installed", files: []string{"opt/docker-compose.yml", "opt/.env"}, docker: noContainers, want: PresencePresent},
		{name: "only the agent binary is left", files: []string{"opt/agent/xraykeeper-agent"}, want: PresencePresent},
		{name: "only delivered subscriptions are left", files: []string{"opt/delivery/bundles/"}, want: PresencePresent},
		{name: "prepared host with a staged bundle", files: append([]string{"opt/.incoming/"}, prepared...), want: PresencePresent},
		{name: "backups are left", files: []string{"backups/main.tgz"}, docker: noContainers, want: PresencePartial},
		{name: "counters are left without Docker", files: []string{"volume/"}, want: PresencePartial},
		{name: "a stopped container is left", docker: "#!/bin/sh\n[ \"$1\" != ps ] || echo xraykeeper-agent\n", want: PresencePartial},
		{name: "a volume is left", docker: "#!/bin/sh\n[ \"$1\" != volume ] || echo xraykeeper_xraykeeper-agent-data\n", want: PresencePartial},
		{name: "Docker does not answer", docker: "#!/bin/sh\nexit 1\n", want: PresenceUnknown},
		{name: "sudo is refused", noSudo: true, want: PresenceUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin := t.TempDir(), t.TempDir()
			for _, tool := range []string{"sh", "ls", "grep"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Skipf("%s is not available", tool)
				}
				if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
			sudo := "#!/bin/sh\n[ \"$1\" = -n ] || exit 9\nshift\nexec \"$@\"\n"
			if tc.noSudo {
				sudo = "#!/bin/sh\necho 'sudo: a password is required' >&2\nexit 1\n"
			}
			scripts := map[string]string{"sudo": sudo}
			if tc.docker != "" {
				scripts["docker"] = tc.docker
			}
			for name, body := range scripts {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range tc.files {
				path := filepath.Join(root, name)
				dir := filepath.Dir(path)
				if strings.HasSuffix(name, "/") {
					dir = path
				}
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if dir != path {
					if err := os.WriteFile(path, []byte("synthetic"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			cmd := exec.Command(filepath.Join(bin, "sh"), "-c", presenceCommand(filepath.Join(root, "opt"), filepath.Join(root, "backups"), filepath.Join(root, "volume")))
			cmd.Env = []string{"PATH=" + bin}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("the check failed: %v", err)
			}
			if got := ParsePresence(string(out)); got != tc.want {
				t.Fatalf("presence = %s (output %q), want %s", got, out, tc.want)
			}
		})
	}
}

func TestParsePresenceDoesNotGuess(t *testing.T) {
	for _, out := range []string{"", "DRY-RUN ssh", "absent absent", "motd\nabsent", "Absent"} {
		if got := ParsePresence(out); got != PresenceUnknown {
			t.Errorf("ParsePresence(%q) = %s, want unknown", out, got)
		}
	}
}

func TestOwnerCommand(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		if err := os.WriteFile(filepath.Join(bin, "sha256sum"), []byte("#!/bin/sh\nexec shasum -a 256\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const config = "{\n  \"realitySettings\": {\n    \"privateKey\": \"secret-key\",\n    \"show\": false\n  }\n}\n"
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"empty server":               {nil, "none"},
		"prepared by Ansible":        {map[string]string{"docker-compose.base.yml": "", "xray/config.json": config}, "none"},
		"installed":                  {map[string]string{"docker-compose.yml": "", "xray/config.json": config}, util.SHA256Bytes([]byte("secret-key")) + "\ninstalled"},
		"installed without REALITY":  {map[string]string{"docker-compose.yml": "", "xray/config.json": "{}", ".env": "A=1\nXRAYKEEPER_AGENT_TOKEN=secret-token\n"}, util.SHA256Bytes([]byte("secret-token")) + "\ninstalled"},
		"installed, nothing to tell": {map[string]string{"docker-compose.yml": "", "xray/config.json": "{}"}, "installed"},
	} {
		dir := filepath.Join(t.TempDir(), "a folder")
		for file, body := range tc.files {
			path := filepath.Join(dir, file)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, err := exec.Command("sh", "-c", ownerCommand("'"+dir+"'")).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != tc.want {
			t.Errorf("%s: %q, %v; want %q", name, out, err, tc.want)
		}
	}
}
