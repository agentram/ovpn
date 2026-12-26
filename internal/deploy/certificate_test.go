package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xraykeeper/internal/model"
	"xraykeeper/internal/xraycfg"
)

func TestCertificateServices(t *testing.T) {
	program := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(program, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{model.ServerRoleVPN, model.ServerRoleProxy} {
		t.Run(role, func(t *testing.T) {
			compose := func(profile string, renewal bool, path string) string {
				t.Helper()
				bundle, err := RenderBundle(Input{
					Server: model.Server{ID: 1, Name: "main", Role: role, Host: "192.0.2.10", Domain: "vpn.example.test", XrayVersion: "26.12.22",
						RealityPrivateKey: "key", RealityPublicKey: "key", RealityShortIDs: "abcd", RealityServerName: "www.example.com", RealityTarget: "www.example.com:443",
						EnabledProfiles: profile, PrimaryProfile: profile},
					ProxyRelay: &xraycfg.ProxyRelay{Closed: true}, ProxyGeoSitePath: program, ProxyGeoIPPath: program,
					CertificateRenewal: renewal, AgentCertHostPath: path,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer CleanupBundle(bundle)
				raw, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
				if err != nil {
					t.Fatal(err)
				}
				return string(raw)
			}
			const watched = `"--cert-file", "/etc/xraykeeper-certs/fullchain.pem"`
			managed := compose(model.TransportProfileTLSSelfSNIWeb, true, "")
			for _, want := range []string{
				"container_name: " + CertificateContainer, "network_mode: host", `user: "0:65532"`, "read_only: true", "- NET_BIND_SERVICE",
				"${XRAYKEEPER_TLS_SELFSNI_CERT_DIR:-/opt/xraykeeper/certs}:/srv/certs\n", watched,
				"${XRAYKEEPER_TLS_SELFSNI_CERT_DIR:-/opt/xraykeeper/certs}:/etc/xraykeeper-certs:ro\n",
			} {
				if strings.Count(managed, want) != 1 {
					t.Errorf("%q is there %d times, want once", want, strings.Count(managed, want))
				}
			}
			other := compose(model.TransportProfileTLSSelfSNIWeb, false, "")
			if strings.Contains(other, CertificateContainer) || !strings.Contains(other, watched) {
				t.Error("a certificate of another tool must be watched, and not renewed")
			}
			if strings.Contains(compose(model.TransportProfileTLSSelfSNIWeb, false, "/etc/ssl/mine.pem"), watched) {
				t.Error("the path that the operator set is lost")
			}
			if reality := compose(model.TransportProfileRealityTCPVision, true, ""); strings.Contains(reality, CertificateContainer) || strings.Contains(reality, "xraykeeper-certs") {
				t.Error("a server without the TLS profile changed")
			}
		})
	}
}
