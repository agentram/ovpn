package deploy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/model"
	"xraykeeper/internal/subscription"
	"xraykeeper/internal/util"
	"xraykeeper/internal/xraycfg"
)

// Input describes everything needed to render a deployable bundle.
// Optional image/credential fields are defaulted in RenderBundle to keep deploys reproducible.
type Input struct {
	// WorkDir is where the folder of the bundle is made; empty for the usual temporary folder.
	WorkDir                      string
	Server                       model.Server
	BackendServers               []model.Server
	Users                        []model.User
	ServiceUsers                 []xraycfg.ServiceUser
	ProxyRelay                   *xraycfg.ProxyRelay
	SecurityProfile              string
	ThreatDNSServers             []string
	RealityLimitFallbackUpload   *xraycfg.FallbackRateLimit
	RealityLimitFallbackDownload *xraycfg.FallbackRateLimit
	AgentBinaryPath              string
	TelegramBotBinaryPath        string
	XrayImage                    string
	AgentImage                   string
	TelegramBotImage             string
	WebImage                     string
	HAProxyImage                 string
	AgentLogLevel                string
	AgentToken                   string
	AgentHostPort                string
	TelegramBotHostPort          string
	AgentCertFile                string
	AgentCertHostPath            string
	XrayLogLevel                 string
	ConnectionDiagnostics        string
	XrayAccessLogPath            string
	XrayAccessLogMaxBytes        string
	TLSSelfSNICertDir            string
	TLSSelfSNISiteDir            string
	// SubscriptionDelivery serves prepared subscription bundles through the self-SNI web origin.
	SubscriptionDelivery bool
	// DeliveryOrigin is the address that users open, such as https://vpn.example.net.
	DeliveryOrigin string
	// CertificateRenewal adds the service that renews a certificate that XrayKeeper got.
	CertificateRenewal         bool
	PrometheusImage            string
	AlertmanagerImage          string
	GrafanaImage               string
	NodeExporterImage          string
	CAdvisorImage              string
	GrafanaAdminUser           string
	GrafanaAdminPassword       string
	GrafanaPort                string
	TelegramNotifyChatIDs      string
	TelegramOwnerUserID        string
	TelegramClientsPDFPath     string
	TelegramClientsPDFSource   string
	TelegramClientsRUPDFPath   string
	TelegramClientsRUPDFSource string
	TelegramAPIFallbackIPs     string
	TelegramAdminToken         string
	TelegramBotToken           string // empty keeps the file on the server
	TelegramLinkAddress        string
	TelegramLinkServerName     string
	TelegramLinkPublicKey      string
	TelegramLinkShortID        string
	ProxyGeoSitePath           string
	ProxyGeoIPPath             string
	RenderedOverride           []byte
}

