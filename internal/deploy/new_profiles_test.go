package deploy

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xraykeeper/internal/model"
	"xraykeeper/internal/xraycfg"
)

func TestInjectXrayProfilePortsOfNewProfiles(t *testing.T) {
	t.Parallel()

	base := "ports:\n      - \"443:443/tcp\"\n      # XRAYKEEPER_XRAY_PROFILE_PORTS\n"
	for _, tc := range []struct{ profiles, want string }{
		{"tcp,xhttp-reality", ""},
		{"tls,xhttp-reality", "      - \"8443:8443/tcp\"\n"},
		{"tls,xhttp-tls", ""},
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

func TestWebServiceSortsXHTTPByPath(t *testing.T) {
	t.Parallel()

	var mode, windows os.FileMode // of the file on disk and in an archive that is made on Windows
	render := func(profiles string) string {
		t.Helper()
		bundle, err := RenderBundle(Input{
			Server: model.Server{ID: 1, Name: "main", Host: "192.0.2.10", Domain: "vpn.example.test", XrayVersion: "26.12.22",
				RealityPrivateKey: "key", RealityPublicKey: "key", RealityShortIDs: "abcd", RealityServerName: "www.example.com", RealityTarget: "www.example.com:443",
				PrimaryProfile: model.TransportProfileTLSSelfSNIWeb, EnabledProfiles: profiles},
			SubscriptionDelivery: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer CleanupBundle(bundle)
		raw, err := os.ReadFile(filepath.Join(bundle.Dir, "web", "nginx.conf"))
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(bundle.Dir, "web", "nginx.conf"))
		if err != nil {
			t.Fatal(err)
		}
		mode, windows = info.Mode().Perm(), archivedMode(t, bundle.Dir, "web/nginx.conf")
		return string(raw)
	}
	conf := render("tls,xhttp-tls")
	if mode != 0o600 || windows != 0o600 {
		t.Errorf("other accounts can read the secret path: %v, %v", mode, windows)
	}
	for _, want := range []string{"listen 8081 proxy_protocol;", "http2 on;", "location ^~ " + xraycfg.XHTTPPath(model.TransportProfileXHTTPTLS, "key") + "/ {", "set $xray xray:8444;",
		"X-Forwarded-For $proxy_protocol_addr;", "location ^~ /sub/", "location / {"} {
		if strings.Count(conf, want) != 1 {
			t.Errorf("%q is there %d times, want once", want, strings.Count(conf, want))
		}
	}
	if conf = render("tls"); strings.Contains(conf, "8081") || strings.Contains(conf, "http2") || strings.Contains(conf, "grpc") {
		t.Errorf("the page changed while XHTTP is off:\n%s", conf)
	}
	if mode != 0o644 || windows != 0o644 {
		t.Errorf("the mode changed while XHTTP is off: %v, %v", mode, windows)
	}
}

// archivedMode is the mode of a file in an archive of the bundle that is made on Windows.
func archivedMode(t *testing.T, dir, name string) os.FileMode {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bundle.tgz")
	if err := createTarGz(path, dir, "windows"); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unpacked, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	for archive := tar.NewReader(unpacked); ; {
		header, err := archive.Next()
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == name {
			return header.FileInfo().Mode().Perm()
		}
	}
}
