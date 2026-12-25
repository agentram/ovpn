package defaults

import (
	"os"
	"strings"
	"testing"

	"github.com/xtls/xray-core/core"
)

// The probe and the servers must run the same Xray: a config that one of them accepts can
// be refused by another version.
func TestXrayModuleMatchesTheImage(t *testing.T) {
	if core.Version() != DefaultXrayVersion {
		t.Fatalf("go.mod has Xray %s, the image is %s; run scripts/versions.py update xray", core.Version(), DefaultXrayVersion)
	}
}

func TestExampleFilesUseTheDefaultImages(t *testing.T) {
	want := map[string]string{
		"XRAY_IMAGE": DefaultXrayImage(""), "XRAYKEEPER_AGENT_IMAGE": DefaultAgentImage, "XRAYKEEPER_TELEGRAM_BOT_IMAGE": DefaultTelegramBotImage,
		"XRAYKEEPER_WEB_IMAGE": DefaultWebImage, "PROMETHEUS_IMAGE": DefaultPrometheusImage, "ALERTMANAGER_IMAGE": DefaultAlertmanagerImage,
		"GRAFANA_IMAGE": DefaultGrafanaImage, "NODE_EXPORTER_IMAGE": DefaultNodeExporterImage, "CADVISOR_IMAGE": DefaultCAdvisorImage,
	}
	for _, name := range []string{"../../.env.example", "../../examples/.env.example"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		for line := range strings.Lines(string(raw)) {
			if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				found[key] = value
			}
		}
		for key, image := range want {
			if found[key] != image {
				t.Errorf("%s: %s=%s, want %s", name, key, found[key], image)
			}
		}
	}
	raw, err := os.ReadFile("../../ansible/inventories/example/group_vars/all.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{`xraykeeper_xray_version: "` + DefaultXrayVersion + `"`, `xraykeeper_agent_image: "` + DefaultAgentImage + `"`} {
		if !strings.Contains(string(raw), line) {
			t.Errorf("the example inventory misses %s", line)
		}
	}
}

func TestDefaultImagesHaveNoKnownProblem(t *testing.T) {
	for _, image := range []string{DefaultXrayImage(""), DefaultAgentImage, DefaultWebImage, DefaultHAProxyImage, DefaultPrometheusImage, DefaultAlertmanagerImage, DefaultGrafanaImage, DefaultNodeExporterImage, DefaultCAdvisorImage} {
		if reason := SecurityProblem(image); reason != "" {
			t.Errorf("%s: %s", image, reason)
		}
	}
	for image, bad := range map[string]bool{
		"grafana/grafana:12.4.12": true, "grafana/grafana:12.4.18": false, "grafana/grafana:latest": false,
		"nginx:1.30.5-alpine": true, "registry.example:5000/nginx": false, "prom/alertmanager:v0.34.1": true,
	} {
		if (SecurityProblem(image) != "") != bad {
			t.Errorf("SecurityProblem(%s) = %q", image, SecurityProblem(image))
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b  string
		order int
		ok    bool
	}{
		{"26.7.28", "26.12.22", -1, true}, {"v1.13.1", "1.13.1", 0, true}, {"3.2.29-alpine3.25", "3.2.25-alpine3.24", 1, true},
		{"latest", "1.0.0", 0, false}, {"1.2", "1.2.0", 0, false}, {"", "1.2.0", 0, false},
	} {
		if order, ok := CompareVersions(tc.a, tc.b); order != tc.order || ok != tc.ok {
			t.Errorf("CompareVersions(%s, %s) = %d, %v", tc.a, tc.b, order, ok)
		}
	}
}