// applyDefaults fills unset Input fields with their default images, ports, and paths.
func (in *Input) applyDefaults() {
	if in.XrayImage == "" {
		in.XrayImage = defaults.DefaultXrayImage(in.Server.XrayVersion)
	}
	if in.AgentImage == "" {
		in.AgentImage = defaults.DefaultAgentImage
	}
	in.TelegramBotImage = defaultString(in.TelegramBotImage, defaults.DefaultTelegramBotImage)
	in.WebImage = defaultString(in.WebImage, defaults.DefaultWebImage)
	in.HAProxyImage = defaultString(in.HAProxyImage, defaults.DefaultHAProxyImage)
	in.AgentLogLevel = defaultString(in.AgentLogLevel, "info")
	in.AgentHostPort = defaultString(in.AgentHostPort, "19000")
	in.TelegramBotHostPort = defaultString(in.TelegramBotHostPort, "19001")
	in.AgentCertFile = defaultString(in.AgentCertFile, "/tmp/xraykeeper-agent-cert.pem")
	in.AgentCertHostPath = defaultString(in.AgentCertHostPath, "/dev/null")
	in.ConnectionDiagnostics = defaultString(in.ConnectionDiagnostics, "basic")
	in.XrayAccessLogPath = defaultString(in.XrayAccessLogPath, "/var/log/xraykeeper/xray-access.log")
	in.XrayAccessLogMaxBytes = defaultString(in.XrayAccessLogMaxBytes, "31457280")
	in.TLSSelfSNICertDir = defaultString(in.TLSSelfSNICertDir, "/opt/xraykeeper/certs")
	in.TLSSelfSNISiteDir = defaultString(in.TLSSelfSNISiteDir, "/opt/xraykeeper/camouflage-site")
	in.PrometheusImage = defaultString(in.PrometheusImage, defaults.DefaultPrometheusImage)
	in.AlertmanagerImage = defaultString(in.AlertmanagerImage, defaults.DefaultAlertmanagerImage)
	in.GrafanaImage = defaultString(in.GrafanaImage, defaults.DefaultGrafanaImage)
	in.NodeExporterImage = defaultString(in.NodeExporterImage, defaults.DefaultNodeExporterImage)
	in.CAdvisorImage = defaultString(in.CAdvisorImage, defaults.DefaultCAdvisorImage)
	in.GrafanaAdminUser = defaultString(in.GrafanaAdminUser, "xraykeeper")
	in.GrafanaAdminPassword = defaultString(in.GrafanaAdminPassword, "change-me-now")
	in.GrafanaPort = defaultString(in.GrafanaPort, "3000")
	in.TelegramClientsPDFPath = defaultString(in.TelegramClientsPDFPath, "/opt/xraykeeper-telegram-bot/assets/clients.pdf")
	in.TelegramClientsPDFSource = defaultString(in.TelegramClientsPDFSource, "docs/clients.pdf")
	in.TelegramClientsRUPDFPath = defaultString(in.TelegramClientsRUPDFPath, "/opt/xraykeeper-telegram-bot/assets/clients-ru.pdf")
	in.TelegramClientsRUPDFSource = defaultString(in.TelegramClientsRUPDFSource, "docs/clients-ru.pdf")
	in.TelegramAPIFallbackIPs = defaultString(in.TelegramAPIFallbackIPs, "149.154.167.220")
	in.TelegramLinkAddress = defaultString(in.TelegramLinkAddress, firstNonEmpty(in.Server.Domain, in.Server.Host))
	in.TelegramLinkServerName = defaultString(in.TelegramLinkServerName, strings.TrimSpace(in.Server.RealityServerName))
	in.TelegramLinkPublicKey = defaultString(in.TelegramLinkPublicKey, strings.TrimSpace(in.Server.RealityPublicKey))
	in.TelegramLinkShortID = defaultString(in.TelegramLinkShortID, firstShortID(in.Server.RealityShortIDs))
}

