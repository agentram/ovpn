package cli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"xraykeeper/internal/model"
)

func TestStatsCommandsFetchPrintAndCacheRows(t *testing.T) {
	app := newTestAppWithServer(t, false)
	app.remoteHTTPHook = func(_ model.Server, method, url string, payload any) ([]byte, error) {
		if method != "GET" {
			t.Fatalf("unexpected method %s payload=%v", method, payload)
		}
		switch {
		case strings.Contains(url, "/stats/daily"):
			return []byte(`[{"email":"alice@global","uplink_bytes":3,"downlink_bytes":4}]`), nil
		case strings.Contains(url, "/stats/total"):
			return []byte(`[{"email":"alice@global","uplink_bytes":10,"downlink_bytes":20},{"email":"bob@global","uplink_bytes":30,"downlink_bytes":40}]`), nil
		default:
			return nil, json.Unmarshal([]byte("bad"), &struct{}{})
		}
	}

	stdout, _, err := captureStdoutStderr(t, func() error {
		cmd := app.statsCmd()
		cmd.SetArgs([]string{"--server", " main "})
		return cmd.Execute()
	})
	if err != nil {
		t.Fatalf("stats total: %v", err)
	}
	for _, want := range []string{"EMAIL", "TOTAL", "UPLINK", "DOWNLINK", "alice@global", "30B", "10B", "20B", "bob@global", "70B"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected %q in stats output:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "\t") {
		t.Fatalf("stats output should not use raw tabs:\n%s", stdout)
	}

	stdout, _, err = captureStdoutStderr(t, func() error {
		cmd := app.statsCmd()
		cmd.SetArgs([]string{"user", "--server", "main", "--date", "2026-05-29"})
		return cmd.Execute()
	})
	if err != nil {
		t.Fatalf("stats user: %v", err)
	}
	for _, want := range []string{"EMAIL", "DATE", "TOTAL", "UPLINK", "DOWNLINK", "alice@global", "2026-05-29", "7B", "3B", "4B"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected %q in daily stats output:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "\t") {
		t.Fatalf("daily stats output should not use raw tabs:\n%s", stdout)
	}

	stdout, _, err = captureStdoutStderr(t, func() error {
		cmd := app.statsCmd()
		cmd.SetArgs([]string{"sync", "--server", "main"})
		return cmd.Execute()
	})
	if err != nil {
		t.Fatalf("stats sync: %v", err)
	}
	if !strings.Contains(stdout, "synced 2 rows") {
		t.Fatalf("unexpected sync output:\n%s", stdout)
	}
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatalf("get server: %v", err)
	}
	rows, err := app.store.ListStatsCache(app.ctx, srv.ID, "total")
	if err != nil {
		t.Fatalf("list stats cache: %v", err)
	}
	if len(rows) != 2 || rows[0].Email != "alice@global" || rows[1].Email != "bob@global" {
		t.Fatalf("unexpected cached rows: %+v", rows)
	}
}

func TestStatsCommandsRejectBadInputAndRemoteJSON(t *testing.T) {
	app := newTestAppWithServer(t, false)
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
		return []byte(`not-json`), nil
	}

	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "blank server", args: []string{"--server", " "}, want: "--server is required"},
		{name: "bad date", args: []string{"user", "--server", "main", "--date", "29-05-2026"}, want: "--date must be YYYY-MM-DD"},
		{name: "bad total json", args: []string{"--server", "main"}, want: "invalid character"},
		{name: "bad sync json", args: []string{"sync", "--server", "main"}, want: "invalid character"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := app.statsCmd()
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q for %v, got %v", tc.want, tc.args, err)
			}
		})
	}
}

