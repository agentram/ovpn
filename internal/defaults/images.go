package defaults

import "strings"

const (
	DefaultXrayVersion       = "26.12.22"
	DefaultXrayImageRepo     = "ghcr.io/xtls/xray-core"
	DefaultAgentImage        = "alpine:3.25.1"
	DefaultTelegramBotImage  = "alpine:3.25.1"
	DefaultWebImage          = "nginx:1.30.9-alpine"
	DefaultHAProxyImage      = "haproxy:3.2.29-alpine3.25"
	DefaultPrometheusImage   = "prom/prometheus:v3.17.0"
	DefaultAlertmanagerImage = "prom/alertmanager:v0.35.1"
	DefaultGrafanaImage      = "grafana/grafana:12.4.18"
	DefaultNodeExporterImage = "prom/node-exporter:v1.13.1"
	DefaultCAdvisorImage     = "ghcr.io/google/cadvisor:0.61.1"
)

func DefaultXrayImage(version string) string {
	version = strings.TrimSpace(version)
	if version == "" {
		version = DefaultXrayVersion
	}
	return DefaultXrayImageRepo + ":" + version
}