// defaultString returns v when non-blank, otherwise fallback.
func defaultString(v string, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func injectXrayProfilePorts(composeTpl []byte, profiles []string) []byte {
	var extra []string
	for _, profile := range profiles {
		meta, ok := model.LookupTransportProfile(profile)
		port := model.TransportProfilePort(profiles, profile)
		if !ok || (port == 443 && meta.Network() == "tcp") {
			continue
		}
		extra = append(extra, fmt.Sprintf("      - \"%d:%d/%s\"", port, port, meta.Network()))
	}
	if len(extra) == 0 {
		return composeTpl
	}
	text := string(composeTpl)
	marker := "      # XRAYKEEPER_XRAY_PROFILE_PORTS\n"
	if strings.Contains(text, marker) {
		return []byte(strings.Replace(text, marker, strings.Join(extra, "\n")+"\n"+marker, 1))
	}
	needle := "      - \"443:443/tcp\"\n"
	return []byte(strings.Replace(text, needle, needle+strings.Join(extra, "\n")+"\n", 1))
}

func usesTLSSelfSNIProfile(profiles []string) bool {
	for _, profile := range profiles {
		if model.NormalizeTransportProfile(profile) == model.TransportProfileTLSSelfSNIWeb {
			return true
		}
	}
	return false
}

// injectXrayCertificates mounts the certificate of the domain into the Xray container.
func injectXrayCertificates(composeTpl []byte) []byte {
	marker := "      # XRAYKEEPER_XRAY_TLS_SELFSNI_VOLUMES\n"
	return []byte(strings.Replace(string(composeTpl), marker, "      - ${XRAYKEEPER_TLS_SELFSNI_CERT_DIR:-/opt/xraykeeper/certs}:/etc/xray/certs:ro\n"+marker, 1))
}

func injectTLSSelfSNIWeb(composeTpl []byte, profiles []string) []byte {
	if !usesTLSSelfSNIProfile(profiles) {
		return composeTpl
	}
	text := string(composeTpl)
	dependsMarker := "    # XRAYKEEPER_XRAY_TLS_SELFSNI_DEPENDS_ON\n"
	if strings.Contains(text, dependsMarker) {
		depends := strings.Join([]string{
			"    depends_on:",
			"      - xraykeeper-web",
			dependsMarker[:len(dependsMarker)-1],
		}, "\n") + "\n"
		text = strings.Replace(text, dependsMarker, depends, 1)
	}
	extraDependsMarker := "      # XRAYKEEPER_XRAY_TLS_SELFSNI_EXTRA_DEPENDS_ON\n"
	text = strings.Replace(text, extraDependsMarker, "      - xraykeeper-web\n"+extraDependsMarker, 1)
	serviceMarker := "  # XRAYKEEPER_CAMOUFLAGE_WEB_SERVICE\n"
	if strings.Contains(text, serviceMarker) {
		webService := `  xraykeeper-web:
    image: ${XRAYKEEPER_WEB_IMAGE}
    container_name: xraykeeper-web
    restart: unless-stopped
    expose:
      - "8080"
    volumes:
      - ${XRAYKEEPER_CAMOUFLAGE_SITE_DIR:-/opt/xraykeeper/camouflage-site}:/usr/share/nginx/html:ro
      - ./web/nginx.conf:/etc/nginx/conf.d/default.conf:ro
    logging:
      driver: json-file
      options:
        max-size: "5m"
        max-file: "3"
    networks:
      - xraykeeper-net

`
		text = strings.Replace(text, serviceMarker, webService+serviceMarker, 1)
	}
	return []byte(text)
}

// xhttpLocation passes XHTTP on to Xray. The name of Xray is resolved for each request, so that the web
// service starts without it. The time limits are long because a quiet connection must stay open, and
// the path is a secret, so errors are not logged.
const xhttpLocation = `  location ^~ %s/ {
    resolver 127.0.0.11 valid=10s;
    set $xray xray:%d;
    grpc_pass grpc://$xray;
    grpc_set_header Host $host;
    grpc_set_header X-Forwarded-For $proxy_protocol_addr;
    grpc_read_timeout 1h;
    grpc_send_timeout 1h;
    send_timeout 1h;
    client_body_timeout 1h;
    client_body_buffer_size 256k;
    client_max_body_size 0;
    error_log /dev/null emerg;
  }

`

// withXHTTP lets the web service sort the visitors of the TLS profile: XHTTP on the secret path, the
// ordinary page on all others.
func withXHTTP(nginx []byte, path string) []byte {
	text := strings.Replace(string(nginx), "  listen 8080;\n", "  listen 8080;\n  listen 8081 proxy_protocol;\n  http2 on;\n", 1)
	return []byte(strings.Replace(text, "  location / {", fmt.Sprintf(xhttpLocation, path, xraycfg.XHTTPTLSPort)+"  location / {", 1))
}

type Bundle struct {
	Dir       string
	ConfigRaw []byte
}

// renderEnv returns the .env of a server.
func renderEnv(in Input) (string, error) {
	var env strings.Builder
	for _, line := range []struct{ name, value string }{
		{"XRAY_IMAGE", in.XrayImage},
		{"XRAYKEEPER_AGENT_IMAGE", in.AgentImage},
		{"XRAYKEEPER_TELEGRAM_BOT_IMAGE", in.TelegramBotImage},
		{"XRAYKEEPER_WEB_IMAGE", in.WebImage},
		{"HAPROXY_IMAGE", in.HAProxyImage},
		{"XRAYKEEPER_AGENT_LOG_LEVEL", in.AgentLogLevel},
		{"XRAYKEEPER_AGENT_TOKEN", in.AgentToken},
		{"XRAYKEEPER_AGENT_HOST_PORT", in.AgentHostPort},
		{"XRAYKEEPER_TELEGRAM_BOT_HOST_PORT", in.TelegramBotHostPort},
		{"XRAYKEEPER_AGENT_CERT_FILE", in.AgentCertFile},
		{"XRAYKEEPER_CERT_FULLCHAIN_PATH", in.AgentCertHostPath},
		{"XRAYKEEPER_CONNECTION_DIAGNOSTICS", in.ConnectionDiagnostics},
		{"XRAYKEEPER_XRAY_ACCESS_LOG", in.XrayAccessLogPath},
		{"XRAYKEEPER_XRAY_ACCESS_LOG_MAX_BYTES", in.XrayAccessLogMaxBytes},
		{"XRAYKEEPER_TLS_SELFSNI_CERT_DIR", in.TLSSelfSNICertDir},
		{"XRAYKEEPER_CAMOUFLAGE_SITE_DIR", in.TLSSelfSNISiteDir},
		{"PROMETHEUS_IMAGE", in.PrometheusImage},
		{"ALERTMANAGER_IMAGE", in.AlertmanagerImage},
		{"GRAFANA_IMAGE", in.GrafanaImage},
		{"NODE_EXPORTER_IMAGE", in.NodeExporterImage},
		{"CADVISOR_IMAGE", in.CAdvisorImage},
		{"GRAFANA_ADMIN_USER", in.GrafanaAdminUser},
		{"GRAFANA_ADMIN_PASSWORD", in.GrafanaAdminPassword},
		{"GRAFANA_PORT", in.GrafanaPort},
		{"XRAYKEEPER_TELEGRAM_NOTIFY_CHAT_IDS", in.TelegramNotifyChatIDs},
		{"XRAYKEEPER_TELEGRAM_OWNER_USER_ID", in.TelegramOwnerUserID},
		{"XRAYKEEPER_TELEGRAM_CLIENTS_PDF_PATH", in.TelegramClientsPDFPath},
		{"XRAYKEEPER_TELEGRAM_CLIENTS_RU_PDF_PATH", in.TelegramClientsRUPDFPath},
		{"XRAYKEEPER_TELEGRAM_API_FALLBACK_IPS", in.TelegramAPIFallbackIPs},
		{"XRAYKEEPER_TELEGRAM_HAPROXY_URL", proxyTelegramHAProxyURL(in.Server)},
	} {
		if err := CheckEnvValue(line.name, line.value); err != nil {
			return "", err
		}
		fmt.Fprintf(&env, "%s=%s\n", line.name, line.value)
	}
	return env.String(), nil
}

// RenderBundle renders the full deployable bundle (config, compose files, env, monitoring assets) into a temp directory.
func RenderBundle(in Input) (*Bundle, error) {
	in.applyDefaults()
	// Delivery is served by the self-SNI web origin. Refuse rather than drop it from the
	// bundle: pushes and subscription URLs would keep pointing at this server.
	if in.SubscriptionDelivery && (in.Server.IsProxy() || !usesTLSSelfSNIProfile(in.Server.NormalizedEnabledProfiles())) {
		return nil, fmt.Errorf("subscription delivery on %s needs the self-SNI TLS profile on a backend server", in.Server.Name)
	}

	spec := xraycfg.Spec{
		Role:                    in.Server.NormalizedRole(),
		ProxyPreset:             in.Server.NormalizedProxyPreset(),
		XrayVersion:             in.Server.XrayVersion,
		Domain:                  in.Server.Domain,
		RealityPrivateKey:       in.Server.RealityPrivateKey,
		RealityPublicKey:        in.Server.RealityPublicKey,
		RealityServerName:       in.Server.RealityServerName,
		RealityTarget:           in.Server.RealityTarget,
		RealityMinClientVersion: in.Server.RealityMinClientVersion,
		VLESSServerDecryption:   in.Server.VLESSServerDecryption,
		ServiceUsers:            append([]xraycfg.ServiceUser(nil), in.ServiceUsers...),
		ProxyRelay:              in.ProxyRelay,
		SecurityProfile:         in.SecurityProfile,
		ThreatDNSServers:        append([]string(nil), in.ThreatDNSServers...),
		LimitFallbackUpload:     in.RealityLimitFallbackUpload,
		LimitFallbackDownload:   in.RealityLimitFallbackDownload,
		ShortIDs:                util.ParseCSV(in.Server.RealityShortIDs),
		EnabledProfiles:         in.Server.NormalizedEnabledProfiles(),
		APIListen:               "0.0.0.0",
		APIPort:                 10085,
		LogLevel:                in.XrayLogLevel,
		AccessLogPath:           AccessLogPath(in.ConnectionDiagnostics, in.XrayAccessLogPath),
		TLSSelfSNICertFile:      xraycfg.DefaultTLSSelfSNICertFile,
		TLSSelfSNIKeyFile:       xraycfg.DefaultTLSSelfSNIKeyFile,
		TLSSelfSNIFallbackDest:  xraycfg.DefaultTLSSelfSNIFallbackDest,
		Users:                   in.Users,
	}
	// Before any file exists, so a refusal leaves nothing behind.
	env, err := renderEnv(in)
	if err != nil {
		return nil, err
	}
	configRaw := in.RenderedOverride
	if len(configRaw) == 0 {
		configRaw, err = xraycfg.RenderServerJSON(spec)
		if err != nil {
			return nil, err
		}
	}
	tmpDir, err := os.MkdirTemp(in.WorkDir, "xraykeeper-bundle-")
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{
		"xray",
		"agent",
		"logs",
		"web",
		"haproxy",
		"geodata",
		"monitoring/prometheus/rules",
		"monitoring/alertmanager",
		"monitoring/telegram-bot",
		"monitoring/telegram-bot/assets",
		"monitoring/grafana/provisioning/alerting",
		"monitoring/grafana/provisioning/datasources",
		"monitoring/grafana/provisioning/dashboards",
		"monitoring/grafana/provisioning/plugins",
		"monitoring/grafana/dashboards",
		"monitoring/secrets",
	} {
		if err := os.MkdirAll(filepath.Join(tmpDir, sub), 0o755); err != nil {
			return nil, err
		}
	}
	// config.json carries the REALITY private key and every client UUID, so it must stay
	// owner-only rather than world-readable like the other rendered runtime files.
	if err := os.WriteFile(filepath.Join(tmpDir, "xray", "config.json"), configRaw, 0o600); err != nil {
		return nil, err
	}
	composeTpl, err := AssetFS.ReadFile("templates/docker-compose.yml.tmpl")
	if in.Server.IsProxy() {
		composeTpl, err = AssetFS.ReadFile("templates/docker-compose.proxy.yml.tmpl")
	}
	if err != nil {
		return nil, err
	}
	composeTpl = injectXrayProfilePorts(composeTpl, in.Server.NormalizedEnabledProfiles())
	composeTpl = injectTLSSelfSNIWeb(composeTpl, in.Server.NormalizedEnabledProfiles())
	delivery := in.SubscriptionDelivery
	if delivery {
		origin := ""
		if in.DeliveryOrigin != "" {
			if origin, err = subscription.ParsePublicOrigin(in.DeliveryOrigin); err != nil {
				return nil, fmt.Errorf("subscription delivery on %s: %w", in.Server.Name, err)
			}
		}
		composeTpl = injectSubscriptionDelivery(composeTpl, origin)
	}
	if in.Server.UsesCertificate() {
		composeTpl = injectXrayCertificates(composeTpl)
		if in.CertificateRenewal {
			composeTpl = injectCertificateRenewal(composeTpl)
		}
		// A path that the operator set stays.
		if in.AgentCertHostPath == "/dev/null" {
			composeTpl = watchCertificate(composeTpl)
		}
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "docker-compose.yml"), composeTpl, 0o644); err != nil {
		return nil, err
	}
	if usesTLSSelfSNIProfile(in.Server.NormalizedEnabledProfiles()) {
		nginxCfg, err := AssetFS.ReadFile("templates/web/nginx.conf")
		if err != nil {
			return nil, err
		}
		if in.Server.IsTransportProfileEnabled(model.TransportProfileXHTTPTLS) {
			nginxCfg = withXHTTP(nginxCfg, xraycfg.XHTTPPath(model.TransportProfileXHTTPTLS, in.Server.RealityPublicKey))
		}
		if delivery {
			nginxCfg = withDeliveryLocations(nginxCfg)
			for _, dir := range []string{"bundles", "invites"} {
				if err := os.MkdirAll(filepath.Join(tmpDir, "delivery", dir), 0o700); err != nil {
					return nil, err
				}
			}
		}
		if err := os.WriteFile(filepath.Join(tmpDir, "web", "nginx.conf"), nginxCfg, webConfigMode(nginxCfg)); err != nil {
			return nil, err
		}
	}
	monitoringComposeTpl, err := AssetFS.ReadFile("templates/docker-compose.monitoring.yml.tmpl")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "docker-compose.monitoring.yml"), monitoringComposeTpl, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".env"), []byte(env), 0o600); err != nil {
		return nil, err
	}
	linkConfig := fmt.Sprintf("{\n  \"address\": %q,\n  \"server_name\": %q,\n  \"public_key\": %q,\n  \"short_id\": %q\n}\n",
		in.TelegramLinkAddress,
		in.TelegramLinkServerName,
		in.TelegramLinkPublicKey,
		in.TelegramLinkShortID,
	)
	if err := os.WriteFile(filepath.Join(tmpDir, "monitoring", "telegram-bot", "link-config.json"), []byte(linkConfig), 0o600); err != nil {
		return nil, err
	}
	if in.Server.IsProxy() {
		haproxyCfg := renderHAProxyConfig(in.BackendServers)
		if err := os.WriteFile(filepath.Join(tmpDir, "haproxy", "haproxy.cfg"), []byte(haproxyCfg), 0o644); err != nil {
			return nil, err
		}
		if err := copyFile(in.ProxyGeoSitePath, filepath.Join(tmpDir, "geodata", "geosite.dat"), 0o644); err != nil {
			return nil, err
		}
		if err := copyFile(in.ProxyGeoIPPath, filepath.Join(tmpDir, "geodata", "geoip.dat"), 0o644); err != nil {
			return nil, err
		}
	}
	for _, f := range []struct {
		asset string
		dst   string
		mode  os.FileMode
	}{
		{asset: monitoringPrometheusAsset(in.Server), dst: "monitoring/prometheus/prometheus.yml", mode: 0o644},
		{asset: monitoringAlertsAsset(in.Server), dst: "monitoring/prometheus/rules/xraykeeper-alerts.yml", mode: 0o644},
		{asset: "templates/grafana-datasource.yml", dst: "monitoring/grafana/provisioning/datasources/prometheus.yml", mode: 0o644},
		{asset: "templates/grafana-dashboards.yml", dst: "monitoring/grafana/provisioning/dashboards/dashboards.yml", mode: 0o644},
		{asset: "templates/grafana-dashboard-host.json", dst: "monitoring/grafana/dashboards/xraykeeper-host.json", mode: 0o644},
		{asset: "templates/grafana-dashboard-containers.json", dst: "monitoring/grafana/dashboards/xraykeeper-containers.json", mode: 0o644},
		{asset: "templates/grafana-dashboard-agent.json", dst: "monitoring/grafana/dashboards/xraykeeper-agent.json", mode: 0o644},
		{asset: "templates/grafana-dashboard-users.json", dst: "monitoring/grafana/dashboards/xraykeeper-users.json", mode: 0o644},
		{asset: "templates/grafana-dashboard-proxy.json", dst: "monitoring/grafana/dashboards/xraykeeper-proxy.json", mode: 0o644},
	} {
		raw, err := AssetFS.ReadFile(f.asset)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(tmpDir, f.dst), raw, f.mode); err != nil {
			return nil, err
		}
	}
	alertmanagerTpl, err := AssetFS.ReadFile("templates/alertmanager.yml.tmpl")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "monitoring/alertmanager/alertmanager.yml"), alertmanagerTpl, 0o644); err != nil {
		return nil, err
	}
	// An empty file keeps the token that the server has.
	for name, token := range map[string]string{"telegram_bot_token": in.TelegramBotToken, "telegram_admin_token": in.TelegramAdminToken} {
		if token = strings.TrimSpace(token); token != "" {
			token += "\n"
		}
		if err := os.WriteFile(filepath.Join(tmpDir, "monitoring/secrets", name), []byte(token), 0o600); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "monitoring/secrets/README.txt"), []byte("Put Telegram bot token in telegram_bot_token before enabling monitoring alerts.\nOptional: put admin token in telegram_admin_token to enable Telegram restart/heal actions.\n"), 0o644); err != nil {
		return nil, err
	}
	if src := strings.TrimSpace(in.TelegramClientsPDFSource); src != "" {
		if st, err := os.Stat(src); err == nil && !st.IsDir() {
			if err := copyFile(src, filepath.Join(tmpDir, "monitoring", "telegram-bot", "assets", "clients.pdf"), 0o644); err != nil {
				return nil, err
			}
		}
	}
	if src := strings.TrimSpace(in.TelegramClientsRUPDFSource); src != "" {
		if st, err := os.Stat(src); err == nil && !st.IsDir() {
			if err := copyFile(src, filepath.Join(tmpDir, "monitoring", "telegram-bot", "assets", "clients-ru.pdf"), 0o644); err != nil {
				return nil, err
			}
		}
	}
	if in.AgentBinaryPath != "" {
		if err := copyFile(in.AgentBinaryPath, filepath.Join(tmpDir, "agent", "xraykeeper-agent"), 0o755); err != nil {
			return nil, err
		}
	}
	if in.TelegramBotBinaryPath != "" {
		if err := copyFile(in.TelegramBotBinaryPath, filepath.Join(tmpDir, "monitoring", "telegram-bot", "xraykeeper-telegram-bot"), 0o755); err != nil {
			return nil, err
		}
	}
	return &Bundle{Dir: tmpDir, ConfigRaw: configRaw}, nil
}

