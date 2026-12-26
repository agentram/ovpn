package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"xraykeeper/internal/model"
)

// TestCheckEnvValue compares the check with a real shell: a value that works in a deploy is accepted,
// and one that runs something or breaks the file is refused.
func TestCheckEnvValue(t *testing.T) {
	works := []string{
		"", "abc", "a\t ", "pa#ss!wo%rd", "pa$word", "pa$$word", "${x}y", "a=b", "a,b:c@d?e*f[g]{h,i}~j^k+l", "-1001,42",
		`"my pass"`, `'my pass; $(x) & y'`, `"a;b|c&d"`, `a\ b`, `it\'s`, "a>b", "a>b!c", "/opt/x/y.pdf", "http://xraykeeper-haproxy:9101/metrics", "пароль",
	}
	breaks := []string{
		"x$(touch ran)", "x`touch ran`", `"x$(touch ran)"`, "\"x`touch ran`\"", "x;touch ran", "x|touch ran", "x&touch ran", "x touch ran", " touch ran",
		"x\ntouch ran", "it's", `say "hi`, `end\`, "a<b", "a(b", "x>/tmp/other", "x>../other", "x>",
	}
	run := func(value string) bool {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("A="+value+"\nB=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", `set -e; . ./.env; [ "$B" = 1 ]`)
		cmd.Dir = dir
		err := cmd.Run()
		_, ran := os.Stat(filepath.Join(dir, "ran"))
		return err == nil && ran != nil
	}
	for _, value := range works {
		if err := CheckEnvValue("GRAFANA_ADMIN_PASSWORD", value); err != nil {
			t.Errorf("%q: %v", value, err)
		}
		if !run(value) {
			t.Errorf("%q does not work in a shell", value)
		}
	}
	for _, value := range breaks {
		if CheckEnvValue("GRAFANA_ADMIN_PASSWORD", value) == nil {
			t.Errorf("%q was accepted", value)
		}
	}
	for value, ok := range map[string]bool{
		"ghcr.io/xtls/xray-core:26.12.22": true, "registry.example.test:5000/x/xray@sha256:abc": true,
		"x:$IFS": false, "x:1;id": false, "x:1 -v /:/h": false, `x:"1"`: false,
	} {
		if err := CheckEnvValue("XRAY_IMAGE", value); (err == nil) != ok {
			t.Errorf("image %q: %v", value, err)
		}
	}
}

func TestRenderBundleRefusesACommandInAValue(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	in := Input{Server: model.Server{Name: "main", Host: "203.0.113.10", Domain: "vpn.example.test", XrayVersion: "26.12.22", RealityPrivateKey: "key", RealityShortIDs: "ab", RealityServerName: "www.example.test", RealityTarget: "www.example.test:443"}, RenderedOverride: []byte("{}")}
	in.AgentToken = "abc"
	bundle, err := RenderBundle(in)
	if err != nil {
		t.Fatal(err)
	}
	CleanupBundle(bundle)
	in.AgentToken = "x$(id)"
	if _, err := RenderBundle(in); err == nil {
		t.Error("a token with a command was accepted")
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("left %d folders, %v", len(left), err)
	}
}
