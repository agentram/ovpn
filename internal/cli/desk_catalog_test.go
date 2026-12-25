package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"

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
		if cmd.RunE != nil && cmd.Name() != "machine" && cmd.Name() != "setup" && !seen[actionID(cmd)] {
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

func TestDeskTransientValuesKeepCredentialsOutOfTheJournal(t *testing.T) {
	values := (&deskControl{}).TransientValues()
	has := func(action, field string) bool {
		for _, name := range values[action] {
			if name == field {
				return true
			}
		}
		return false
	}
	if !has("server.monitor.telegram-setup", "token") || !has("server.add", "reality-private-key") {
		t.Fatal("a credential would be written to the operations journal", values)
	}
	// Recovery of a user change replays the reviewed identity.
	if has("user.add", "uuid") || has("user.add", "email") {
		t.Fatal("user identity would be lost for recovery", values)
	}
	// A boolean switch is not a secret value, and the request needs it.
	if has("user.subscription.publish", "rotate-token") {
		t.Fatal("a flag switch was treated as a credential", values)
	}
}

func TestDeskDeliveryDisableIsDestructive(t *testing.T) {
	found := false
	for _, action := range commandCatalog(NewRootCmd()) {
		if action.ID == "server.delivery" {
			found = true
			if !action.Destructive {
				t.Fatal("catalog does not warn that delivery can be disabled")
			}
		}
	}
	if !found {
		t.Fatal("server.delivery is missing from the catalog")
	}
	a := newTestAppWithLinkedUser(t)
	d := deskControl{dataDir: filepath.Join(a.dataDir, "data"), template: a}
	for _, tc := range []struct {
		values      map[string]string
		destructive bool
	}{
		{values: map[string]string{}},
		{values: map[string]string{"disable": "false"}},
		{values: map[string]string{"disable": "true"}, destructive: true},
	} {
		plan, err := d.Prepare(context.Background(), operations.Request{Action: "server.delivery", Arguments: []string{"main"}, Values: tc.values})
		if err != nil {
			t.Fatal(err)
		}
		if !plan.Mutation || plan.Destructive != tc.destructive {
			t.Fatalf("delivery %v: destructive=%t, want %t", tc.values, plan.Destructive, tc.destructive)
		}
	}
}
