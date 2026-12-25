package deploy

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/xraycfg"
)

// TestRootComposeMirrorsEmbeddedTemplates guards against the duplicate-template drift that used to
// exist between the repo-root compose files (validated in CI) and the templates actually shipped to
// hosts. They must stay byte-identical so `docker compose config` validates what really deploys.
func TestRootComposeMirrorsEmbeddedTemplates(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"../../docker-compose.yml":            "templates/docker-compose.yml.tmpl",
		"../../docker-compose.monitoring.yml": "templates/docker-compose.monitoring.yml.tmpl",
	}
	for rootPath, assetName := range cases {
		want, err := AssetFS.ReadFile(assetName)
		if err != nil {
			t.Fatalf("read embedded template %s: %v", assetName, err)
		}
		got, err := os.ReadFile(rootPath)
		if err != nil {
			t.Fatalf("read root compose %s: %v", rootPath, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s drifted from %s; keep them byte-identical so CI validates the shipped file", rootPath, assetName)
		}
	}
}

func TestAnsibleCamouflageCertsReadableByXrayRuntimeGroup(t *testing.T) {
	t.Parallel()

	taskRaw, err := os.ReadFile("../../ansible/roles/security/tasks/camouflage.yml")
	if err != nil {
		t.Fatalf("read camouflage tasks: %v", err)
	}
	task := string(taskRaw)
	for _, want := range []string{
		"name: Ensure self-SNI certificate directory exists",
		"group: \"65532\"",
		"mode: \"0750\"",
	} {
		if !strings.Contains(task, want) {
			t.Fatalf("camouflage cert directory task missing %q:\n%s", want, task)
		}
	}

	hookRaw, err := os.ReadFile("../../ansible/roles/security/templates/xraykeeper-camouflage-cert-deploy.sh.j2")
	if err != nil {
		t.Fatalf("read camouflage cert deploy hook: %v", err)
	}
	hook := string(hookRaw)
	for _, want := range []string{
		`install -d -m 0750 -o root -g 65532 "$cert_dir"`,
		`install -m 0644 -o root -g 65532 "$live_dir/fullchain.pem" "$cert_dir/fullchain.pem"`,
		`install -m 0640 -o root -g 65532 "$live_dir/privkey.pem" "$cert_dir/privkey.pem"`,
	} {
		if !strings.Contains(hook, want) {
			t.Fatalf("camouflage cert hook missing %q:\n%s", want, hook)
		}
	}
}

type fakeRunner struct {
	execCmds []string
	uploads  []string
	status   string
}

type failingRunner struct {
	fakeRunner
	failOn string
	err    error
}

type blockingRunner struct {
	fakeRunner
}

func (f *failingRunner) Exec(_ context.Context, _ ssh.Config, remoteCmd string) (ssh.Result, error) {
	f.execCmds = append(f.execCmds, remoteCmd)
	if f.failOn != "" && strings.Contains(remoteCmd, f.failOn) {
		return ssh.Result{Stderr: f.err.Error()}, f.err
	}
	if strings.Contains(remoteCmd, "docker compose") && strings.Contains(remoteCmd, " ps") {
		return ssh.Result{Stdout: f.status}, nil
	}
	return ssh.Result{}, nil
}

func (f *fakeRunner) Exec(_ context.Context, _ ssh.Config, remoteCmd string) (ssh.Result, error) {
	f.execCmds = append(f.execCmds, remoteCmd)
	if strings.Contains(remoteCmd, "docker compose") && strings.Contains(remoteCmd, " ps") {
		return ssh.Result{Stdout: f.status}, nil
	}
	return ssh.Result{}, nil
}

func (f *fakeRunner) ExecFile(ctx context.Context, cfg ssh.Config, localPath, script string) (ssh.Result, error) {
	if _, err := os.Stat(localPath); err != nil {
		return ssh.Result{}, err
	}
	f.uploads = append(f.uploads, localPath)
	return f.Exec(ctx, cfg, script)
}

func (b *blockingRunner) Exec(ctx context.Context, _ ssh.Config, remoteCmd string) (ssh.Result, error) {
	b.execCmds = append(b.execCmds, remoteCmd)
	<-ctx.Done()
	return ssh.Result{}, ctx.Err()
}

func (b *blockingRunner) ExecFile(ctx context.Context, cfg ssh.Config, localPath, script string) (ssh.Result, error) {
	if _, err := os.Stat(localPath); err != nil {
		return ssh.Result{}, err
	}
	return b.Exec(ctx, cfg, script)
}

