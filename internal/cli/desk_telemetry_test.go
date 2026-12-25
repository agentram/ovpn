package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/app/dto"
	"xraykeeper/internal/model"
)

func TestTelemetryKeepsMissingUsageUnknownAndNeverProjectsPrivateIdentities(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	collected := ""
	available := true
	a.remoteHTTPHook = func(_ model.Server, _ string, url string, _ any) ([]byte, error) {
		if !available {
			return nil, fmt.Errorf("unavailable")
		}
		switch {
		case strings.Contains(url, "/health"):
			return []byte(fmt.Sprintf(`{"xray_api_reachable":true,"last_collect_at":%q}`, collected)), nil
		case strings.Contains(url, "/users/status"):
			return []byte(`{"time":"2026-01-01T12:00:00Z","users":[{"username":"alice","uuid":"11111111-1111-1111-1111-111111111111","email":"alice@example.com","traffic_known":true,"quota_policy_known":true,"quota_enabled":true,"window_30d_quota_byte":100,"window_30d_usage_byte":23}]}`), nil
		case strings.Contains(url, "/users/online"):
			return []byte(`{"supported":false,"sampled_at":"2026-01-01T12:00:00Z","online":[]}`), nil
		}
		return nil, fmt.Errorf("unexpected route")
	}
	d := deskControl{dataDir: filepath.Join(a.dataDir, "data"), template: a}
	rows, err := d.Telemetry(context.Background(), false)
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	user := rows[0].Users[0]
	if user.UsedBytes != nil || user.RemainingBytes != nil || user.Connected != nil || user.PresenceCode != "AGENT_UPDATE_REQUIRED" {
		t.Fatal("missing data became zero or an old agent became offline")
	}
	collected = time.Now().UTC().Format(time.RFC3339)
	rows, err = d.Telemetry(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	user = rows[0].Users[0]
	if user.UsedBytes == nil || *user.UsedBytes != 23 || user.RemainingBytes == nil || *user.RemainingBytes != 77 {
		t.Fatal("incorrect per-server quota")
	}
	wire, _ := json.Marshal(rows)
	if strings.Contains(string(wire), "11111111-") || strings.Contains(string(wire), "alice@example.com") {
		t.Fatal("private runtime identity crossed into the UI")
	}
	available = false
	rows, err = d.Telemetry(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Users[0].UsedBytes != nil || rows[0].Users[0].Connected != nil {
		t.Fatal("unavailable agent retained authoritative readings")
	}
}

// Each SSH connection can take seconds, so one refresh of a server must use only one.
func TestTelemetryReadsTheAgentOverOneSSHConnection(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	healthStatus := http.StatusOK
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(healthStatus)
			fmt.Fprintln(w, `{"xray_api_reachable":true,"last_collect_at":"2026-01-01T12:00:00Z"}`)
		case "/users/status":
			fmt.Fprintln(w, `{"time":"2026-01-01T12:00:00Z","users":[{"username":"alice","traffic_known":true,"window_30d_usage_byte":23}]}`)
		case "/users/online":
			fmt.Fprintln(w, `{"supported":true,"sampled_at":"2026-01-01T12:00:00Z","online":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer agent.Close()
	address, err := url.Parse(agent.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XRAYKEEPER_AGENT_HOST_PORT", address.Port())

	// The fake ssh records the connection and runs the remote command locally.
	bin := t.TempDir()
	connections := filepath.Join(bin, "connections")
	for name, script := range map[string]string{
		"ssh":  "#!/bin/sh\necho >> '" + connections + "'\nfor command; do :; done\nexec sh -c \"$command\"\n",
		"sudo": "#!/bin/sh\nexit 1\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	d := deskControl{dataDir: filepath.Join(a.dataDir, "data"), template: a}
	refresh := func(presenceOnly bool) (state string, usage *int64, connected *bool) {
		t.Helper()
		if err := os.RemoveAll(connections); err != nil {
			t.Fatal(err)
		}
		rows, err := d.Telemetry(context.Background(), presenceOnly)
		if err != nil || len(rows) != 1 {
			t.Fatalf("telemetry = %+v, %v", rows, err)
		}
		if raw, err := os.ReadFile(connections); err != nil || len(raw) != 1 {
			t.Fatalf("SSH connections = %d, %v; want 1", len(raw), err)
		}
		return rows[0].State, rows[0].Users[0].UsedBytes, rows[0].Users[0].Connected
	}
	if state, usage, connected := refresh(false); state != "online" || usage == nil || *usage != 23 || connected == nil {
		t.Fatalf("full refresh = %q, %v, %v", state, usage, connected)
	}
	if _, _, connected := refresh(true); connected == nil {
		t.Fatal("presence refresh lost the online state")
	}
	// A failing endpoint must not hide the others.
	healthStatus = http.StatusInternalServerError
	if state, _, connected := refresh(false); state != "unknown" || connected == nil {
		t.Fatalf("refresh without health = %q, %v", state, connected)
	}
	agent.Close()
	if state, _, connected := refresh(false); state != "unreachable" || connected != nil {
		t.Fatalf("refresh without agent = %q, %v", state, connected)
	}
}

func TestTelemetryReportsUsagePerProfile(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	profiles := `{"date":"2026-12-14","connections_available":false,"profiles":[{"profile":"vless-xhttp-plain","inbound_tag":"vless-xhttp-plain","uplink_bytes":3,"downlink_bytes":4,"total_uplink_bytes":30,"total_downlink_bytes":40,"accepted_connections":null,"blocked_connections":null,"active_users":null}]}`
	healthy := true
	a.remoteHTTPHook = func(_ model.Server, _ string, url string, _ any) ([]byte, error) {
		switch {
		case strings.Contains(url, "/health") && healthy:
			return []byte(`{"xray_api_reachable":true,"last_collect_at":"2026-12-14T12:00:00Z"}`), nil
		case strings.Contains(url, "/users/status"):
			return []byte(`{"time":"2026-12-14T12:00:00Z","users":[{"username":"alice","email":"alice@example.com"}]}`), nil
		case strings.Contains(url, "/users/online"):
			return []byte(`{"supported":true,"sampled_at":"2026-12-14T12:00:00Z","online":["alice@example.com"]}`), nil
		case strings.Contains(url, "/stats/profiles") && profiles != "":
			return []byte(profiles), nil
		}
		return nil, fmt.Errorf("remote http call returned 404")
	}
	d := deskControl{dataDir: filepath.Join(a.dataDir, "data"), template: a}
	read := func(presenceOnly bool) *dto.ProfileUsageLive {
		t.Helper()
		rows, err := d.Telemetry(context.Background(), presenceOnly)
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		wire, _ := json.Marshal(rows[0].ProfileUsage)
		if strings.Contains(string(wire), "alice") {
			t.Fatalf("per-profile usage exposes a user: %s", wire)
		}
		return rows[0].ProfileUsage
	}
	usage := read(false)
	if usage == nil || usage.Code != "" || usage.Date != "2026-12-14" || usage.ConnectionsAvailable || len(usage.Profiles) != 1 {
		t.Fatalf("usage = %+v", usage)
	}
	if p := usage.Profiles[0]; p.Profile != model.TransportProfilePlainXHTTP || p.UplinkBytes != 3 || p.TotalDownlinkBytes != 40 || p.AcceptedConnections != nil || p.ActiveUsers != nil {
		t.Fatalf("profile = %+v", p)
	}
	if read(true) != nil {
		t.Fatal("a presence refresh read per-profile usage")
	}
	profiles = ""
	if usage := read(false); usage == nil || usage.Code != "AGENT_UPDATE_REQUIRED" || usage.Profiles == nil {
		t.Fatalf("older agent usage = %+v", usage)
	}
	healthy = false
	if usage := read(false); usage != nil {
		t.Fatalf("unreachable agent reported usage: %+v", usage)
	}
}