// AccessLogPath is where Xray writes its access log, or empty when connection diagnostics are off.
func AccessLogPath(mode string, path string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "off") {
		return ""
	}
	return strings.TrimSpace(path)
}

func renderHAProxyConfig(backends []model.Server) string {
	var b strings.Builder
	b.WriteString(`global
  log stdout format raw local0
  maxconn 2048

defaults
  log global
  mode tcp
  retries 3
  option redispatch 1
  timeout connect 2s
  timeout client 2m
  timeout server 2m
  option tcp-check

frontend foreign_in
  bind 0.0.0.0:15443
  default_backend foreign_backends

frontend stats
  bind 0.0.0.0:8404
  mode http
  http-request use-service prometheus-exporter if { path /metrics }
  stats enable
  stats uri /stats

backend foreign_backends
  balance roundrobin
  default-server inter 5s fall 2 rise 1 observe layer4 error-limit 10 on-error mark-down
`)
	for idx, backend := range backends {
		name := fmt.Sprintf("backend_%d", idx+1)
		if backend.ID > 0 {
			name = fmt.Sprintf("xraykeeper_node_%d", backend.ID)
		}
		fmt.Fprintf(&b, "  server %s %s:443 check\n", name, strings.TrimSpace(backend.Host))
	}
	return b.String()
}