func TestRenderBundleWithOverride(t *testing.T) {
	t.Parallel()

	tmpAgent := filepath.Join(t.TempDir(), "xraykeeper-agent")
	if err := os.WriteFile(tmpAgent, []byte("fake-agent"), 0o755); err != nil {
		t.Fatalf("write agent: %v", err)
	}
	tmpBot := filepath.Join(t.TempDir(), "xraykeeper-telegram-bot")
	if err := os.WriteFile(tmpBot, []byte("fake-bot"), 0o755); err != nil {
		t.Fatalf("write bot: %v", err)
	}
	tmpDocs := t.TempDir()
	tmpClientsPDF := filepath.Join(tmpDocs, "clients.pdf")
	tmpClientsRUPDF := filepath.Join(tmpDocs, "clients-ru.pdf")
	if err := os.WriteFile(tmpClientsPDF, []byte("english guide"), 0o644); err != nil {
		t.Fatalf("write english guide: %v", err)
	}
	if err := os.WriteFile(tmpClientsRUPDF, []byte("russian guide"), 0o644); err != nil {
		t.Fatalf("write russian guide: %v", err)
	}

	override := []byte(`{"inbounds":[{"tag":"vless-reality","port":8443}]}`)
	bundle, err := RenderBundle(Input{
		Server: model.Server{
			XrayVersion:       "26.3.27",
			Domain:            "example.com",
			RealityPrivateKey: "priv",
			RealityServerName: "www.microsoft.com",
			RealityTarget:     "www.microsoft.com:443",
			RealityShortIDs:   "abcd",
		},
		AgentBinaryPath:            tmpAgent,
		TelegramBotBinaryPath:      tmpBot,
		TelegramClientsPDFSource:   tmpClientsPDF,
		TelegramClientsRUPDFSource: tmpClientsRUPDF,
		RenderedOverride:           override,
		XrayImage:                  "ghcr.io/xtls/xray-core:26.3.27",
		AgentImage:                 "alpine:3.24.2",
	})
	if err != nil {
		t.Fatalf("render bundle: %v", err)
	}
	defer CleanupBundle(bundle)

	gotCfg, err := os.ReadFile(filepath.Join(bundle.Dir, "xray", "config.json"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(gotCfg) != string(override) {
		t.Fatalf("config override mismatch")
	}
	cfgInfo, err := os.Stat(filepath.Join(bundle.Dir, "xray", "config.json"))
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if got := cfgInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("config mode = %o, want 600", got)
	}
	gotEnv, err := os.ReadFile(filepath.Join(bundle.Dir, ".env"))
	if err != nil {
		t.Fatalf("read env: %v", err)
	}
	envInfo, err := os.Stat(filepath.Join(bundle.Dir, ".env"))
	if err != nil {
		t.Fatalf("stat env: %v", err)
	}
	if got := envInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf(".env mode = %o, want 600", got)
	}
	if !strings.Contains(string(gotEnv), "XRAY_IMAGE=ghcr.io/xtls/xray-core:26.3.27") {
		t.Fatalf("missing xray image in env: %q", string(gotEnv))
	}
	if !strings.Contains(string(gotEnv), "XRAYKEEPER_AGENT_LOG_LEVEL=info") {
		t.Fatalf("missing agent log level in env: %q", string(gotEnv))
	}
	if !strings.Contains(string(gotEnv), "XRAYKEEPER_AGENT_HOST_PORT=19000") {
		t.Fatalf("missing default agent host port in env: %q", string(gotEnv))
	}
	if !strings.Contains(string(gotEnv), "XRAYKEEPER_AGENT_CERT_FILE=/tmp/xraykeeper-agent-cert.pem") {
		t.Fatalf("missing agent cert file in env: %q", string(gotEnv))
	}
	if !strings.Contains(string(gotEnv), "XRAYKEEPER_CERT_FULLCHAIN_PATH=/dev/null") {
		t.Fatalf("missing cert host path in env: %q", string(gotEnv))
	}
	if !strings.Contains(string(gotEnv), "XRAYKEEPER_CONNECTION_DIAGNOSTICS=basic") ||
		!strings.Contains(string(gotEnv), "XRAYKEEPER_XRAY_ACCESS_LOG=/var/log/xraykeeper/xray-access.log") ||
		!strings.Contains(string(gotEnv), "XRAYKEEPER_XRAY_ACCESS_LOG_MAX_BYTES=31457280") {
		t.Fatalf("missing connection diagnostics env in %q", string(gotEnv))
	}
	gotCompose, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	if !strings.Contains(string(gotCompose), `command: ["run", "-config", "/etc/xray/config.json"]`) {
		t.Fatalf("expected xray service to use entrypoint-aware command, got:\n%s", string(gotCompose))
	}
	if strings.Contains(string(gotCompose), `command: ["xray", "run", "-config", "/etc/xray/config.json"]`) {
		t.Fatalf("unexpected duplicate xray command in compose")
	}
	if !strings.Contains(string(gotCompose), `- "127.0.0.1:${XRAYKEEPER_AGENT_HOST_PORT:-19000}:9090"`) {
		t.Fatalf("expected xraykeeper-agent host port mapping variable for host-local control plane access, got:\n%s", string(gotCompose))
	}
	if !strings.Contains(string(gotCompose), `- ./logs:/var/log/xraykeeper`) ||
		!strings.Contains(string(gotCompose), `--connection-diagnostics`) {
		t.Fatalf("expected diagnostics log mount and agent flags, got:\n%s", string(gotCompose))
	}
	if _, err := os.Stat(filepath.Join(bundle.Dir, "logs")); err != nil {
		t.Fatalf("expected logs dir in bundle: %v", err)
	}
	if !strings.Contains(string(gotEnv), "PROMETHEUS_IMAGE="+defaults.DefaultPrometheusImage) {
		t.Fatalf("missing prometheus image in env: %q", string(gotEnv))
	}
	for _, p := range []string{
		"docker-compose.monitoring.yml",
		"monitoring/prometheus/prometheus.yml",
		"monitoring/prometheus/rules/xraykeeper-alerts.yml",
		"monitoring/alertmanager/alertmanager.yml",
		"monitoring/telegram-bot",
		"monitoring/grafana/provisioning/alerting",
		"monitoring/grafana/provisioning/datasources/prometheus.yml",
		"monitoring/grafana/provisioning/dashboards/dashboards.yml",
		"monitoring/grafana/provisioning/plugins",
		"monitoring/grafana/dashboards/xraykeeper-host.json",
		"monitoring/grafana/dashboards/xraykeeper-containers.json",
		"monitoring/grafana/dashboards/xraykeeper-agent.json",
		"monitoring/grafana/dashboards/xraykeeper-users.json",
		"monitoring/grafana/dashboards/xraykeeper-proxy.json",
		"monitoring/secrets/telegram_bot_token",
		"monitoring/secrets/telegram_admin_token",
	} {
		if _, err := os.Stat(filepath.Join(bundle.Dir, p)); err != nil {
			t.Fatalf("expected monitoring asset %s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(bundle.Dir, "monitoring/telegram-bot/xraykeeper-telegram-bot")); err != nil {
		t.Fatalf("expected bundled telegram bot binary: %v", err)
	}
	for _, p := range []string{
		"monitoring/telegram-bot/assets/clients.pdf",
		"monitoring/telegram-bot/assets/clients-ru.pdf",
	} {
		if _, err := os.Stat(filepath.Join(bundle.Dir, p)); err != nil {
			t.Fatalf("expected bundled client guide %s: %v", p, err)
		}
	}
	alertCfg, err := os.ReadFile(filepath.Join(bundle.Dir, "monitoring/alertmanager/alertmanager.yml"))
	if err != nil {
		t.Fatalf("read alertmanager config: %v", err)
	}
	if !strings.Contains(string(alertCfg), "http://xraykeeper-telegram-bot:8080/alertmanager") {
		t.Fatalf("expected alertmanager webhook receiver, got:\n%s", string(alertCfg))
	}
	for _, want := range []string{
		"name: telegram-webhook",
		"send_resolved: true",
		"name: telegram-webhook-expiry",
	} {
		if !strings.Contains(string(alertCfg), want) {
			t.Fatalf("expected alertmanager config to contain %q, got:\n%s", want, string(alertCfg))
		}
	}
	if strings.Contains(string(alertCfg), "telegram-webhook-warning-no-resolved") {
		t.Fatalf("warning alerts should use the default receiver so resolved notifications are sent, got:\n%s", string(alertCfg))
	}
	gotPrometheus, err := os.ReadFile(filepath.Join(bundle.Dir, "monitoring", "prometheus", "prometheus.yml"))
	if err != nil {
		t.Fatalf("read prometheus config: %v", err)
	}
	for _, want := range []string{
		"scrape_interval: 60s",
		"evaluation_interval: 60s",
	} {
		if !strings.Contains(string(gotPrometheus), want) {
			t.Fatalf("expected prometheus config to contain %q, got:\n%s", want, string(gotPrometheus))
		}
	}
	gotRules, err := os.ReadFile(filepath.Join(bundle.Dir, "monitoring", "prometheus", "rules", "xraykeeper-alerts.yml"))
	if err != nil {
		t.Fatalf("read alert rules: %v", err)
	}
	for _, want := range []string{
		"XrayKeeperConntrackMetricsMissing",
		"XrayKeeperConntrackTableHigh",
		"XrayKeeperConntrackTableCritical",
		"expr: (1 - (node_memory_MemAvailable_bytes{job=\"node_exporter\"} / node_memory_MemTotal_bytes{job=\"node_exporter\"})) * 100 > 94",
		"for: 20m",
		"description: \"Memory usage is above 94% for 20 minutes.\"",
		"expr: (1 - (node_memory_MemAvailable_bytes{job=\"node_exporter\"} / node_memory_MemTotal_bytes{job=\"node_exporter\"})) * 100 > 97",
		"description: \"Memory usage is above 97% for 5 minutes.\"",
		"XrayKeeperHostMemoryImminentOOM",
		"expr: node_memory_MemAvailable_bytes{job=\"node_exporter\"} < 67108864",
		"description: \"MemAvailable is below 64 MiB for 2 minutes.\"",
		"expr: node_memory_MemAvailable_bytes{job=\"node_exporter\"} < 104857600",
		"description: \"MemAvailable is below 100 MiB for 20 minutes.\"",
		"expr: increase(xraykeeper_agent_collector_runs_total{result=\"error\"}[15m]) >= 5",
		"description: \"xraykeeper-agent collector reported at least 5 errors in the last 15 minutes.\"",
		"expr: increase(xraykeeper_agent_runtime_operations_total{result=\"error\"}[15m]) >= 2",
		"description: \"xraykeeper-agent runtime add/remove operations had at least 2 errors in the last 15 minutes.\"",
		"XrayKeeperContainerOOMKilled",
		"expr: increase(container_oom_events_total{job=\"cadvisor\",container_label_com_docker_compose_service=~\"xray|xraykeeper-agent|prometheus|alertmanager|grafana|node-exporter|cadvisor|xraykeeper-telegram-bot\"}[10m]) > 0",
		"description: \"An xraykeeper container reported at least one OOM event in the last 10 minutes.\"",
	} {
		if !strings.Contains(string(gotRules), want) {
			t.Fatalf("expected conntrack alert %q, got:\n%s", want, string(gotRules))
		}
	}
	monitoringCompose, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.monitoring.yml"))
	if err != nil {
		t.Fatalf("read monitoring compose: %v", err)
	}
	for _, want := range []string{
		"--data.retention=168h",
		"/run/udev:/run/udev:ro",
		"/dev/kmsg:/dev/kmsg:ro",
		"--storage.tsdb.retention.size=512MB",
		"--storage.tsdb.wal-compression",
		"--housekeeping_interval=60s",
		"--max_housekeeping_interval=5m",
		"--collector.textfile.directory=/var/lib/node-exporter/textfile",
		"/var/lib/xraykeeper-node-exporter-textfile:/var/lib/node-exporter/textfile:ro",
		"GF_ANALYTICS_REPORTING_ENABLED: \"false\"",
		"GF_ANALYTICS_CHECK_FOR_UPDATES: \"false\"",
		"GF_ANALYTICS_CHECK_FOR_PLUGIN_UPDATES: \"false\"",
		"GF_LOG_LEVEL: warn",
	} {
		if !strings.Contains(string(monitoringCompose), want) {
			t.Fatalf("expected monitoring compose to contain %q, got:\n%s", want, string(monitoringCompose))
		}
	}
}

func TestRenderBundleConnectionDiagnosticsModeControlsAccessLog(t *testing.T) {
	t.Parallel()

	base := Input{
		Server: model.Server{
			XrayVersion:       "26.3.27",
			Domain:            "example.com",
			RealityPrivateKey: "priv",
			RealityServerName: "www.microsoft.com",
			RealityTarget:     "www.microsoft.com:443",
			RealityShortIDs:   "abcd",
		},
		Users: []model.User{{
			Username: "alice",
			Email:    "alice@global",
			UUID:     "11111111-1111-1111-1111-111111111111",
			Enabled:  true,
		}},
	}
	onBundle, err := RenderBundle(base)
	if err != nil {
		t.Fatalf("render diagnostics on bundle: %v", err)
	}
	defer CleanupBundle(onBundle)
	if !strings.Contains(string(onBundle.ConfigRaw), `"access": "/var/log/xraykeeper/xray-access.log"`) {
		t.Fatalf("expected access log in default config:\n%s", string(onBundle.ConfigRaw))
	}
	base.ConnectionDiagnostics = "off"
	offBundle, err := RenderBundle(base)
	if err != nil {
		t.Fatalf("render diagnostics off bundle: %v", err)
	}
	defer CleanupBundle(offBundle)
	if strings.Contains(string(offBundle.ConfigRaw), `"access"`) {
		t.Fatalf("access log should be omitted when diagnostics are off:\n%s", string(offBundle.ConfigRaw))
	}
}

func TestRenderBundleIncludesTLSSelfSNIWebSidecar(t *testing.T) {
	t.Parallel()

	bundle, err := RenderBundle(Input{
		Server: model.Server{
			Name:            "vpn-a",
			XrayVersion:     "26.3.27",
			Domain:          "vpn-a.example.net",
			PrimaryProfile:  model.TransportProfileTLSSelfSNIWeb,
			EnabledProfiles: model.TransportProfileTLSSelfSNIWeb,
		},
		Users: []model.User{{
			Username: "alice",
			Email:    "alice@global",
			UUID:     "11111111-1111-1111-1111-111111111111",
			Enabled:  true,
		}},
	})
	if err != nil {
		t.Fatalf("render TLS self-SNI bundle: %v", err)
	}
	defer CleanupBundle(bundle)

	cfg := string(bundle.ConfigRaw)
	for _, want := range []string{
		`"tag": "vless-tcp-tls-selfsni-web"`,
		`"security": "tls"`,
		`"certificateFile": "/etc/xray/certs/fullchain.pem"`,
		`"keyFile": "/etc/xray/certs/privkey.pem"`,
		`"fallbacks"`,
		`"dest": "xraykeeper-web:8080"`,
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("expected TLS self-SNI config to contain %q, got:\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "realitySettings") {
		t.Fatalf("TLS self-SNI-only config should not render REALITY settings:\n%s", cfg)
	}

	composeRaw, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	compose := string(composeRaw)
	for _, want := range []string{
		"xraykeeper-web:",
		"image: ${XRAYKEEPER_WEB_IMAGE}",
		"depends_on:\n      - xraykeeper-web",
		"${XRAYKEEPER_TLS_SELFSNI_CERT_DIR:-/opt/xraykeeper/certs}:/etc/xray/certs:ro",
		"${XRAYKEEPER_CAMOUFLAGE_SITE_DIR:-/opt/xraykeeper/camouflage-site}:/usr/share/nginx/html:ro",
		"./web/nginx.conf:/etc/nginx/conf.d/default.conf:ro",
	} {
		if !strings.Contains(compose, want) {
			t.Fatalf("expected TLS self-SNI compose to contain %q, got:\n%s", want, compose)
		}
	}
	for _, forbidden := range []string{`"8443:8443/tcp"`, `"13179:13179/tcp"`} {
		if strings.Contains(compose, forbidden) {
			t.Fatalf("TLS self-SNI bundle should not expose unrelated profile port %s, got:\n%s", forbidden, compose)
		}
	}

	nginxRaw, err := os.ReadFile(filepath.Join(bundle.Dir, "web", "nginx.conf"))
	if err != nil {
		t.Fatalf("read camouflage nginx config: %v", err)
	}
	if !strings.Contains(string(nginxRaw), "listen 8080;") {
		t.Fatalf("camouflage nginx config should listen internally on 8080, got:\n%s", string(nginxRaw))
	}

	envRaw, err := os.ReadFile(filepath.Join(bundle.Dir, ".env"))
	if err != nil {
		t.Fatalf("read env: %v", err)
	}
	env := string(envRaw)
	for _, want := range []string{
		"XRAYKEEPER_WEB_IMAGE=" + defaults.DefaultWebImage,
		"XRAYKEEPER_TLS_SELFSNI_CERT_DIR=/opt/xraykeeper/certs",
		"XRAYKEEPER_CAMOUFLAGE_SITE_DIR=/opt/xraykeeper/camouflage-site",
	} {
		if !strings.Contains(env, want) {
			t.Fatalf("expected TLS self-SNI env to contain %q, got:\n%s", want, env)
		}
	}
}

func TestRenderBundleDefaultOmitsTLSSelfSNIWebSidecar(t *testing.T) {
	t.Parallel()

	bundle, err := RenderBundle(Input{
		Server: model.Server{
			Name:              "vpn-a",
			XrayVersion:       "26.3.27",
			Domain:            "vpn-a.example.net",
			RealityPrivateKey: "priv",
			RealityServerName: "www.microsoft.com",
			RealityTarget:     "www.microsoft.com:443",
			RealityShortIDs:   "abcd",
		},
	})
	if err != nil {
		t.Fatalf("render default bundle: %v", err)
	}
	defer CleanupBundle(bundle)

	composeRaw, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	compose := string(composeRaw)
	for _, forbidden := range []string{
		"xraykeeper-web:",
		"depends_on:\n      - xraykeeper-web",
		"${XRAYKEEPER_TLS_SELFSNI_CERT_DIR:-/opt/xraykeeper/certs}:/etc/xray/certs:ro",
		"${XRAYKEEPER_CAMOUFLAGE_SITE_DIR:-/opt/xraykeeper/camouflage-site}:/usr/share/nginx/html:ro",
	} {
		if strings.Contains(compose, forbidden) {
			t.Fatalf("default bundle should not render TLS self-SNI sidecar data %q, got:\n%s", forbidden, compose)
		}
	}
	if _, err := os.Stat(filepath.Join(bundle.Dir, "web", "nginx.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default bundle should not write camouflage nginx config, stat err=%v", err)
	}

}

func TestInjectXrayProfilePortsAddsOnlyEnabledExtraPorts(t *testing.T) {
	t.Parallel()

	base := []byte("ports:\n      - \"443:443/tcp\"\n      # XRAYKEEPER_XRAY_PROFILE_PORTS\n")
	got := string(injectXrayProfilePorts(base, []string{
		model.TransportProfileRealityTCPVision,
		model.TransportProfilePlainXHTTP,
		model.TransportProfileVLESSEncXHTTP,
	}))
	if !strings.Contains(got, `- "13179:13179/tcp"`) {
		t.Fatalf("expected plain xhttp port mapping, got:\n%s", got)
	}
	if !strings.Contains(got, `- "13180:13180/tcp"`) {
		t.Fatalf("expected VLESS Encryption XHTTP port mapping, got:\n%s", got)
	}
	if !strings.Contains(got, "# XRAYKEEPER_XRAY_PROFILE_PORTS") {
		t.Fatalf("profile port marker should stay in the rendered compose for future insertions, got:\n%s", got)
	}

	withoutVLESSEnc := string(injectXrayProfilePorts(base, []string{
		model.TransportProfileRealityTCPVision,
		model.TransportProfilePlainXHTTP,
	}))
	if strings.Contains(withoutVLESSEnc, "13180") {
		t.Fatalf("disabled VLESS Encryption profile must not expose port 13180, got:\n%s", withoutVLESSEnc)
	}
}

func TestRenderBundleAppliesMonitoringAndTelegramDefaults(t *testing.T) {
	t.Parallel()

	bundle, err := RenderBundle(Input{
		Server: model.Server{
			XrayVersion:       "26.3.27",
			Domain:            "example.com",
			RealityPrivateKey: "priv",
			RealityServerName: "www.microsoft.com",
			RealityTarget:     "www.microsoft.com:443",
			RealityShortIDs:   "abcd",
		},
	})
	if err != nil {
		t.Fatalf("render bundle: %v", err)
	}
	defer CleanupBundle(bundle)

	envRaw, err := os.ReadFile(filepath.Join(bundle.Dir, ".env"))
	if err != nil {
		t.Fatalf("read env: %v", err)
	}
	env := string(envRaw)
	for _, want := range []string{
		"PROMETHEUS_IMAGE=" + defaults.DefaultPrometheusImage,
		"ALERTMANAGER_IMAGE=" + defaults.DefaultAlertmanagerImage,
		"GRAFANA_IMAGE=" + defaults.DefaultGrafanaImage,
		"XRAYKEEPER_AGENT_HOST_PORT=19000",
		"XRAYKEEPER_TELEGRAM_BOT_IMAGE=" + defaults.DefaultTelegramBotImage,
		"XRAYKEEPER_TELEGRAM_BOT_HOST_PORT=19001",
		"XRAYKEEPER_TELEGRAM_CLIENTS_PDF_PATH=/opt/xraykeeper-telegram-bot/assets/clients.pdf",
		"XRAYKEEPER_TELEGRAM_CLIENTS_RU_PDF_PATH=/opt/xraykeeper-telegram-bot/assets/clients-ru.pdf",
	} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing expected default in .env: %q", want)
		}
	}

	secretInfo, err := os.Stat(filepath.Join(bundle.Dir, "monitoring/secrets/telegram_bot_token"))
	if err != nil {
		t.Fatalf("stat telegram_bot_token: %v", err)
	}
	if secretInfo.Mode().Perm() != 0o600 {
		t.Fatalf("telegram_bot_token mode: got %o want 600", secretInfo.Mode().Perm())
	}
	adminSecretInfo, err := os.Stat(filepath.Join(bundle.Dir, "monitoring/secrets/telegram_admin_token"))
	if err != nil {
		t.Fatalf("stat telegram_admin_token: %v", err)
	}
	if adminSecretInfo.Mode().Perm() != 0o600 {
		t.Fatalf("telegram_admin_token mode: got %o want 600", adminSecretInfo.Mode().Perm())
	}
}

func TestRenderBundleProxyIncludesHAProxyAndGeodata(t *testing.T) {
	t.Parallel()

	geositePath := filepath.Join(t.TempDir(), "geosite.dat")
	if err := os.WriteFile(geositePath, []byte("geosite"), 0o644); err != nil {
		t.Fatalf("write geosite: %v", err)
	}
	geoipPath := filepath.Join(t.TempDir(), "geoip.dat")
	if err := os.WriteFile(geoipPath, []byte("geoip"), 0o644); err != nil {
		t.Fatalf("write geoip: %v", err)
	}

	bundle, err := RenderBundle(Input{
		Server: model.Server{
			Role:              model.ServerRoleProxy,
			XrayVersion:       "26.3.27",
			Domain:            "proxy.example.com",
			RealityPrivateKey: "priv",
			RealityPublicKey:  "proxy-pub",
			RealityServerName: "www.microsoft.com",
			RealityTarget:     "www.microsoft.com:443",
			RealityShortIDs:   "abcd1234",
		},
		BackendServers: []model.Server{
			{Host: "198.51.100.10"},
			{Host: "203.0.113.20"},
		},
		ProxyRelay: &xraycfg.ProxyRelay{
			Address:     "haproxy",
			Port:        15443,
			ServiceUUID: "22222222-2222-2222-2222-222222222222",
			ServerName:  "backend.example.com",
			PublicKey:   "backend-pub",
			ShortID:     "deadbeef",
		},
		ProxyGeoSitePath: geositePath,
		ProxyGeoIPPath:   geoipPath,
	})
	if err != nil {
		t.Fatalf("render proxy bundle: %v", err)
	}
	defer CleanupBundle(bundle)

	gotCompose, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	compose := string(gotCompose)
	for _, want := range []string{
		"haproxy:",
		"./haproxy/haproxy.cfg:/usr/local/etc/haproxy/haproxy.cfg:ro",
		"./geodata/geosite.dat:/usr/local/share/xray/geosite.dat:ro",
		"./geodata/geoip.dat:/usr/local/share/xray/geoip.dat:ro",
	} {
		if !strings.Contains(compose, want) {
			t.Fatalf("expected proxy compose to contain %q, got:\n%s", want, compose)
		}
	}

	gotEnv, err := os.ReadFile(filepath.Join(bundle.Dir, ".env"))
	if err != nil {
		t.Fatalf("read env: %v", err)
	}
	if !strings.Contains(string(gotEnv), "HAPROXY_IMAGE="+defaults.DefaultHAProxyImage) {
		t.Fatalf("expected haproxy image in env, got:\n%s", string(gotEnv))
	}
	if !strings.Contains(string(gotEnv), "XRAYKEEPER_TELEGRAM_HAPROXY_URL=http://haproxy:8404/metrics") {
		t.Fatalf("expected telegram haproxy url in env, got:\n%s", string(gotEnv))
	}

	gotHAProxy, err := os.ReadFile(filepath.Join(bundle.Dir, "haproxy", "haproxy.cfg"))
	if err != nil {
		t.Fatalf("read haproxy config: %v", err)
	}
	haproxyCfg := string(gotHAProxy)
	for _, want := range []string{"bind 0.0.0.0:15443", "198.51.100.10:443", "203.0.113.20:443", "prometheus-exporter", "option redispatch 1", "timeout connect 2s"} {
		if !strings.Contains(haproxyCfg, want) {
			t.Fatalf("expected haproxy config to contain %q, got:\n%s", want, haproxyCfg)
		}
	}

	gotProm, err := os.ReadFile(filepath.Join(bundle.Dir, "monitoring", "prometheus", "prometheus.yml"))
	if err != nil {
		t.Fatalf("read proxy prometheus config: %v", err)
	}
	if !strings.Contains(string(gotProm), "job_name: haproxy") || !strings.Contains(string(gotProm), "haproxy:8404") {
		t.Fatalf("expected proxy prometheus scrape config for haproxy, got:\n%s", string(gotProm))
	}
	for _, want := range []string{
		"scrape_interval: 60s",
		"evaluation_interval: 60s",
	} {
		if !strings.Contains(string(gotProm), want) {
			t.Fatalf("expected proxy prometheus config to contain %q, got:\n%s", want, string(gotProm))
		}
	}

	gotRules, err := os.ReadFile(filepath.Join(bundle.Dir, "monitoring", "prometheus", "rules", "xraykeeper-alerts.yml"))
	if err != nil {
		t.Fatalf("read proxy alert rules: %v", err)
	}
	for _, want := range []string{
		"XrayKeeperHAProxyMetricsDown",
		"XrayKeeperForeignBackendPoolDown",
		"XrayKeeperHAProxyContainerMissing",
		"expr: (1 - (node_memory_MemAvailable_bytes{job=\"node_exporter\"} / node_memory_MemTotal_bytes{job=\"node_exporter\"})) * 100 > 94",
		"for: 20m",
		"description: \"Memory usage is above 94% for 20 minutes.\"",
		"expr: (1 - (node_memory_MemAvailable_bytes{job=\"node_exporter\"} / node_memory_MemTotal_bytes{job=\"node_exporter\"})) * 100 > 97",
		"description: \"Memory usage is above 97% for 5 minutes.\"",
		"XrayKeeperHostMemoryImminentOOM",
		"expr: node_memory_MemAvailable_bytes{job=\"node_exporter\"} < 67108864",
		"description: \"MemAvailable is below 64 MiB for 2 minutes.\"",
		"expr: node_memory_MemAvailable_bytes{job=\"node_exporter\"} < 104857600",
		"description: \"MemAvailable is below 100 MiB for 20 minutes.\"",
		"expr: increase(xraykeeper_agent_collector_runs_total{result=\"error\"}[15m]) >= 5",
		"description: \"xraykeeper-agent collector reported at least 5 errors in the last 15 minutes.\"",
		"expr: increase(xraykeeper_agent_runtime_operations_total{result=\"error\"}[15m]) >= 2",
		"description: \"xraykeeper-agent runtime add/remove operations had at least 2 errors in the last 15 minutes.\"",
		"XrayKeeperContainerOOMKilled",
		"expr: increase(container_oom_events_total{job=\"cadvisor\",container_label_com_docker_compose_service=~\"xray|haproxy|xraykeeper-agent|prometheus|alertmanager|grafana|node-exporter|cadvisor|xraykeeper-telegram-bot\"}[10m]) > 0",
		"description: \"An xraykeeper container reported at least one OOM event in the last 10 minutes.\"",
	} {
		if !strings.Contains(string(gotRules), want) {
			t.Fatalf("expected proxy alert rule %q, got:\n%s", want, string(gotRules))
		}
	}
	if _, err := os.Stat(filepath.Join(bundle.Dir, "monitoring", "grafana", "dashboards", "xraykeeper-proxy.json")); err != nil {
		t.Fatalf("expected proxy dashboard asset in proxy bundle: %v", err)
	}

	for path, want := range map[string]string{
		filepath.Join(bundle.Dir, "geodata", "geosite.dat"): "geosite",
		filepath.Join(bundle.Dir, "geodata", "geoip.dat"):   "geoip",
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read copied geodata %s: %v", path, err)
		}
		if string(raw) != want {
			t.Fatalf("unexpected copied geodata content for %s: %q", path, string(raw))
		}
	}
}

