package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xraykeeper/internal/model"
)

func TestInjectXrayProfilePortsOfNewProfiles(t *testing.T) {
	t.Parallel()

	base := "ports:\n      - \"443:443/tcp\"\n      # XRAYKEEPER_XRAY_PROFILE_PORTS\n"
	for _, tc := range []struct{ profiles, want string }{
		{"tcp,xhttp-reality", ""},
		{"tls,xhttp-reality", "      - \"8443:8443/tcp\"\n"},
		{"tcp,hy2", "      - \"443:443/udp\"\n"},
		{"tls,xhttp-reality,hy2", "      - \"8443:8443/tcp\"\n      - \"443:443/udp\"\n"},
	} {
		want := strings.Replace(base, "      # X", tc.want+"      # X", 1)
		if got := string(injectXrayProfilePorts([]byte(base), strings.Split(tc.profiles, ","))); got != want {
			t.Errorf("%s:\n%s", tc.profiles, got)
		}
	}
}

func TestRenderBundleHysteria2WithoutTheWebPage(t *testing.T) {
	t.Parallel()

	bundle, err := RenderBundle(Input{
		Server: model.Server{ID: 1, Name: "main", Host: "192.0.2.10", Domain: "vpn.example.test", XrayVersion: "26.12.22",
			RealityPrivateKey: "key", RealityPublicKey: "key", RealityShortIDs: "abcd", RealityServerName: "www.example.com", RealityTarget: "www.example.com:443",
			PrimaryProfile: model.TransportProfileRealityTCPVision, EnabledProfiles: "tcp,hy2"},
		CertificateRenewal: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer CleanupBundle(bundle)
	raw, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	compose := string(raw)
	for _, want := range []string{"\"443:443/udp\"", ":/etc/xray/certs:ro\n", "container_name: " + CertificateContainer, `"--cert-file", "/etc/xraykeeper-certs/fullchain.pem"`} {
		if strings.Count(compose, want) != 1 {
			t.Errorf("%q is there %d times, want once", want, strings.Count(compose, want))
		}
	}
	if strings.Contains(compose, "container_name: xraykeeper-web") {
		t.Error("the web service belongs to the TLS profile")
	}
}
