package cli

import (
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"xraykeeper/internal/operations"
)

// The node steps of a subscription create run `user add`; values meant only for delivering or
// showing the issued access must not reach it, whichever create flags the caller sets.
func TestSubscriptionNodeStepRequestIsAValidUserCommand(t *testing.T) {
	app := newTestAppWithLinkedUser(t)
	server := addSubscriptionServer(t, app, "public", true)
	if err := app.store.SetSubscriptionNode(app.ctx, server.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := app.store.SaveAppliedSubscriptionNode(app.ctx, server); err != nil {
		t.Fatal(err)
	}
	for _, interactive := range []bool{false, true} {
		for _, format := range []string{"code", "link"} {
			control := &deskControl{dataDir: filepath.Join(app.dataDir, "data"), template: app, interactive: interactive}
			values := map[string]string{"username": "pilot-" + format, "base-url": "https://delivery.example.test",
				"format": format, "expiry": "2030-01-31", "quota-bytes": "1073741824", "qr": "true",
				"qr-file": filepath.Join(t.TempDir(), "access.png")}
			plan, err := control.Prepare(app.ctx, operations.Request{Action: createSubscription, Values: values})
			if err != nil {
				t.Fatal(err)
			}
			if got := plan.Request.Values["qr"]; interactive && got != "false" || !interactive && got != "true" {
				t.Fatalf("interactive=%v: qr=%q", interactive, got)
			}
			request := nodeStepRequest(plan.Request)
			if request.Action != "user.add" {
				t.Fatalf("node step runs %s", request.Action)
			}
			if _, err := prepareInvocation(&App{internal: true, ctx: app.ctx}, request); err != nil {
				t.Fatalf("node step request is refused: %v (values %v)", err, slices.Sorted(maps.Keys(request.Values)))
			}
			for _, name := range []string{"username", "uuid", "expiry", "quota-bytes"} {
				if request.Values[name] != plan.Request.Values[name] {
					t.Fatalf("node step lost %s", name)
				}
			}
		}
	}
}
