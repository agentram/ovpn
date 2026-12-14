package cli

import (
	"path/filepath"
	"testing"

	"ovpn/internal/operations"
)

// The node steps of a subscription create or issue run a user command; values meant only for
// delivering or showing the issued access must not reach it.
func TestSubscriptionNodeStepRequestIsAValidUserCommand(t *testing.T) {
	app := newTestAppWithLinkedUser(t)
	server := addSubscriptionServer(t, app, "public", true)
	if err := app.store.SetSubscriptionNode(app.ctx, server.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := app.store.SaveAppliedSubscriptionNode(app.ctx, server); err != nil {
		t.Fatal(err)
	}
	control := &deskControl{dataDir: filepath.Join(app.dataDir, "data"), template: app}
	for _, format := range []string{"code", "link"} {
		t.Run(format, func(t *testing.T) {
			plan, err := control.Prepare(app.ctx, operations.Request{Action: createSubscription, Values: map[string]string{
				"username": "pilot-" + format, "base-url": "https://delivery.example.test", "format": format,
				"expiry": "2030-01-31", "quota-bytes": "1073741824", "qr-file": filepath.Join(t.TempDir(), "access.png")}})
			if err != nil {
				t.Fatal(err)
			}
			if plan.Request.Values["qr"] != "false" {
				t.Fatal("plan does not hide the terminal QR code")
			}
			request := nodeStepRequest(plan.Request)
			if request.Action != "user.add" {
				t.Fatalf("node step runs %s", request.Action)
			}
			if _, err := prepareInvocation(&App{internal: true, ctx: app.ctx}, request); err != nil {
				t.Fatalf("node step request is refused: %v (values %v)", err, keys(request.Values))
			}
			for _, name := range []string{"username", "uuid", "expiry", "quota-bytes"} {
				if request.Values[name] != plan.Request.Values[name] {
					t.Fatalf("node step lost %s", name)
				}
			}
		})
	}
}

func keys(values map[string]string) []string {
	out := make([]string, 0, len(values))
	for k := range values {
		out = append(out, k)
	}
	return out
}