func TestRenderBundleSecurityProfileOffDisablesMinimalRules(t *testing.T) {
	t.Parallel()

	bundle, err := RenderBundle(Input{
		Server: model.Server{
			XrayVersion:       "26.3.27",
			Domain:            "example.com",
			RealityPrivateKey: "priv",
			RealityServerName: "www.microsoft.com",
			RealityTarget:     "www.microsoft.com:443",
			RealityShortIDs:   "abcd",
		},
		SecurityProfile: "off",
	})
	if err != nil {
		t.Fatalf("render bundle: %v", err)
	}
	defer CleanupBundle(bundle)

	cfgRaw, err := os.ReadFile(filepath.Join(bundle.Dir, "xray", "config.json"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	cfg := string(cfgRaw)
	if strings.Contains(cfg, "category-public-tracker") {
		t.Fatalf("security profile off should not include tracker block rule")
	}
	if strings.Contains(cfg, "\"dns\"") {
		t.Fatalf("security profile off should not include dns section")
	}
}

func TestRenderBundleSecurityProfileMinimalUsesThreatDNS(t *testing.T) {
	t.Parallel()

	bundle, err := RenderBundle(Input{
		Server: model.Server{
			XrayVersion:       "26.3.27",
			Domain:            "example.com",
			RealityPrivateKey: "priv",
			RealityServerName: "www.microsoft.com",
			RealityTarget:     "www.microsoft.com:443",
			RealityShortIDs:   "abcd",
		},
		SecurityProfile:  "minimal",
		ThreatDNSServers: []string{"1.1.1.2", "9.9.9.9"},
	})
	if err != nil {
		t.Fatalf("render bundle: %v", err)
	}
	defer CleanupBundle(bundle)

	cfgRaw, err := os.ReadFile(filepath.Join(bundle.Dir, "xray", "config.json"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	cfg := string(cfgRaw)
	if !strings.Contains(cfg, "\"servers\": [\n      \"1.1.1.2\",\n      \"9.9.9.9\"\n    ]") {
		t.Fatalf("expected custom threat DNS servers in config, got:\n%s", cfg)
	}
	if !strings.Contains(cfg, "category-public-tracker") || !strings.Contains(cfg, "\"bittorrent\"") {
		t.Fatalf("security profile minimal should include BT/tracker block rules")
	}
}

func TestBootstrapRemoteExecutesExpectedCommand(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{}
	if err := BootstrapRemote(context.Background(), r, ssh.Config{}); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if len(r.execCmds) != 1 {
		t.Fatalf("expected exactly one command, got %d", len(r.execCmds))
	}
	cmd := r.execCmds[0]
	for _, want := range []string{"get.docker.com", "docker-compose-plugin", "/opt/xraykeeper"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("expected bootstrap command to contain %q, got %q", want, cmd)
		}
	}
}

func TestDeployRemoteCommandSequence(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{}
	if err := DeployRemote(context.Background(), r, ssh.Config{}); err != nil {
		t.Fatalf("deploy remote: %v", err)
	}
	if len(r.execCmds) != 8 {
		t.Fatalf("expected 8 commands, got %d", len(r.execCmds))
	}
	if !strings.Contains(r.execCmds[0], "/opt/xraykeeper-backups/xraykeeper-") {
		t.Fatalf("first command should backup stack, got %q", r.execCmds[0])
	}
	if !strings.Contains(r.execCmds[0], "timeout 30 sh -c") {
		t.Fatalf("first command should use bounded remote timeout, got %q", r.execCmds[0])
	}
	if !strings.Contains(r.execCmds[0], "find /opt/xraykeeper-backups -mindepth 1 -maxdepth 1") || !strings.Contains(r.execCmds[0], "xraykeeper-*") {
		t.Fatalf("first command should prune old pre-deploy snapshots, got %q", r.execCmds[0])
	}
	if !strings.Contains(r.execCmds[0], "NR>7") {
		t.Fatalf("first command should keep only latest snapshots, got %q", r.execCmds[0])
	}
	if !strings.Contains(r.execCmds[1], "/opt/xraykeeper/.incoming") {
		t.Fatalf("second command should validate staged bundle, got %q", r.execCmds[1])
	}
	if !strings.Contains(r.execCmds[2], "missing TLS self-SNI certificate files") ||
		!strings.Contains(r.execCmds[2], "xraykeeper_camouflage_enabled=true") {
		t.Fatalf("third command should preflight TLS self-SNI certificate files with a clear hint, got %q", r.execCmds[2])
	}
	if pull := r.execCmds[3]; !strings.Contains(pull, "cd /opt/xraykeeper/.incoming") || !strings.Contains(pull, "config --images") ||
		!strings.Contains(pull, "docker image inspect") || !strings.Contains(pull, "docker pull") {
		t.Fatalf("fourth command should download missing images before anything changes, got %q", pull)
	}
	if !strings.Contains(r.execCmds[5], "rm -f /opt/xraykeeper/agent/xraykeeper-agent") {
		t.Fatalf("sixth command should unlink agent binary before copy, got %q", r.execCmds[5])
	}
	if !strings.Contains(r.execCmds[5], "rm -f /opt/xraykeeper/agent/xraykeeper-agent /opt/xraykeeper/monitoring/telegram-bot/xraykeeper-telegram-bot") {
		t.Fatalf("sixth command should unlink agent+telegram bot binaries before copy, got %q", r.execCmds[5])
	}
	if !strings.Contains(r.execCmds[5], "sudo cp -a /opt/xraykeeper/.incoming/. /opt/xraykeeper/") {
		t.Fatalf("sixth command should apply validated staged bundle under sudo (to read root-owned config.json), got %q", r.execCmds[5])
	}
	if !strings.Contains(r.execCmds[5], "chmod 600 /opt/xraykeeper/.env") {
		t.Fatalf("sixth command should lock down .env after copy, got %q", r.execCmds[5])
	}
	if strings.Contains(r.execCmds[5], "chown root:root /opt/xraykeeper/.env") {
		t.Fatalf("sixth command must not force .env to root ownership (breaks non-root deployers), got %q", r.execCmds[5])
	}
	if !strings.Contains(r.execCmds[5], "sudo chown 0:65532 /opt/xraykeeper/xray/config.json") || !strings.Contains(r.execCmds[5], "sudo chmod 640 /opt/xraykeeper/xray/config.json") {
		t.Fatalf("sixth command should lock down xray config to the xray runtime group, got %q", r.execCmds[5])
	}
	if !strings.Contains(r.execCmds[5], "sudo chown 65532:65532 /opt/xraykeeper/logs") || !strings.Contains(r.execCmds[5], "sudo chmod 770 /opt/xraykeeper/logs") {
		t.Fatalf("sixth command should make access log directory writable by xray runtime, got %q", r.execCmds[5])
	}
	if !strings.Contains(r.execCmds[6], "docker compose --env-file .env -f docker-compose.yml") || !strings.Contains(r.execCmds[6], "up -d --force-recreate --remove-orphans") {
		t.Fatalf("expected compose up command, got %q", r.execCmds[6])
	}
	if !strings.Contains(r.execCmds[6], "timeout 300 sh -c") {
		t.Fatalf("expected compose up command to use bounded remote timeout, got %q", r.execCmds[6])
	}
	if !strings.Contains(r.execCmds[6], "docker ps -a --format") || !strings.Contains(r.execCmds[6], "docker-compose.monitoring.yml") || !strings.Contains(r.execCmds[6], "--profile monitoring") {
		t.Fatalf("expected compose up command to preserve active monitoring stack, got %q", r.execCmds[6])
	}
	if !strings.Contains(r.execCmds[6], "--scale xraykeeper-telegram-bot=0") {
		t.Fatalf("expected compose up command to guard empty telegram token when monitoring is active, got %q", r.execCmds[6])
	}
	if !strings.Contains(r.execCmds[6], "--remove-orphans") {
		t.Fatalf("expected remove-orphans in deploy command, got %q", r.execCmds[6])
	}
	if !strings.Contains(r.execCmds[6], "--force-recreate") {
		t.Fatalf("expected force-recreate in deploy command, got %q", r.execCmds[6])
	}
	if !strings.Contains(r.execCmds[7], "docker compose ps") {
		t.Fatalf("expected final status command, got %q", r.execCmds[7])
	}
	if !strings.Contains(r.execCmds[4], "$XRAY_IMAGE run -test -config /etc/xray/config.json") {
		t.Fatalf("fourth command should validate xray config with image entrypoint-aware syntax, got %q", r.execCmds[4])
	}
	if !strings.Contains(r.execCmds[4], "-v /opt/xraykeeper/.incoming/logs:/var/log/xraykeeper") ||
		!strings.Contains(r.execCmds[4], "sudo chown 65532:65532 /opt/xraykeeper/.incoming/logs") {
		t.Fatalf("fourth command should mount a writable access log directory for xray validation, got %q", r.execCmds[4])
	}
	for _, want := range []string{
		"XRAYKEEPER_TLS_SELFSNI_CERT_DIR",
		":/etc/xray/certs:ro",
	} {
		if !strings.Contains(r.execCmds[4], want) {
			t.Fatalf("fourth command should mount TLS self-SNI cert dir when present; missing %q in %q", want, r.execCmds[4])
		}
	}
	if strings.Contains(r.execCmds[4], "$XRAY_IMAGE xray run -test") {
		t.Fatalf("xray test command should not include duplicate leading 'xray': %q", r.execCmds[4])
	}
}

func TestBuildDeployBackupCommandIncludesRetentionPrune(t *testing.T) {
	t.Parallel()

	cmd := buildDeployBackupCommand("20260412T010203")
	for _, want := range []string{
		"sudo cp -a /opt/xraykeeper /opt/xraykeeper-backups/xraykeeper-20260412T010203",
		"find /opt/xraykeeper-backups -mindepth 1 -maxdepth 1 -type d -name 'xraykeeper-*'",
		"NR>7",
		"xargs -r sudo rm -rf",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("backup command missing %q: %q", want, cmd)
		}
	}
}

func TestDeployRemoteReturnsXrayVersionHintForMissingImageTag(t *testing.T) {
	t.Parallel()

	r := &failingRunner{
		failOn: "run -test -config /etc/xray/config.json",
		err:    errors.New("manifest for ghcr.io/xtls/xray-core:v26.3.27 not found"),
	}
	err := DeployRemote(context.Background(), r, ssh.Config{Host: "example-host"})
	if err == nil {
		t.Fatalf("expected deploy error")
	}
	if !strings.Contains(err.Error(), "without 'v' prefix") {
		t.Fatalf("expected xray version hint, got %v", err)
	}
}

func TestDeployRemoteReturnsTLSSelfSNIPreflightHint(t *testing.T) {
	t.Parallel()

	r := &failingRunner{
		failOn: "missing TLS self-SNI certificate files",
		err:    errors.New("missing TLS self-SNI certificate files in /opt/xraykeeper/certs; run the Ansible security playbook with xraykeeper_camouflage_enabled=true before deploying vless-tcp-tls-selfsni-web"),
	}
	err := DeployRemote(context.Background(), r, ssh.Config{Host: "example-host"})
	if err == nil {
		t.Fatalf("expected deploy error")
	}
	for _, want := range []string{
		"validate TLS self-SNI prerequisites",
		"xraykeeper_camouflage_enabled=true",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected TLS self-SNI preflight hint %q, got %v", want, err)
		}
	}
}

func TestDeployRemoteOmitsVersionHintForGenericXrayValidationError(t *testing.T) {
	t.Parallel()

	r := &failingRunner{
		failOn: "run -test -config /etc/xray/config.json",
		err:    errors.New("docker run failed with exit code 125"),
	}
	err := DeployRemote(context.Background(), r, ssh.Config{Host: "example-host"})
	if err == nil {
		t.Fatalf("expected deploy error")
	}
	if !strings.Contains(err.Error(), "validate xray config in container") {
		t.Fatalf("expected validation context, got %v", err)
	}
	if strings.Contains(err.Error(), "without 'v' prefix") {
		t.Fatalf("did not expect xray-version hint for generic error, got %v", err)
	}
}

func TestUploadBundleCopiesAndExtracts(t *testing.T) {
	t.Parallel()

	bundleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(bundleDir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write fixture file: %v", err)
	}
	r := &fakeRunner{}
	if err := UploadBundle(context.Background(), r, ssh.Config{}, bundleDir); err != nil {
		t.Fatalf("upload bundle: %v", err)
	}
	if len(r.uploads) != 1 {
		t.Fatalf("expected one upload, got %d", len(r.uploads))
	}
	if len(r.execCmds) != 1 || !strings.Contains(r.execCmds[0], "tar --no-same-owner -xzf") {
		t.Fatalf("expected extract command, got %#v", r.execCmds)
	}
	if !strings.Contains(r.execCmds[0], "sudo rm -rf /opt/xraykeeper/.incoming") ||
		!strings.Contains(r.execCmds[0], "sudo install -d -m 755 -o \"$USER\" -g \"$(id -gn)\" /opt/xraykeeper/.incoming") {
		t.Fatalf("extract command should recreate staged dir with sudo before extracting, got %#v", r.execCmds)
	}
	if !strings.Contains(r.execCmds[0], "timeout 30 sh -c") {
		t.Fatalf("expected extract command to use bounded remote timeout, got %#v", r.execCmds)
	}
	if !strings.Contains(r.execCmds[0], "chmod 600 /opt/xraykeeper/.incoming/.env") {
		t.Fatalf("extract command should lock down staged .env before validation, got %#v", r.execCmds)
	}
	if strings.Contains(r.execCmds[0], "chown root:root /opt/xraykeeper/.incoming/.env") {
		t.Fatalf("extract command must not force staged .env to root ownership (breaks non-root deployers), got %#v", r.execCmds)
	}
	if !strings.Contains(r.execCmds[0], "sudo chown 0:65532 /opt/xraykeeper/.incoming/xray/config.json") || !strings.Contains(r.execCmds[0], "sudo chmod 640 /opt/xraykeeper/.incoming/xray/config.json") {
		t.Fatalf("extract command should lock down staged xray config to the xray runtime group before validation, got %#v", r.execCmds)
	}
	if !strings.Contains(r.execCmds[0], "sudo chown 65532:65532 /opt/xraykeeper/.incoming/logs") || !strings.Contains(r.execCmds[0], "sudo chmod 770 /opt/xraykeeper/.incoming/logs") {
		t.Fatalf("extract command should prepare staged logs dir for xray access logging, got %#v", r.execCmds)
	}
}

func TestDeployRemoteReturnsTimeoutContextWhenRemoteStepHangs(t *testing.T) {
	prev := deployBackupTimeout
	deployBackupTimeout = 10 * time.Millisecond
	t.Cleanup(func() { deployBackupTimeout = prev })

	r := &blockingRunner{}
	err := DeployRemote(context.Background(), r, ssh.Config{Host: "example-host"})
	if err == nil {
		t.Fatalf("expected deploy timeout error")
	}
	if !strings.Contains(err.Error(), "create pre-deploy backup") {
		t.Fatalf("expected backup timeout context, got %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}

func TestUploadBundleReturnsTimeoutContextWhenCopyHangs(t *testing.T) {
	prevCopy, prevExtract := uploadCopyTimeout, uploadExtractTimeout
	uploadCopyTimeout, uploadExtractTimeout = 5*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { uploadCopyTimeout, uploadExtractTimeout = prevCopy, prevExtract })

	bundleDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(bundleDir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write fixture file: %v", err)
	}
	r := &blockingRunner{}
	err := UploadBundle(context.Background(), r, ssh.Config{Host: "example-host"}, bundleDir)
	if err == nil {
		t.Fatalf("expected upload timeout error")
	}
	if !strings.Contains(err.Error(), "upload and extract bundle") {
		t.Fatalf("expected upload timeout context, got %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}

func TestRestartAndStatusCommands(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{status: "ok"}
	if err := RestartRemote(context.Background(), r, ssh.Config{}); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if !strings.Contains(r.execCmds[0], "restart xray xraykeeper-agent") {
		t.Fatalf("unexpected restart command: %q", r.execCmds[0])
	}
	out, err := RemoteStatus(context.Background(), r, ssh.Config{})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if out != "ok" {
		t.Fatalf("unexpected status output: %q", out)
	}
}

func TestMonitoringCommands(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{status: "monitoring-ok"}
	if err := MonitoringUpRemote(context.Background(), r, ssh.Config{}); err != nil {
		t.Fatalf("monitoring up: %v", err)
	}
	if !strings.Contains(r.execCmds[0], "-f docker-compose.monitoring.yml --profile monitoring up -d") {
		t.Fatalf("unexpected monitoring up command: %q", r.execCmds[0])
	}
	if !strings.Contains(r.execCmds[0], "--scale xraykeeper-telegram-bot=0") {
		t.Fatalf("monitoring up command should include empty-token bot scale-down guard: %q", r.execCmds[0])
	}
	if err := MonitoringDownRemote(context.Background(), r, ssh.Config{}); err != nil {
		t.Fatalf("monitoring down: %v", err)
	}
	if !strings.Contains(r.execCmds[1], "--profile monitoring stop prometheus alertmanager grafana node-exporter cadvisor xraykeeper-telegram-bot") ||
		!strings.Contains(r.execCmds[1], "--profile monitoring rm -f prometheus") {
		t.Fatalf("monitoring down must activate the monitoring profile: %q", r.execCmds[1])
	}
	out, err := MonitoringStatusRemote(context.Background(), r, ssh.Config{})
	if err != nil {
		t.Fatalf("monitoring status: %v", err)
	}
	if out != "monitoring-ok" {
		t.Fatalf("unexpected monitoring status output: %q", out)
	}
	// Every monitoring service is profile-gated; without the profile some Compose
	// versions answer "no such service".
	if !strings.Contains(r.execCmds[2], "-f docker-compose.monitoring.yml --profile monitoring ps prometheus alertmanager grafana node-exporter cadvisor xraykeeper-telegram-bot") {
		t.Fatalf("monitoring status must activate the monitoring profile: %q", r.execCmds[2])
	}
}

func TestCleanupRemoteDefaultSequence(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{}
	err := CleanupRemote(context.Background(), r, ssh.Config{}, CleanupOptions{
		IncludeMonitoring: true,
		RemoveVolumes:     true,
		RemoveBackups:     false,
	})
	if err != nil {
		t.Fatalf("cleanup remote: %v", err)
	}
	if len(r.execCmds) != 4 {
		t.Fatalf("expected 4 cleanup commands, got %d", len(r.execCmds))
	}
	if !strings.Contains(r.execCmds[0], "docker-compose.monitoring.yml") || !strings.Contains(r.execCmds[0], "--profile monitoring down --remove-orphans") {
		t.Fatalf("unexpected monitoring cleanup command: %q", r.execCmds[0])
	}
	if !strings.Contains(r.execCmds[1], "docker compose --env-file .env -f docker-compose.yml down --remove-orphans") {
		t.Fatalf("unexpected runtime down command: %q", r.execCmds[1])
	}
	if !strings.Contains(r.execCmds[2], "rm -rf /opt/xraykeeper") {
		t.Fatalf("unexpected runtime dir cleanup command: %q", r.execCmds[2])
	}
	if !strings.Contains(r.execCmds[3], "docker volume ls -q --filter label=com.docker.compose.project=xraykeeper") {
		t.Fatalf("unexpected volume cleanup command: %q", r.execCmds[3])
	}
}

func TestCleanupRemoteOptions(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{}
	err := CleanupRemote(context.Background(), r, ssh.Config{}, CleanupOptions{
		IncludeMonitoring: false,
		RemoveVolumes:     false,
		RemoveBackups:     true,
	})
	if err != nil {
		t.Fatalf("cleanup remote: %v", err)
	}
	if len(r.execCmds) != 3 {
		t.Fatalf("expected 3 cleanup commands, got %d", len(r.execCmds))
	}
	if strings.Contains(r.execCmds[0], "monitoring") {
		t.Fatalf("monitoring cleanup should be skipped when disabled: %q", r.execCmds[0])
	}
	if strings.Contains(strings.Join(r.execCmds, "\n"), "label=com.docker.compose.project=xraykeeper") {
		t.Fatalf("volume cleanup should be skipped when disabled: %#v", r.execCmds)
	}
	if !strings.Contains(r.execCmds[2], "rm -rf /opt/xraykeeper-backups") {
		t.Fatalf("expected remote backup cleanup command, got %q", r.execCmds[2])
	}
}

func TestCleanupRemoteRemovesTheSudoHelperOfRoot(t *testing.T) {
	t.Parallel()

	r := &fakeRunner{}
	if err := CleanupRemote(context.Background(), r, ssh.Config{User: "root"}, CleanupOptions{}); err != nil {
		t.Fatal(err)
	}
	// Anything that still needs sudo would write the helper again, so this must be the end.
	if last := r.execCmds[len(r.execCmds)-1]; last != "rm -rf /usr/local/lib/xraykeeper" {
		t.Fatalf("last cleanup command: %q", last)
	}
}
