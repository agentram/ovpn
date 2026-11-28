package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"ovpn/internal/model"
	"ovpn/internal/operations"

	"github.com/spf13/cobra"
)

func TestDeskCatalogCoversEveryPublicCommand(t *testing.T) {
	root := NewRootCmd()
	catalog := commandCatalog(root)
	seen := map[string]bool{}
	for _, a := range catalog {
		if a.Area == "" || deskTitles[a.ID] == "" {
			t.Errorf("missing desktop route or presentation for %s", a.ID)
		}
		if seen[a.ID] {
			t.Fatal("duplicate action", a.ID)
		}
		seen[a.ID] = true
	}
	var visit func(*cobra.Command)
	visit = func(cmd *cobra.Command) {
		if cmd.Runnable() && cmd.Name() != "machine" && !seen[actionID(cmd)] {
			t.Errorf("CLI command lacks desktop coverage: %s", cmd.CommandPath())
		}
		for _, child := range cmd.Commands() {
			visit(child)
		}
	}
	visit(root)
	raw, _ := json.Marshal(catalog)
	if strings.Contains(string(raw), ".ssh/") {
		t.Fatal("catalog leaked local identity paths")
	}
}
func TestDeskPlanRejectsArbitraryFlagsAndFreezesUserIdentity(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	d := deskControl{dataDir: filepath.Join(a.dataDir, "data"), template: a}
	if _, err := d.Prepare(context.Background(), operations.Request{Action: "user.add", Values: map[string]string{"username": "new-user", "data-dir": "outside"}}); err == nil {
		t.Fatal("accepted a workspace escape")
	}
	p, err := d.Prepare(context.Background(), operations.Request{Action: "user.add", Values: map[string]string{"username": "new-user"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Request.Values["uuid"] == "" || len(p.Targets) == 0 {
		t.Fatal("plan did not freeze the identity and target set")
	}
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), p.Request.Values["uuid"]) {
		t.Fatal("private client identity exposed")
	}
}

func TestDeskProfileControlsIncludeEverySupportedTransport(t *testing.T) {
	for _, action := range commandCatalog(NewRootCmd()) {
		if action.ID != "server.profile.enable" {
			continue
		}
		for _, field := range action.Arguments {
			if field.Name == "profile" && len(field.Options) != len(model.SupportedTransportProfiles()) {
				t.Fatal("a supported profile cannot be enabled from Desk")
			}
		}
	}
}

func TestDeskDeployPlanUsesXrayVersionFromWorkspaceSnapshot(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	nodes, err := a.store.ListServers(a.ctx)
	if err != nil || len(nodes) != 1 {
		t.Fatalf("load fixture server: %v, %d servers", err, len(nodes))
	}
	node := nodes[0]
	node.XrayVersion = "v26.7.28"
	if err := a.store.UpdateServer(a.ctx, &node); err != nil {
		t.Fatal(err)
	}
	d := deskControl{dataDir: filepath.Join(a.dataDir, "data"), template: a}
	p, err := d.Prepare(a.ctx, operations.Request{Action: "deploy", Arguments: []string{node.Name}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Targets) != 1 || p.Targets[0].XrayImage != "ghcr.io/xtls/xray-core:26.7.28" {
		t.Fatalf("unexpected deployment targets: %+v", p.Targets)
	}
}

func TestDeskDoctorJSONPreservesStructureAfterRedaction(t *testing.T) {
	encoded := `{"server":"fixture","timestamp":"2026-01-01T00:00:00Z","overall_status":"fail","checks":[{"name":"Agent health","status":"fail","message":"Failed vless://synthetic-profile","details":["token=fixture-value"],"hint":"Check the agent"}]}`
	redacted := sanitizeDeskDoctorJSON(encoded)
	if strings.Contains(redacted, "synthetic-profile") || strings.Contains(redacted, "fixture-value") {
		t.Fatal("diagnostic result retained a secret-like value")
	}
	var report struct {
		Checks []struct{ Name, Status, Message, Hint string }
	}
	if err := json.Unmarshal([]byte(redacted), &report); err != nil {
		t.Fatal("redacted diagnostic result is not usable JSON", err)
	}
	if len(report.Checks) != 1 || report.Checks[0].Status != "fail" || report.Checks[0].Hint != "Check the agent" {
		t.Fatal("redaction changed the diagnostic evidence")
	}
}
