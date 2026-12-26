package cli

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"xraykeeper/internal/clientcfg"
	"xraykeeper/internal/defaults"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/probe"
	"xraykeeper/internal/subscription"
	"xraykeeper/internal/xrayapi"
	"xraykeeper/internal/xraycfg"
)

// This opt-in regression uses synthetic identities and an isolated Docker network.
// Only image downloads need Internet access; tunnel traffic stays in the fixture.
func TestClientCoreCompatibility(t *testing.T) {
	if os.Getenv("XRAYKEEPER_TEST_CLIENT_COMPAT") != "1" {
		t.Skip("set XRAYKEEPER_TEST_CLIENT_COMPAT=1 to test client cores with Docker")
	}
	images := map[string]string{
		"xray":      defaults.DefaultXrayImage(""),
		"xray-link": defaults.DefaultXrayImage(""),
		"sing-box":  "ghcr.io/sagernet/sing-box:v1.14.11",
		"mihomo":    "metacubex/mihomo:v1.19.35",
	}
	// The complete profiles that a subscription link gives with ?format=.
	images["xray-profile"], images["mihomo-profile"] = images["xray"], images["mihomo"]
	for _, image := range []string{images["xray"], images["sing-box"], images["mihomo"], defaults.DefaultWebImage} {
		if _, err := compatibilityDocker("image", "inspect", image); err != nil {
			mustCompatibilityDocker(t, "pull", image)
		}
	}
	network := fmt.Sprintf("xraykeeper-client-compat-%d", time.Now().UnixNano())
	mustCompatibilityDocker(t, "network", "create", network)
	t.Cleanup(func() { _, _ = compatibilityDocker("network", "rm", network) })
	certDir, err := writeValidationTLSSelfSNICertificate()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(certDir) })
	nginx := `server {
  listen 443 ssl;
  http2 on;
  ssl_protocols TLSv1.3;
  ssl_certificate /fixture/fullchain.pem;
  ssl_certificate_key /fixture/privkey.pem;
  location / { return 200 "xraykeeper-client-compatibility\n"; }
}`
	writeCompatibilityFile(t, filepath.Join(certDir, "nginx.conf"), []byte(nginx))
	fixture := network + "-fixture"
	startCompatibilityContainer(t, fixture, network, []string{
		"--network-alias", "xraykeeper-target.invalid", "--user", "0:0",
		"-p", "127.0.0.1::443",
		"-v", certDir + ":/fixture:ro", "-v", filepath.Join(certDir, "nginx.conf") + ":/etc/nginx/conf.d/default.conf:ro",
		defaults.DefaultWebImage,
	})
	fixtureIP := strings.TrimSpace(mustCompatibilityDocker(t, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", fixture))
	certificate, err := os.ReadFile(filepath.Join(certDir, "fullchain.pem"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certificate) {
		t.Fatal("invalid fixture certificate")
	}
	fixturePort := strings.TrimSpace(mustCompatibilityDocker(t, "port", fixture, "443"))
	if err := waitCompatibilityFixture(fixturePort, roots, "xraykeeper-validation.invalid"); err != nil {
		t.Fatal(err)
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	app := newTestAppWithServer(t, true)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	serverContainer := network + "-server"
	srv.Domain, srv.XrayVersion = "xraykeeper-validation.invalid", defaults.DefaultXrayVersion
	srv.RealityPrivateKey = base64.RawURLEncoding.EncodeToString(key.Bytes())
	srv.RealityPublicKey = base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	srv.RealityServerName = "xraykeeper-validation.invalid"
	srv.RealityTarget = "xraykeeper-target.invalid:443"
	if err := app.store.UpdateServer(app.ctx, srv); err != nil {
		t.Fatal(err)
	}
	user := model.User{ServerID: srv.ID, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@example.net", Enabled: true}
	if err := app.store.AddUser(app.ctx, &user); err != nil {
		t.Fatal(err)
	}
	serverDir := t.TempDir()
	configPath, webPath := filepath.Join(serverDir, "config.json"), filepath.Join(serverDir, "nginx.conf")
	renderServer := func(version string, enabled bool) {
		t.Helper()
		cmd := app.serverCmd()
		cmd.SetArgs([]string{"set-reality-min-client-version", "main", version})
		if _, _, err := captureStdoutStderr(t, cmd.Execute); err != nil {
			t.Fatal(err)
		}
		updated, err := app.store.GetServerByName(app.ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		user.Enabled = enabled
		bundle, err := deploy.RenderBundle(deploy.Input{Server: *updated, Users: []model.User{user}, SecurityProfile: xraycfg.SecurityProfileOff, ConnectionDiagnostics: "off"})
		if err != nil {
			t.Fatal(err)
		}
		defer deploy.CleanupBundle(bundle)
		// Xray blocks private egress by default. Allow only this synthetic HTTPS
		// fixture; production rendering and its private-network protection stay intact.
		var cfg struct {
			Outbounds []map[string]any `json:"outbounds"`
		}
		if err := json.Unmarshal(bundle.ConfigRaw, &cfg); err != nil {
			t.Fatal(err)
		}
		for _, outbound := range cfg.Outbounds {
			if outbound["tag"] == "direct" {
				outbound["settings"].(map[string]any)["finalRules"] = []any{map[string]any{"action": "allow", "ip": []string{fixtureIP + "/32"}}}
			}
		}
		var rendered map[string]any
		if err := json.Unmarshal(bundle.ConfigRaw, &rendered); err != nil {
			t.Fatal(err)
		}
		rendered["outbounds"] = cfg.Outbounds
		raw, err := json.Marshal(rendered)
		if err != nil {
			t.Fatal(err)
		}
		writeCompatibilityFile(t, configPath, raw)
		source := filepath.Join(bundle.Dir, "web", "nginx.conf")
		if web, err := os.ReadFile(source); err == nil {
			writeCompatibilityFile(t, webPath, web)
			info, err := os.Stat(source)
			if err == nil {
				err = os.Chmod(webPath, info.Mode().Perm())
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	renderServer("default", true)
	startCompatibilityContainer(t, serverContainer, network, []string{"--network-alias", srv.Domain, "--network-alias", "xray", "--user", "0:0", "-p", "127.0.0.1::443", "-p", "127.0.0.1::443/udp", "-p", "127.0.0.1::8443", "-p", "127.0.0.1::13179", "-p", "127.0.0.1::13180", "-p", "127.0.0.1::10085", "-v", configPath + ":/etc/xray/config.json:ro", "-v", certDir + ":/etc/xray/certs:ro", images["xray"], "run", "-config", "/etc/xray/config.json"})
	// linkProfile selects a non-primary transport profile for the generated link.
	linkProfile := ""
	// openTunnel connects from this process, as Desk does for its check.
	openTunnel := func(t *testing.T, link string) *probe.Tunnel {
		t.Helper()
		parsed, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		linkPort := parsed.Port()
		if linkPort == "" {
			linkPort = "443"
		}
		if parsed.Scheme == "hysteria2" {
			linkPort += "/udp"
		}
		parsed.Host = strings.TrimSpace(mustCompatibilityDocker(t, "port", serverContainer, linkPort))
		cfg, err := clientcfg.FromLink(parsed.String())
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Scheme == "hysteria2" || parsed.Query().Get("security") == "tls" {
			tlsSettings := cfg.Outbounds[0]["streamSettings"].(map[string]any)["tlsSettings"].(map[string]any)
			tlsSettings["certificates"] = []any{map[string]any{"usage": "verify", "certificateFile": filepath.Join(certDir, "fullchain.pem")}}
		}
		tunnel, err := probe.Open(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		return tunnel
	}
	check := func(t *testing.T, core, fingerprint string, wantPass bool) {
		t.Helper()
		if strings.TrimSpace(mustCompatibilityDocker(t, "inspect", "--format", "{{.State.Running}}", serverContainer)) != "true" {
			logs, _ := compatibilityDocker("logs", serverContainer)
			t.Fatalf("server did not start: %s", logs)
		}
		serverPort := strings.TrimSpace(mustCompatibilityDocker(t, "port", serverContainer, "443"))
		if err := waitCompatibilityTCP(serverPort); err != nil {
			t.Fatal(err)
		}
		current, err := app.store.GetServerByName(app.ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		profile := current.NormalizedPrimaryProfile()
		if linkProfile != "" {
			profile = linkProfile
		}
		link, err := buildUserProfileLink(*current, user, profile, userLinkOptions{fingerprint: fingerprint})
		if err != nil {
			t.Fatal(err)
		}
		if core == "native-subscription" {
			link = compatibilitySubscriptionLink(t, app, current.Name, user.Username)
		}
		if core == "native" || core == "native-subscription" {
			tunnel := openTunnel(t, link)
			defer tunnel.Close()
			result, checkErr := probe.Check(context.Background(), probe.Options{
				URL: "https://" + fixtureIP + "/", ExpectedStatus: 200, Timeout: 8 * time.Second,
				MaxBodyBytes: 1024, RootCAs: roots, ServerName: "xraykeeper-validation.invalid",
			}, tunnel.DialContext)
			if result.Success != wantPass {
				t.Fatalf("native/%s traffic passed=%v, want %v: %v", fingerprint, result.Success, wantPass, checkErr)
			}
			return
		}
		if core == "mihomo-old-link" {
			core, link = "mihomo", strings.Replace(link, "&support-x25519mlkem768=true", "", 1)
		}
		var config []byte
		var command []string
		if format, ok := strings.CutSuffix(core, "-profile"); ok {
			config, command = compatibilityProfile(t, format, link)
		} else {
			config, command = compatibilityClientConfig(t, core, link)
		}
		file := filepath.Join(t.TempDir(), "client.json")
		writeCompatibilityFile(t, file, config)
		name := fmt.Sprintf("%s-client-%d", network, time.Now().UnixNano())
		args := []string{"--user", "0:0", "-p", "127.0.0.1::1080", "-v", file + ":/config.json:ro", "-v", filepath.Join(certDir, "fullchain.pem") + ":/fixture-ca.pem:ro", "-e", "SSL_CERT_FILE=/fixture-ca.pem", images[core]}
		if strings.HasPrefix(core, "mihomo") {
			args = append([]string{"-p", "127.0.0.1::9090"}, args...)
		}
		startCompatibilityContainer(t, name, network, append(args, command...))
		defer func() { _, _ = compatibilityDocker("rm", "-f", name) }()
		port := strings.TrimSpace(mustCompatibilityDocker(t, "port", name, "1080"))
		deadline := time.Now().Add(5 * time.Second)
		for {
			conn, err := net.DialTimeout("tcp", port, 250*time.Millisecond)
			if err == nil {
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				_, err = conn.Write([]byte{5, 1, 0})
				var reply [2]byte
				if err == nil {
					_, err = io.ReadFull(conn, reply[:])
				}
				_ = conn.Close()
				if err == nil && reply == [2]byte{5, 0} {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("client SOCKS listener did not start")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if strings.HasPrefix(core, "mihomo") {
			proxy := "vpn"
			if core == "mihomo-profile" {
				proxy = "VPN"
			}
			// The SOCKS listener opens before Mihomo finishes loading providers.
			controller := strings.TrimSpace(mustCompatibilityDocker(t, "port", name, "9090"))
			readyClient := &http.Client{Timeout: time.Second}
			deadline := time.Now().Add(5 * time.Second)
			for {
				response, err := readyClient.Get("http://" + controller + "/proxies/" + proxy)
				if err == nil {
					_ = response.Body.Close()
					if response.StatusCode == http.StatusOK {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatal("Mihomo provider did not become ready")
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "socks5", Host: port}), TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "xraykeeper-validation.invalid", MinVersion: tls.VersionTLS13}}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
		response, requestErr := client.Get("https://" + fixtureIP + "/")
		passed := false
		if requestErr == nil {
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			passed = err == nil && response.StatusCode == http.StatusOK && string(body) == "xraykeeper-client-compatibility\n"
		}
		if !wantPass && core == "sing-box" {
			logs, _ := compatibilityDocker("logs", name)
			if !strings.Contains(logs, "REALITY verification failed") && !strings.Contains(logs, "reality verification failed") && !strings.Contains(logs, "x509: certificate signed by unknown authority") {
				t.Fatalf("expected REALITY verification refusal, got: %v; %s", requestErr, logs)
			}
		}
		if passed != wantPass {
			logs, _ := compatibilityDocker("logs", name)
			serverLogs, _ := compatibilityDocker("logs", serverContainer)
			t.Fatalf("%s/%s traffic passed=%v, want %v; error=%v; client log=%s; server log=%s", core, fingerprint, passed, wantPass, requestErr, logs, serverLogs)
		}
	}
	t.Run("xray-default-policy", func(t *testing.T) { check(t, "xray", "chrome", true) })
	t.Run("native-default-policy", func(t *testing.T) { check(t, "native", "firefox", true) })
	t.Run("subscription-default-policy", func(t *testing.T) { check(t, "native-subscription", "firefox", true) })
	t.Run("sing-box-default-policy", func(t *testing.T) { check(t, "sing-box", "chrome", true) })
	// Links from before 1.22.0 do not ask Mihomo for the post-quantum key; `xraykeeper update` warns about it.
	for _, core := range []string{"xray-profile", "mihomo-profile"} {
		t.Run(core, func(t *testing.T) { check(t, core, "firefox", true) })
	}
	// XHTTP behind the same port and Hysteria2 next to it. The links with Vision must work as before.
	enableProfiles := func(profiles ...string) {
		t.Helper()
		for _, profile := range profiles {
			cmd := app.serverCmd()
			cmd.SetArgs([]string{"profile", "enable", "main", profile})
			if _, _, err := captureStdoutStderr(t, cmd.Execute); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkNewProfiles := func(name string) {
		t.Helper()
		for _, profile := range []string{model.TransportProfileXHTTPReality, model.TransportProfileHysteria2} {
			// After a restart Docker accepts connections before Xray does, so the fast native check is last.
			cores := []string{"xray-link", "xray-profile", "mihomo-profile", "native"}
			if profile == model.TransportProfileHysteria2 {
				cores = append(cores, "sing-box")
			}
			linkProfile = profile
			for _, core := range cores {
				t.Run(name+profile+"/"+core, func(t *testing.T) { check(t, core, "", true) })
			}
		}
		linkProfile = ""
	}
	enableProfiles(model.TransportProfileXHTTPReality, model.TransportProfileHysteria2)
	renderServer("default", true)
	mustCompatibilityDocker(t, "restart", serverContainer)
	checkNewProfiles("")
	for _, core := range []string{"xray", "native", "sing-box", "mihomo-profile"} {
		t.Run("next-to-new-profiles/"+core, func(t *testing.T) { check(t, core, "firefox", true) })
	}
	// A person who loses access must not go on with a connection that is open already.
	t.Run(model.TransportProfileHysteria2+"/removal-ends-an-open-connection", func(t *testing.T) {
		current, err := app.store.GetServerByName(app.ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		link, err := buildUserProfileLink(*current, user, model.TransportProfileHysteria2, userLinkOptions{})
		if err != nil {
			t.Fatal(err)
		}
		tunnel := openTunnel(t, link)
		defer tunnel.Close()
		transport := &http.Transport{DialContext: tunnel.DialContext, TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "xraykeeper-validation.invalid", MinVersion: tls.VersionTLS13}}
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
		get := func() error {
			response, err := client.Get("https://" + fixtureIP + "/")
			if err == nil {
				_, err = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}
			return err
		}
		for range 2 {
			if err := get(); err != nil {
				t.Fatalf("before the removal: %v", err)
			}
		}
		api, err := xrayapi.New(context.Background(), strings.TrimSpace(mustCompatibilityDocker(t, "port", serverContainer, "10085")))
		if err != nil {
			t.Fatal(err)
		}
		defer api.Close()
		if err := api.RemoveUser(context.Background(), model.TransportProfileHysteria2, user.Email); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if err := get(); err == nil {
			t.Error("the open stream still works")
		}
		transport.CloseIdleConnections()
		if err := get(); err == nil {
			t.Error("a new stream of the open connection still works")
		}
	})
	renderServer("default", false)
	mustCompatibilityDocker(t, "restart", serverContainer)
	for _, linkProfile = range []string{model.TransportProfileXHTTPReality, model.TransportProfileHysteria2} {
		t.Run(linkProfile+"/disabled-user-refused", func(t *testing.T) { check(t, "xray-link", "", false) })
	}
	linkProfile = ""
	for _, profile := range []string{model.TransportProfileXHTTPReality, model.TransportProfileHysteria2} {
		cmd := app.serverCmd()
		cmd.SetArgs([]string{"profile", "disable", "main", profile})
		if _, _, err := captureStdoutStderr(t, cmd.Execute); err != nil {
			t.Fatal(err)
		}
	}
	renderServer("default", true)
	mustCompatibilityDocker(t, "restart", serverContainer)
	t.Run("mihomo-old-link-refused", func(t *testing.T) { check(t, "mihomo-old-link", "chrome", false) })
	renderServer("26.3.27", true)
	mustCompatibilityDocker(t, "restart", serverContainer)
	t.Run("sing-box-minimum-refused", func(t *testing.T) { check(t, "sing-box", "chrome", false) })
	renderServer("1.0.0", true)
	mustCompatibilityDocker(t, "restart", serverContainer)
	for _, core := range []string{"xray", "sing-box", "mihomo", "native"} {
		for _, fingerprint := range []string{"chrome", "firefox"} {
			t.Run(core+"/"+fingerprint, func(t *testing.T) { check(t, core, fingerprint, true) })
		}
	}
	renderServer("1.0.0", false)
	mustCompatibilityDocker(t, "restart", serverContainer)
	t.Run("disabled-user-refused", func(t *testing.T) { check(t, "xray", "chrome", false) })
	t.Run("native-disabled-user-refused", func(t *testing.T) { check(t, "native", "firefox", false) })
	renderServer("default", true)
	mustCompatibilityDocker(t, "restart", serverContainer)
	t.Run("reset-restores-default-policy", func(t *testing.T) { check(t, "sing-box", "chrome", true) })
	profileCmd := app.serverCmd()
	profileCmd.SetArgs([]string{"profile", "switch", "main", model.TransportProfileTLSSelfSNIWeb})
	if _, _, err := captureStdoutStderr(t, profileCmd.Execute); err != nil {
		t.Fatal(err)
	}
	renderServer("default", true)
	mustCompatibilityDocker(t, "restart", serverContainer)
	for _, core := range []string{"xray", "sing-box", "mihomo", "native"} {
		for _, fingerprint := range []string{"chrome", "firefox"} {
			t.Run("tls-self-sni/"+core+"/"+fingerprint, func(t *testing.T) { check(t, core, fingerprint, true) })
		}
	}
	for _, core := range []string{"xray-profile", "mihomo-profile"} {
		t.Run("tls-self-sni/"+core, func(t *testing.T) { check(t, core, "firefox", true) })
	}
	t.Run("tls-self-sni/subscription", func(t *testing.T) { check(t, "native-subscription", "firefox", true) })

	// Next to the TLS profile, XHTTP + REALITY has a port of its own.
	enableProfiles(model.TransportProfileXHTTPReality, model.TransportProfileHysteria2)
	renderServer("default", true)
	mustCompatibilityDocker(t, "restart", serverContainer)
	checkNewProfiles("tls-self-sni/")

	// XHTTP on the port of the TLS profile. The web service sorts the visitors, and the links of the TLS
	// profile must work as before.
	enableProfiles(model.TransportProfileXHTTPTLS)
	renderServer("default", true)
	// The file with the secret path is for its owner only. nginx starts as on a server and must read it.
	if info, err := os.Stat(webPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v, %v", info, err)
	}
	startCompatibilityContainer(t, network+"-web", network, []string{"--network-alias", "xraykeeper-web", "-v", webPath + ":/etc/nginx/conf.d/default.conf:ro", defaults.DefaultWebImage})
	mustCompatibilityDocker(t, "restart", serverContainer)
	for _, core := range []string{"xray", "sing-box", "mihomo", "native"} {
		for _, fingerprint := range []string{"chrome", "firefox"} {
			t.Run("tls-next-to-xhttp/"+core+"/"+fingerprint, func(t *testing.T) { check(t, core, fingerprint, true) })
		}
	}
	linkProfile = model.TransportProfileXHTTPTLS
	for _, core := range []string{"xray-link", "xray-profile", "mihomo-profile", "native"} {
		t.Run(linkProfile+"/"+core, func(t *testing.T) { check(t, core, "", true) })
	}
	t.Run(linkProfile+"/client-address", func(t *testing.T) {
		gateway := strings.TrimSpace(mustCompatibilityDocker(t, "network", "inspect", "--format", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", network))
		web := strings.TrimSpace(mustCompatibilityDocker(t, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", network+"-web"))
		var seen []string
		for _, line := range strings.Split(mustCompatibilityDocker(t, "logs", serverContainer), "\n") {
			if strings.Contains(line, "["+linkProfile+" ") {
				seen = append(seen, line)
			}
		}
		if logs := strings.Join(seen, "\n"); !strings.Contains(logs, " from "+gateway+":0 accepted") || strings.Contains(logs, " from "+web+":") {
			t.Fatalf("the server does not see the client (%s, web %s):\n%s", gateway, web, logs)
		}
	})
	t.Run(linkProfile+"/visitors", func(t *testing.T) {
		current, err := app.store.GetServerByName(app.ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		path := xraycfg.XHTTPPath(linkProfile, current.RealityPublicKey)
		address := strings.TrimSpace(mustCompatibilityDocker(t, "port", serverContainer, "443/tcp"))
		for _, http2 := range []bool{false, true} {
			transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: srv.Domain, MinVersion: tls.VersionTLS13}, ForceAttemptHTTP2: http2}
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			for target, page := range map[string]bool{"/": true, path[:len(path)-1]: true, "/any/page": true, path + "/": false} {
				response, err := client.Get("https://" + address + target)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if got := response.StatusCode == http.StatusOK && strings.Contains(string(body), "<html"); got != page || (response.ProtoMajor == 2) != http2 {
					t.Errorf("%s over %s: status %d, page %v", target, response.Proto, response.StatusCode, got)
				}
			}
			transport.CloseIdleConnections()
		}
	})
	renderServer("default", false)
	mustCompatibilityDocker(t, "restart", serverContainer)
	t.Run(linkProfile+"/disabled-user-refused", func(t *testing.T) { check(t, "xray-link", "", false) })
	linkProfile = ""

	// XHTTP profiles listen on their own ports next to the primary profile.
	enableProfiles(model.TransportProfilePlainXHTTP)
	clientEncryption, serverDecryption, err := parseVLESSEncryptionOutput([]byte(mustCompatibilityDocker(t, "run", "--rm", images["xray"], "vlessenc")))
	if err != nil {
		t.Fatal(err)
	}
	current, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	current.VLESSClientEncryption = clientEncryption
	current.VLESSServerDecryption = serverDecryption
	current.EnabledProfiles = current.EnabledProfiles + "," + model.TransportProfileVLESSEncXHTTP
	if err := app.store.UpdateServer(app.ctx, current); err != nil {
		t.Fatal(err)
	}
	renderServer("default", true)
	mustCompatibilityDocker(t, "restart", serverContainer)
	for _, profile := range []string{model.TransportProfilePlainXHTTP, model.TransportProfileVLESSEncXHTTP} {
		linkProfile = profile
		t.Run(profile+"/xray", func(t *testing.T) { check(t, "xray-link", "", true) })
		t.Run(profile+"/native", func(t *testing.T) { check(t, "native", "", true) })
	}
	linkProfile = model.TransportProfileVLESSEncXHTTP
	for _, core := range []string{"xray-profile", "mihomo-profile"} {
		t.Run(linkProfile+"/"+core, func(t *testing.T) { check(t, core, "", true) })
	}
	renderServer("default", false)
	mustCompatibilityDocker(t, "restart", serverContainer)
	t.Run(model.TransportProfileVLESSEncXHTTP+"/disabled-user-refused", func(t *testing.T) { check(t, "xray-link", "", false) })
}

// Only fixture setup uses this direct request; all client assertions still cross the VPN.
func waitCompatibilityFixture(address string, roots *x509.CertPool, serverName string) error {
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: serverName, MinVersion: tls.VersionTLS13}, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for {
		response, err := client.Get("https://" + address + "/")
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(response.Body, 1024))
			_ = response.Body.Close()
			if readErr == nil && response.StatusCode == http.StatusOK && string(body) == "xraykeeper-client-compatibility\n" {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("HTTPS fixture did not become ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestCompatibilityFixtureWaitsForExpectedHTTPSResponse(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch attempts.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			_, _ = io.WriteString(w, "wrong fixture")
		default:
			_, _ = io.WriteString(w, "xraykeeper-client-compatibility\n")
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	if err := waitCompatibilityFixture(strings.TrimPrefix(server.URL, "https://"), roots, ""); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("fixture marked ready after %d attempts", attempts.Load())
	}
}

func waitCompatibilityTCP(address string) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", address, 250*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("server listener did not become ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func compatibilitySubscriptionLink(t *testing.T, app *App, server, username string) string {
	t.Helper()
	entries, err := app.subscriptionEntries(subscriptionSelection{username: username, server: server})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	store, err := subscription.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, token, err := store.Publish("", username, "", entries, false)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := subscription.NewHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer handler.Close()
	delivery := httptest.NewTLSServer(handler)
	defer delivery.Close()
	client := delivery.Client()
	client.Timeout = 3 * time.Second
	response, err := client.Get(delivery.URL + "/sub/" + id + "/" + token)
	if err != nil {
		t.Fatal("subscription HTTPS download failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatal("subscription HTTP response failed")
	}
	decoded, err := base64.StdEncoding.DecodeString(string(body))
	links := strings.Fields(string(decoded))
	if err != nil || len(links) != 1 {
		t.Fatal("subscription should deliver exactly one primary-profile link")
	}
	return links[0]
}

func compatibilityClientConfig(t *testing.T, core, link string) ([]byte, []string) {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	var config any
	var command []string
	if u.Scheme == "hysteria2" && core == "sing-box" {
		core = "sing-box-hysteria2"
	}
	switch core {
	case "sing-box-hysteria2":
		config = map[string]any{
			"log":      map[string]any{"level": "warn"},
			"inbounds": []any{map[string]any{"type": "socks", "listen": "0.0.0.0", "listen_port": 1080}},
			"outbounds": []any{map[string]any{"type": "hysteria2", "server": u.Hostname(), "server_port": 443, "password": u.User.Username(),
				"tls": map[string]any{"enabled": true, "server_name": q.Get("sni"), "alpn": []string{"h3"}}}},
		}
		command = []string{"run", "-c", "/config.json"}
	case "xray-link":
		// Use the generic link translator so XHTTP and VLESS Encryption links are tested as published.
		cfg, err := clientcfg.FromLink(link)
		if err != nil {
			t.Fatal(err)
		}
		config = map[string]any{
			"log":       map[string]any{"loglevel": "warning"},
			"inbounds":  []any{map[string]any{"listen": "0.0.0.0", "port": 1080, "protocol": "socks", "settings": map[string]any{"auth": "noauth"}}},
			"outbounds": cfg.Outbounds,
		}
		if settings, ok := cfg.Outbounds[0]["streamSettings"].(map[string]any)["tlsSettings"].(map[string]any); ok {
			// Xray does not read SSL_CERT_FILE, so the fixture certificate goes into the settings.
			settings["certificates"] = []any{map[string]any{"usage": "verify", "certificateFile": "/fixture-ca.pem"}}
		}
		command = []string{"run", "-config", "/config.json"}
	case "xray":
		config = map[string]any{
			"log":      map[string]any{"loglevel": "warning"},
			"inbounds": []any{map[string]any{"listen": "0.0.0.0", "port": 1080, "protocol": "socks", "settings": map[string]any{"auth": "noauth"}}},
			"outbounds": []any{map[string]any{
				"protocol": "vless", "settings": map[string]any{"address": u.Hostname(), "port": 443, "id": u.User.Username(), "encryption": "none", "flow": q.Get("flow")},
				"streamSettings": map[string]any{"network": "tcp", "security": "reality", "realitySettings": map[string]any{"serverName": q.Get("sni"), "password": q.Get("pbk"), "shortId": q.Get("sid"), "fingerprint": q.Get("fp"), "spiderX": q.Get("spx")}},
			}},
		}
		command = []string{"run", "-config", "/config.json"}
	case "sing-box":
		config = map[string]any{
			"log":       map[string]any{"level": "warn"},
			"inbounds":  []any{map[string]any{"type": "socks", "listen": "0.0.0.0", "listen_port": 1080}},
			"outbounds": []any{map[string]any{"type": "vless", "server": u.Hostname(), "server_port": 443, "uuid": u.User.Username(), "flow": q.Get("flow"), "tls": map[string]any{"enabled": true, "server_name": q.Get("sni"), "utls": map[string]any{"enabled": true, "fingerprint": q.Get("fp")}, "reality": map[string]any{"enabled": true, "public_key": q.Get("pbk"), "short_id": q.Get("sid")}}}},
		}
		command = []string{"run", "-c", "/config.json"}
	case "mihomo":
		config = map[string]any{
			"external-controller": "0.0.0.0:9090", "socks-port": 1080, "allow-lan": true, "bind-address": "*", "mode": "rule", "log-level": "warning",
			"proxies": []any{map[string]any{"name": "vpn", "type": "vless", "server": u.Hostname(), "port": 443, "uuid": u.User.Username(), "flow": q.Get("flow"), "tls": true, "servername": q.Get("sni"), "client-fingerprint": q.Get("fp"), "reality-opts": map[string]any{"public-key": q.Get("pbk"), "short-id": q.Get("sid"), "support-x25519mlkem768": q.Get("support-x25519mlkem768") == "true"}}},
			"rules":   []string{"MATCH,vpn"},
		}
		command = []string{"-f", "/config.json"}
	default:
		t.Fatalf("unknown client core %q", core)
	}
	if q.Get("security") == "tls" {
		cfg := config.(map[string]any)
		alpn := strings.Split(q.Get("alpn"), ",")
		switch core {
		case "xray":
			stream := cfg["outbounds"].([]any)[0].(map[string]any)["streamSettings"].(map[string]any)
			delete(stream, "realitySettings")
			stream["security"] = "tls"
			stream["tlsSettings"] = map[string]any{"serverName": q.Get("sni"), "fingerprint": q.Get("fp"), "alpn": alpn, "certificates": []any{map[string]any{"usage": "verify", "certificateFile": "/fixture-ca.pem"}}}
		case "sing-box":
			tlsSettings := cfg["outbounds"].([]any)[0].(map[string]any)["tls"].(map[string]any)
			delete(tlsSettings, "reality")
			tlsSettings["alpn"] = alpn
		case "mihomo":
			proxy := cfg["proxies"].([]any)[0].(map[string]any)
			delete(proxy, "reality-opts")
			proxy["alpn"] = alpn
		}
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return raw, command
}

// compatibilityProfile downloads a complete profile from a subscription and changes only what the
// fixture needs: the listening address, its certificate, and no direct route to private networks. The link is
// listed twice, so the automatic choice is used too.
func compatibilityProfile(t *testing.T, format, link string) ([]byte, []string) {
	t.Helper()
	dir := t.TempDir()
	store, err := subscription.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, token, err := store.Publish("", "alice", "", []subscription.Entry{{Link: link}, {Link: link}}, false)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := subscription.NewHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer handler.Close()
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/sub/"+id+"/"+token+"?format="+format, nil))
	if answer.Code != http.StatusOK {
		t.Fatalf("%s profile: status %d", format, answer.Code)
	}
	if format == "mihomo" {
		lines := []string{"socks-port: 1080", "allow-lan: true", `bind-address: "*"`, "external-controller: 0.0.0.0:9090"}
		for _, line := range strings.Split(answer.Body.String(), "\n") {
			if !strings.Contains(line, ",DIRECT,") {
				lines = append(lines, line)
			}
		}
		return []byte(strings.Join(lines, "\n")), []string{"-f", "/config.json"}
	}
	var configs []map[string]any
	if err := json.Unmarshal(answer.Body.Bytes(), &configs); err != nil || len(configs) != 3 {
		t.Fatalf("Xray profile has %d configurations: %v", len(configs), err)
	}
	for _, outbound := range configs[0]["outbounds"].([]any) {
		// Xray does not read SSL_CERT_FILE, so the fixture certificate goes into the settings.
		if settings, ok := outbound.(map[string]any)["streamSettings"].(map[string]any)["tlsSettings"].(map[string]any); ok {
			settings["certificates"] = []any{map[string]any{"usage": "verify", "certificateFile": "/fixture-ca.pem"}}
		}
	}
	configs[0]["inbounds"] = []any{map[string]any{"listen": "0.0.0.0", "port": 1080, "protocol": "socks", "settings": map[string]any{"auth": "noauth"}}}
	raw, err := json.Marshal(configs[0])
	if err != nil {
		t.Fatal(err)
	}
	return raw, []string{"run", "-config", "/config.json"}
}

func writeCompatibilityFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func startCompatibilityContainer(t *testing.T, name, network string, args []string) {
	t.Helper()
	mustCompatibilityDocker(t, append([]string{"run", "-d", "--name", name, "--network", network}, args...)...)
	t.Cleanup(func() { _, _ = compatibilityDocker("rm", "-f", name) })
}

func compatibilityDocker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return string(output), err
}

func mustCompatibilityDocker(t *testing.T, args ...string) string {
	t.Helper()
	output, err := compatibilityDocker(args...)
	if err != nil {
		t.Fatalf("docker %s failed: %v: %s", args[0], err, output)
	}
	return output
}
