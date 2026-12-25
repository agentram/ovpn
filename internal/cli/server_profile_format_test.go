package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"xraykeeper/internal/model"
)

func TestRenderServerProfileTableUsesReadableColumns(t *testing.T) {
	srv := model.Server{
		Name:           "vpn-a",
		PrimaryProfile: model.TransportProfilePlainXHTTP,
		// Simulate old local state. Removed profiles must be normalized away before display.
		EnabledProfiles: model.TransportProfilePlainXHTTP + ",vless-reality-xhttp",
	}
	enabled := map[string]bool{}
	for _, profile := range srv.NormalizedEnabledProfiles() {
		enabled[profile] = true
	}

	out := renderServerProfileTable(srv, enabled)

	for _, want := range []string{"PROFILE", "STATUS", "PORT", "ENABLED", "PRIMARY", "DESCRIPTION", model.TransportProfilePlainXHTTP, "fallback", "13179"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in profile table:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "│ yes     │ yes") {
		t.Fatalf("expected primary enabled profile to be rendered with yes markers:\n%s", out)
	}
	if strings.Contains(out, "\t") {
		t.Fatalf("profile table should not use raw tabs:\n%s", out)
	}
}

func TestServerProfileListProvidesStructuredDeskOutput(t *testing.T) {
	app := newTestAppWithServer(t, false)
	output := &bytes.Buffer{}
	app.writer = output
	app.internal = true
	cmd := app.newServerProfileListCmd()
	if err := cmd.RunE(cmd, []string{"main"}); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Profiles []serverProfileRow `json:"profiles"`
	}
	if err := json.Unmarshal(app.sharedData, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Profiles) != len(model.SupportedTransportProfiles()) {
		t.Fatal("expected all configured profile options")
	}
	row := result.Profiles[0]
	if row.Name != model.TransportProfileRealityTCPVision || row.Port != 443 ||
		!row.Enabled || !row.Primary || row.Description == "" {
		t.Fatal("profile flags or description missing from structured output")
	}
	if !strings.Contains(output.String(), "DESCRIPTION") {
		t.Fatal("human profile table changed")
	}
}
