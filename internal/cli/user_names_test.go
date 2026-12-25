package cli

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ovpn/internal/doctor"
	"ovpn/internal/model"
	"ovpn/internal/operations"
	"ovpn/internal/ssh"
)

const (
	upperUUID = "33333333-3333-4333-8333-333333333333"
	lowerUUID = "44444444-4444-4444-8444-444444444444"
)

// newNamesApp has one server with the user Dan and, when pair is set, also dan. Older releases
// saved such pairs.
func newNamesApp(t *testing.T, pair bool) (*App, model.Server) {
	t.Helper()
	app := newTestAppWithServer(t, false)
	app.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	addNamedUser(t, app, srv.ID, "Dan", upperUUID, "")
	if pair {
		addNamedUser(t, app, srv.ID, "dan", lowerUUID, "")
	}
	return app, *srv
}

func addNamedUser(t *testing.T, app *App, serverID int64, name, uuid, email string) {
	t.Helper()
	if email == "" {
		email = defaultUserEmail(name)
	}
	if err := app.store.AddUser(app.ctx, &model.User{ServerID: serverID, Username: name, UUID: uuid, Email: email, Enabled: true}); err != nil {
		t.Fatal(err)
	}
}

func requireBothNames(t *testing.T, text string) {
	t.Helper()
	for _, want := range []string{`"Dan"`, `"dan"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("%s is not named in: %s", want, text)
		}
	}
}

func TestUserAddRefusesNamesAndEmailsThatXrayTreatsAsOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"name", []string{"--username", "dan"}, []string{`"Dan"`, `"dan"`, "letter case"}},
		{"name with its own email", []string{"--username", "DAN", "--email", "other@example.com"}, []string{`"Dan"`, `"DAN"`}},
		{"email", []string{"--username", "eve", "--email", "dan@GLOBAL"}, []string{`"Dan"`, `"eve"`, "--email"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, srv := newNamesApp(t, false)
			app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
				t.Fatal("a refused name reached the server")
				return nil, nil
			}
			cmd := app.newUserAddCmd()
			cmd.SetArgs(tc.args)
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			err := cmd.Execute()
			if err == nil {
				t.Fatal("the user was accepted")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error misses %s: %v", want, err)
				}
			}
			if users, err := app.store.ListUsers(app.ctx, srv.ID); err != nil || len(users) != 1 {
				t.Fatalf("local state changed: %d users, %v", len(users), err)
			}
		})
	}
}

func TestUserAddLooksForTheNameOnEveryEnabledServer(t *testing.T) {
	app, srv := newNamesApp(t, false)
	second := srv
	second.ID, second.Name = 0, "second"
	if err := app.store.AddServer(app.ctx, &second); err != nil {
		t.Fatal(err)
	}
	// A step of an operation sees one server only.
	app.operationTarget = second.ID
	cmd := app.newUserAddCmd()
	cmd.SetArgs([]string{"--username", "dan"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.Execute()
	if err == nil {
		t.Fatal("the name of a user of another server was accepted")
	}
	requireBothNames(t, err.Error())
}

func TestUserPlansRefuseNamesThatDifferOnlyInCase(t *testing.T) {
	app, srv := newNamesApp(t, false)
	if err := app.store.SetSubscriptionNode(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := app.store.SaveAppliedSubscriptionNode(app.ctx, srv); err != nil {
		t.Fatal(err)
	}
	for _, request := range []operations.Request{
		{Action: "user.add", Values: map[string]string{"username": "dan"}},
		{Action: createSubscription, Values: map[string]string{"username": "dan", "base-url": "https://delivery.example.test"}},
	} {
		control := &deskControl{dataDir: filepath.Join(app.dataDir, "data")}
		_, err := control.Prepare(app.ctx, request)
		if err == nil {
			t.Fatalf("%s was planned", request.Action)
		}
		requireBothNames(t, err.Error())
		// Desk knows errors by their codes.
		control.interactive = true
		if _, err := control.Prepare(app.ctx, request); err == nil || err.Error() != "USER_ASSIGNMENT_CONFLICT" {
			t.Fatalf("%s in Desk: %v", request.Action, err)
		}
	}
}

func TestExistingPairIsReportedBeforeADeployTouchesTheServer(t *testing.T) {
	app, srv := newNamesApp(t, true)
	setRuntimeBinaryOverrides(t)
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
		return nil, errors.New("the deploy reached the server")
	}
	for _, bootstrap := range []bool{false, true} {
		err := app.initOrDeployServer(srv, bootstrap)
		if err == nil {
			t.Fatal("the pair was deployed")
		}
		requireBothNames(t, err.Error())
		if !strings.Contains(err.Error(), "ovpn user rm --username") {
			t.Fatalf("no way to fix it: %v", err)
		}
	}

	t.Setenv("PATH", t.TempDir()) // no Docker: the check needs none
	cmd := app.configCmd()
	cmd.SetArgs([]string{"validate", "--server", srv.Name})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.Execute()
	if err == nil {
		t.Fatal("config validate accepted the pair")
	}
	requireBothNames(t, err.Error())
}

func TestDoctorReportsAnExistingPair(t *testing.T) {
	app, srv := newNamesApp(t, true)
	app.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		return ssh.Result{}, errors.New("not reachable")
	}
	report, err := app.runDoctor(srv.Name, doctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range report.Checks {
		if check.Name == "User names" {
			if check.Status != doctor.StatusFail || !strings.Contains(check.Hint, "ovpn user rm") {
				t.Fatalf("unexpected check: %+v", check)
			}
			requireBothNames(t, check.Message)
			return
		}
	}
	t.Fatal("doctor does not check user names")
}

func TestHarmlessUsersDoNotStopADeploy(t *testing.T) {
	app, srv := newNamesApp(t, false)
	// Different emails do not meet in Xray, whatever the names are.
	addNamedUser(t, app, srv.ID, "dan", lowerUUID, "other@example.com")
	if err := app.checkUserNames(srv); err != nil {
		t.Fatal(err)
	}
	// Two disabled users stay out of the runtime.
	addNamedUser(t, app, srv.ID, "Eve", "55555555-5555-4555-8555-555555555555", "")
	addNamedUser(t, app, srv.ID, "eve", "66666666-6666-4666-8666-666666666666", "")
	setEnabled := func(name string, enabled bool) {
		user, err := app.store.GetUser(app.ctx, srv.ID, name)
		if err != nil {
			t.Fatal(err)
		}
		user.Enabled = enabled
		if err := app.store.UpdateUser(app.ctx, user); err != nil {
			t.Fatal(err)
		}
	}
	setEnabled("Eve", false)
	setEnabled("eve", false)
	if err := app.checkUserNames(srv); err != nil {
		t.Fatal(err)
	}
	// The agent keeps a disabled user out by email, and with it the active one.
	setEnabled("Eve", true)
	if err := app.checkUserNames(srv); err == nil {
		t.Fatal("a disabled user that locks out an active one was accepted")
	}
}

// pairAgent answers like an agent whose Xray compares emails without letter case.
type pairAgent struct{ live map[string]string }

func (p *pairAgent) hook(_ model.Server, _, url string, payload any) ([]byte, error) {
	body, _ := payload.(map[string]string)
	key := strings.ToLower(body["email"])
	switch {
	case strings.Contains(url, "/quota/status"):
		return []byte(`{"users":[]}`), nil
	case strings.Contains(url, "/runtime/user/remove"):
		delete(p.live, key)
	case strings.Contains(url, "/runtime/user/add"):
		if _, taken := p.live[key]; taken {
			return nil, errors.New("already exists")
		}
		p.live[key] = body["uuid"]
	}
	return []byte(`{"ok":true}`), nil
}

func TestRemovingOneOfAPairKeepsTheOtherConnected(t *testing.T) {
	for _, tc := range []struct{ remove, keep string }{{"dan", upperUUID}, {"Dan", lowerUUID}} {
		app, srv := newNamesApp(t, true)
		agent := &pairAgent{live: map[string]string{"dan@global": upperUUID}}
		app.remoteHTTPHook = agent.hook
		user, err := app.store.GetUser(app.ctx, srv.ID, tc.remove)
		if err != nil {
			t.Fatal(err)
		}
		if err := app.store.DeleteUser(app.ctx, srv.ID, tc.remove); err != nil {
			t.Fatal(err)
		}
		if err := app.applyRuntimeUser(srv, *user, false); err != nil {
			t.Fatal(err)
		}
		if got := agent.live["dan@global"]; got != tc.keep {
			t.Fatalf("after removing %s the runtime has %q, want %q", tc.remove, got, tc.keep)
		}
	}
}

func TestPersistedConfigNeverHoldsAPair(t *testing.T) {
	app, srv := newNamesApp(t, true)
	addNamedUser(t, app, srv.ID, "eve", "55555555-5555-4555-8555-555555555555", "")
	users, err := app.store.ListUsers(app.ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, user := range app.startableUsers(srv, users) {
		names = append(names, user.Username)
	}
	// The user that was added first is the one Xray has.
	if strings.Join(names, ",") != "Dan,eve" {
		t.Fatalf("persisted users: %v", names)
	}
}

func TestUserPlanNamesTheExistingUser(t *testing.T) {
	app, _ := newNamesApp(t, false)
	app.dataDir = filepath.Join(app.dataDir, "data")
	var out strings.Builder
	cmd := app.newUserPlanCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--action", "create", "--username", "dan"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Issues       []string `json:"issues"`
		ExistingUser string   `json:"existingUser"`
	}
	if err := json.Unmarshal([]byte(out.String()), &plan); err != nil {
		t.Fatal(err)
	}
	if strings.Join(plan.Issues, ",") != "USER_ASSIGNMENT_CONFLICT" || plan.ExistingUser != "Dan" {
		t.Fatalf("plan does not report the existing user: %s", out.String())
	}
}