func TestStatsShowsUsagePerProfile(t *testing.T) {
	app := newTestAppWithServer(t, false)
	profiles := `{"date":"2026-12-14","connections_available":true,"profiles":[` +
		`{"profile":"vless-reality-tcp-vision","inbound_tag":"vless-reality","uplink_bytes":100,"downlink_bytes":924,"total_uplink_bytes":2048,"total_downlink_bytes":2048,"accepted_connections":12,"blocked_connections":2,"active_users":3},` +
		`{"profile":"vless-xhttp-plain","inbound_tag":"vless-xhttp-plain","uplink_bytes":0,"downlink_bytes":0,"total_uplink_bytes":5,"total_downlink_bytes":0,"accepted_connections":0,"blocked_connections":0,"active_users":0}]}`
	agentKnowsProfiles, agentFails := true, false
	app.remoteHTTPHook = func(_ model.Server, _ string, url string, _ any) ([]byte, error) {
		switch {
		case strings.Contains(url, "/stats/total"):
			return []byte(`[{"email":"alice@global","uplink_bytes":10,"downlink_bytes":20}]`), nil
		case strings.Contains(url, "/stats/profiles") && agentFails:
			return nil, errors.New("remote http call GET /stats/profiles returned 500: database is locked")
		case strings.Contains(url, "/stats/profiles") && agentKnowsProfiles:
			return []byte(profiles), nil
		}
		return nil, errors.New("remote http call returned 404")
	}
	run := func(args ...string) string {
		t.Helper()
		stdout, _, err := captureStdoutStderr(t, func() error {
			cmd := app.statsCmd()
			cmd.SetArgs(args)
			return cmd.Execute()
		})
		if err != nil {
			t.Fatalf("stats %v: %v", args, err)
		}
		return stdout
	}

	text := run("--server", "main")
	for _, want := range []string{"alice@global", "Usage per profile, 2026-12-14 UTC", "vless-reality-tcp-vision", "1.00KB", "4.00KB", "12", "vless-xhttp-plain", "5B"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in stats output:\n%s", want, text)
		}
	}

	var report statsReport
	if err := json.Unmarshal([]byte(run("--server", "main", "--json")), &report); err != nil {
		t.Fatal(err)
	}
	if report.Server != "main" || len(report.Users) != 1 || report.Profiles == nil || len(report.Profiles.Profiles) != 2 || report.ProfilesCode != "" {
		t.Fatalf("json report = %+v", report)
	}
	if got := report.Profiles.Profiles[0]; got.AcceptedConnections == nil || *got.AcceptedConnections != 12 || *got.ActiveUsers != 3 {
		t.Fatalf("profile row = %+v", got)
	}

	profiles = `{"date":"2026-12-14","connections_available":false,"profiles":[{"profile":"vless-reality-tcp-vision","inbound_tag":"vless-reality","uplink_bytes":1,"downlink_bytes":1,"total_uplink_bytes":2,"total_downlink_bytes":2,"accepted_connections":null,"blocked_connections":null,"active_users":null}]}`
	text = run("--server", "main")
	if !strings.Contains(text, "n/a") || !strings.Contains(text, "connection diagnostics are off on main") {
		t.Fatalf("diagnostics off is not explained:\n%s", text)
	}

	// A failing agent that has the route is not told to update.
	agentFails = true
	if err := json.Unmarshal([]byte(run("--server", "main", "--json")), &report); err != nil || report.Profiles != nil || report.ProfilesCode != "PROFILE_USAGE_UNAVAILABLE" {
		t.Fatalf("failing agent json = %+v, %v", report, err)
	}
	if text = run("--server", "main"); strings.Contains(text, "xraykeeper deploy") || !strings.Contains(text, "did not answer") {
		t.Fatalf("failing agent output:\n%s", text)
	}
	agentFails = false

	// An agent from an older release has no per-profile route; user totals still work.
	agentKnowsProfiles = false
	text = run("--server", "main")
	if !strings.Contains(text, "alice@global") || !strings.Contains(text, "usage per profile: unavailable") {
		t.Fatalf("older agent output:\n%s", text)
	}
	if err := json.Unmarshal([]byte(run("--server", "main", "--json")), &report); err != nil || report.Profiles != nil || report.ProfilesCode != "AGENT_UPDATE_REQUIRED" {
		t.Fatalf("older agent json = %+v, %v", report, err)
	}
}
