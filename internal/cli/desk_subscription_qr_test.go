package cli

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/stats"
)

// Desk shows issued subscription access as a PNG QR code, so the result text must not repeat it
// as a terminal QR code or tell the reader to copy the line out of the text.
func TestDeskSubscriptionAccessTextOmitsTerminalQRCode(t *testing.T) {
	app := newTestAppWithLinkedUser(t)
	server := addSubscriptionServer(t, app, "public", true)
	if err := app.store.SetSubscriptionNode(app.ctx, server.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := app.store.SaveAppliedSubscriptionNode(app.ctx, server); err != nil {
		t.Fatal(err)
	}
	const origin = "https://delivery.example.test"
	app.deliveryCheckHook = func(got, _ string) error {
		if got != origin {
			t.Errorf("delivery checked at %q", got)
		}
		return nil
	}
	app.remoteHTTPHook = func(srv model.Server, _ string, _ string, _ any) ([]byte, error) {
		users, err := app.store.ListUsers(app.ctx, srv.ID)
		if err != nil {
			return nil, err
		}
		status := model.UserStatusResponse{}
		for _, user := range users {
			status.Users = append(status.Users, model.UserAccessStatus{
				Username: user.Username, UUID: user.UUID, Email: user.Email, Enabled: user.Enabled,
				EffectiveEnabled: true, HasRuntimeIdentity: true, QuotaEnabled: user.QuotaEnabled,
				ExpiryDate: model.ExpiryDateString(user.ExpiryDate), Window30DQuotaByte: stats.DefaultWindow30DQuotaBytes,
			})
		}
		return json.Marshal(status)
	}
	control := &deskControl{dataDir: filepath.Join(app.dataDir, "data"), template: app, interactive: true}

	for _, tc := range []struct {
		action, username, format, description string
	}{
		{createSubscription, "pilot", "code", "Setup code for XrayKeeper Tunnel"},
		{"user.subscription.issue", "alice", "code", "Setup code for XrayKeeper Tunnel"},
		{"user.subscription.issue", "alice", "link", "Subscription link for XrayKeeper Tunnel"},
	} {
		t.Run(tc.action+"/"+tc.format, func(t *testing.T) {
			plan, err := control.Prepare(app.ctx, operations.Request{Action: tc.action,
				Values: map[string]string{"username": tc.username, "base-url": origin, "format": tc.format}})
			if err != nil {
				t.Fatal(err)
			}
			if plan.Request.Values["qr"] != "false" {
				t.Fatalf("plan keeps the terminal QR code: qr=%q", plan.Request.Values["qr"])
			}
			if tc.action == createSubscription {
				// The node steps run before the workspace step; record their result.
				for _, target := range plan.Targets {
					id, ok := strings.CutPrefix(target.ID, "node-")
					if !ok {
						continue
					}
					serverID, err := strconv.ParseInt(id, 10, 64)
					if err != nil {
						t.Fatal(err)
					}
					user := model.User{ServerID: serverID, Username: tc.username, UUID: plan.Request.Values["uuid"],
						Email: tc.username + "@xraykeeper", Enabled: true}
					if err := app.store.AddUser(app.ctx, &user); err != nil {
						t.Fatal(err)
					}
				}
			}
			result, err := control.Apply(app.ctx, plan, operations.Target{ID: "workspace"}, false)
			if err != nil {
				t.Fatal(err)
			}
			if result.Content == "" || !strings.HasPrefix(result.QRData, "data:image/png;base64,") {
				t.Fatal("result lacks the issued access or its PNG QR code")
			}
			if strings.ContainsAny(result.Text, "█▀▄") {
				t.Fatalf("result text holds a terminal QR code:\n%s", result.Text)
			}
			if strings.Contains(result.Text, "copy the whole") || strings.Contains(result.Text, "Scan the QR code") {
				t.Fatalf("result text holds the terminal QR hint:\n%s", result.Text)
			}
			if strings.Contains(result.Text, result.Content) {
				t.Fatal("result text repeats the issued access")
			}
			if !strings.Contains(result.Text, tc.description) || !strings.Contains(result.Text, "subscription id: ") {
				t.Fatalf("result text lacks the short result:\n%s", result.Text)
			}
		})
	}
}