// CleanupBundle removes the temporary bundle directory.
func CleanupBundle(b *Bundle) {
	if b == nil || b.Dir == "" {
		return
	}
	_ = os.RemoveAll(b.Dir)
}

// createTarGz prepares create tar gz files and filesystem state.
func createTarGz(tarPath, srcDir, goos string) error {
	f, err := os.Create(tarPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()
	return filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if goos == "windows" {
			hdr.Mode = int64(bundleMode(hdr.Name, info.IsDir()))
			if hdr.Name == "web/nginx.conf" {
				conf, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				hdr.Mode = int64(webConfigMode(conf))
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = io.Copy(tw, file)
		return err
	})
}

// webConfigMode hides the secret path of XHTTP + TLS from other accounts of the server. nginx reads its
// configuration as root.
func webConfigMode(conf []byte) os.FileMode {
	if bytes.Contains(conf, []byte("grpc_pass")) {
		return 0o600
	}
	return 0o644
}

// bundleMode is the mode of a bundle entry on the server. Windows keeps no Unix modes, so an
// archive made there takes them from here; elsewhere the files themselves have the same modes.
func bundleMode(name string, dir bool) os.FileMode {
	switch {
	case dir && (name == "delivery" || strings.HasPrefix(name, "delivery/")):
		return 0o700
	case dir:
		return 0o755
	}
	switch name {
	case "agent/xraykeeper-agent", "monitoring/telegram-bot/xraykeeper-telegram-bot":
		return 0o755
	case ".env", "xray/config.json", "monitoring/telegram-bot/link-config.json",
		"monitoring/secrets/telegram_bot_token", "monitoring/secrets/telegram_admin_token":
		return 0o600
	}
	return 0o644
}

// copyFile copies src to dst with the given file mode.
func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return nil
}

// firstShortID returns the first non-empty short id entry.
func firstShortID(raw string) string {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	for _, part := range parts {
		if v := strings.TrimSpace(part); v != "" {
			return v
		}
	}
	return ""
}

// firstNonEmpty returns the first non-empty string in order.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func monitoringPrometheusAsset(srv model.Server) string {
	if srv.IsProxy() {
		return "templates/prometheus.proxy.yml"
	}
	return "templates/prometheus.yml"
}

func monitoringAlertsAsset(srv model.Server) string {
	if srv.IsProxy() {
		return "templates/xraykeeper-alerts.proxy.yml"
	}
	return "templates/xraykeeper-alerts.yml"
}

func proxyTelegramHAProxyURL(srv model.Server) string {
	if srv.IsProxy() {
		return "http://haproxy:8404/metrics"
	}
	return ""
}
