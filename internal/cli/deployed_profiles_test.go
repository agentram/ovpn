package cli

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

// profilesSavedAfterDeploy records a deploy of the server and then saves other profiles.
func profilesSavedAfterDeploy(t *testing.T, a *App, profiles string) model.Server {
	t.Helper()
	srv, err := a.store.GetServerByName(a.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := a.store.DeploySettingsHash(a.ctx, *srv)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.RecordDeploy(a.ctx, srv.ID, hash); err != nil {
		t.Fatal(err)
	}
	srv.PrimaryProfile, srv.EnabledProfiles = strings.Split(profiles, ",")[0], profiles
	if err := a.store.UpdateServer(a.ctx, srv); err != nil {
		t.Fatal(err)
	}
	if srv, err = a.store.GetServerByName(a.ctx, "main"); err != nil {
		t.Fatal(err)
	}
	return *srv
}

// runningProfiles makes the server answer with a configuration that has these inbounds; without any its
// file is damaged. It returns what the agent of the server was told, in order.
func (f *updateFixture) runningProfiles(tags ...string) func() []string {
	next := f.exec
	f.exec = func(host, cmd string) (string, bool) {
		if host != f.main.Host || cmd != serverConfigCommand() {
			if next != nil {
				return next(host, cmd)
			}
			return "", false
		}
		var inbounds []string
		for _, tag := range tags {
			inbounds = append(inbounds, `{"tag":"`+tag+`","settings":{"clients":[]}}`)
		}
		if len(tags) == 0 {
			return "{", true
		}
		return `{"inbounds":[` + strings.Join(inbounds, ",") + "]}\n" + serverConfigEnd + "\n", true
	}
	var calls []string
	f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
		if srv.ID == f.main.ID && method == "POST" {
			raw, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			f.mu.Lock()
			calls = append(calls, url+" "+string(raw))
			f.mu.Unlock()
			// Xray refuses a user for an inbound that it does not have.
			var req struct {
				Tag string `json:"inbound_tag"`
			}
			if _ = json.Unmarshal(raw, &req); strings.HasSuffix(url, "/runtime/user/add") && !slices.Contains(tags, req.Tag) {
				return nil, errors.New("handler not found: " + req.Tag)
			}
		}
		return f.remoteHTTP(srv, method, url, body)
	}
	return func() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(calls) }
}

// writtenTags lists the inbounds of the configuration that was written to main last, or nil without one.
func (f *updateFixture) writtenTags(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(f.log + ".config." + f.main.Host)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var config struct{ Inbounds []struct{ Tag string } }
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	var tags []string
	for _, inbound := range config.Inbounds {
		if inbound.Tag != "api" {
			tags = append(tags, inbound.Tag)
		}
	}
	return tags
}

func called(calls []string, path, part string) bool {
	return slices.ContainsFunc(calls, func(call string) bool {
		url, body, _ := strings.Cut(call, " ")
		return strings.HasSuffix(url, path) && strings.Contains(body, part)
	})
}

// The containers of the last deploy cannot run the profiles that are only saved: Xray would not start again.
func TestUserChangeKeepsTheProfilesOfTheLastDeploy(t *testing.T) {
	reality, tls := model.TransportProfileRealityTCPVision, model.TransportProfileTLSSelfSNIWeb
	for name, tc := range map[string]struct {
		command []string
		running []string
	}{
		"enable":  {[]string{"enable", "main", model.TransportProfileXHTTPReality}, []string{"vless-reality"}},
		"disable": {[]string{"disable", "main", model.TransportProfilePlainXHTTP}, []string{"vless-reality", "vless-xhttp-plain"}},
		"switch":  {[]string{"switch", "main", tls}, []string{"vless-reality"}},
	} {
		for _, recorded := range []bool{true, false} { // an older release did not record the profiles
			t.Run(name, func(t *testing.T) {
				clearSettingVariables(t)
				f := newUpdateFixture(t).installed()
				main := f.server(t, f.main.ID)
				main.PrimaryProfile, main.EnabledProfiles, main.Domain = reality, reality, "vpn.example.test"
				if name == "disable" {
					main.EnabledProfiles += "," + model.TransportProfilePlainXHTTP
				}
				if err := f.app.store.UpdateServer(f.app.ctx, &main); err != nil {
					t.Fatal(err)
				}
				core := "2.2.0"
				if recorded {
					core = "2.3.0" + deployedProfilesText(main)
				}
				f.markDeployed(t, &main, core)
				calls := f.runningProfiles(tc.running...)
				if out, err := f.run(t, append([]string{"server", "profile"}, tc.command...)...); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}

				// The agent of the fixture lists no users, so the check after the change fails; the change is made.
				_, _ = f.run(t, "user", "add", "--username", "newcomer")
				if got := f.writtenTags(t); !slices.Equal(got, tc.running) {
					t.Errorf("the configuration has %v, the server runs %v", got, tc.running)
				}
				if f.commands(t, f.main, upCommand) != 0 {
					t.Error("adding a user deployed the server")
				}
				_, _ = f.run(t, "user", "rm", "--username", "newcomer")
				wanted := runtimeInboundTagsForServer(f.server(t, f.main.ID))
				for _, tag := range append(slices.Clone(tc.running), wanted...) {
					if !called(calls(), "/runtime/user/remove", `"`+tag+`"`) {
						t.Errorf("a removed user stays in %s", tag)
					}
					for _, path := range []string{"/users/sync", "/quota/sync"} {
						if !called(calls(), path, `"inbound_tag":"`+tag+`"`) {
							t.Errorf("%s misses %s", path, tag)
						}
					}
				}
			})
		}
	}
}

func TestUnknownProfilesStopAdditionsButNotRemovals(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	calls := f.runningProfiles() // damaged
	if out, err := f.run(t, "server", "profile", "enable", "main", model.TransportProfileXHTTPReality); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err := f.run(t, "user", "add", "--username", "newcomer")
	if text := out + errText(err); err == nil || !strings.Contains(text, "profiles that main runs could not be read") || !strings.Contains(text, "xraykeeper deploy main") {
		t.Errorf("err = %v\n%s", err, out)
	}
	if called(calls(), "/runtime/user/add", "") || f.writtenTags(t) != nil {
		t.Error("the server was changed")
	}
	out, err = f.run(t, "user", "rm", "--username", "alice")
	if err == nil || !strings.Contains(out+errText(err), "have no access to main now") {
		t.Errorf("err = %v\n%s", err, out)
	}
	for _, profile := range model.SupportedTransportProfiles() {
		if !called(calls(), "/runtime/user/remove", `"`+profile.InboundTag+`"`) {
			t.Errorf("a removed user stays in %s", profile.InboundTag)
		}
	}
	if !called(calls(), "/users/sync", "") || f.writtenTags(t) != nil {
		t.Error("the agent does not know about the removal, or a guessed configuration was written")
	}
	// The configuration still has alice, so after a restart of Xray the agent takes her out again.
	var sent struct {
		Users []model.UserPolicy `json:"users"`
	}
	for _, call := range calls() {
		if url, body, _ := strings.Cut(call, " "); strings.HasSuffix(url, "/users/sync") {
			if err := json.Unmarshal([]byte(body), &sent); err != nil {
				t.Fatal(err)
			}
		}
	}
	refused := 0
	for _, p := range sent.Users {
		if p.Username == "alice" && !p.Enabled {
			refused++
		} else if !p.Enabled || p.Username == "alice" {
			t.Errorf("%+v", p)
		}
	}
	if refused != len(model.SupportedTransportProfiles()) {
		t.Errorf("the agent takes alice out of %d inbounds", refused)
	}
}

// The agent takes people out by email, so it must not hear of one that a saved user has.
func TestPoliciesNeverRefuseASavedUser(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	srv, err := a.store.GetServerByName(a.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil || len(users) == 0 {
		t.Fatalf("%v, %v", users, err)
	}
	old := model.User{Username: users[0].Username, UUID: "66666666-6666-4666-8666-666666666666", Email: strings.ToUpper(users[0].Email)}
	payload, err := a.userPolicies(*srv, old, goneUser)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, p := range payload["users"].([]model.UserPolicy) {
		if p.UUID == old.UUID || p.Email == goneUser.Email && p.Enabled {
			t.Errorf("%+v", p)
		}
		seen = seen || p.Email == goneUser.Email
	}
	if !seen {
		t.Error("the removed user is not named")
	}
}

// The agent of an older release cannot lift a limit in an inbound that its Xray does not have.
func TestLimitsGoToTheRunningProfilesFirst(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	calls := f.runningProfiles("vless-reality")
	before := 0
	for _, args := range [][]string{
		{"user", "add", "--username", "newcomer"},
		{"server", "profile", "enable", "main", model.TransportProfileXHTTPReality},
		{"user", "quota-set", "--username", "newcomer", "--monthly-gb", "400", "--enabled=false"},
	} {
		before = len(calls())
		// The agent of this test reports no users, so nothing confirms their changes.
		if out, err := f.run(t, args...); err != nil && !strings.Contains(err.Error(), "is saved") {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	list := calls()[before:]
	reset := slices.IndexFunc(list, func(call string) bool { return strings.Contains(call, "/quota/reset ") })
	sync := slices.IndexFunc(list, func(call string) bool { return strings.Contains(call, "/quota/sync ") })
	if sync < 0 || reset < sync {
		t.Fatalf("the limits did not go first: %v", list)
	}
	if !strings.Contains(list[sync], `"vless-reality"`) || strings.Contains(list[sync], "xhttp") {
		t.Errorf("before the reset: %s", list[sync])
	}
}

// An older agent does not know the new profiles.
func TestNewProfileOnAnOlderServerAsksForADeploy(t *testing.T) {
	for core, want := range map[string]bool{"2.2.0": true, "": true, model.NewProfilesRelease: false, "dev": false} {
		for _, command := range []string{"enable", "switch"} {
			app := newTestAppWithNewXray(t)
			srv := profilesSavedAfterDeploy(t, app, model.TransportProfileRealityTCPVision)
			if err := app.store.AddDeployRevision(app.ctx, &model.DeployRevision{ServerID: srv.ID, Revision: "r", Status: "ok", Description: "core=" + core + " commit=unknown"}); err != nil {
				t.Fatal(err)
			}
			if out := profileCommand(t, app, command, "main", "plain-xhttp"); strings.Contains(out, "deploy it now") {
				t.Errorf("%q: a note for a profile that every release knows", core)
			}
			if out := profileCommand(t, app, command, "main", "xhttp-reality"); strings.Contains(out, "deploy it now") != want {
				t.Errorf("%s with %q:\n%s", command, core, out)
			}
		}
	}
	app := newTestAppWithNewXray(t)
	if out := profileCommand(t, app, "enable", "main", "xhttp-reality"); strings.Contains(out, "deploy it now") {
		t.Errorf("a server without a deploy has no older agent:\n%s", out)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestHysteria2NeedsAnXrayThatDisconnectsRemovedPeople(t *testing.T) {
	app := newTestAppWithServer(t, false) // Xray 26.3.27
	refused := func(args ...string) {
		t.Helper()
		cmd := app.serverCmd()
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "xraykeeper update apply main") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	refused("profile", "enable", "main", "hysteria2")
	useNewXray(t, app)
	profileCommand(t, app, "enable", "main", "hysteria2")
	refused("set-xray-version", "main", "26.12.21")
	runServerCommand(t, app, "set-xray-version", "main", "latest")
}

// An older program cannot open the workspace again, whatever happens to the profile later.
func TestFirstNewProfileWarnsBeforeItIsSaved(t *testing.T) {
	const warning = "opens only in XrayKeeper 2.3.0 or later, also after the profile is turned off"
	app := newTestAppWithServer(t, false)
	if out := profileCommand(t, app, "enable", "main", "plain-xhttp"); strings.Contains(out, warning) {
		t.Errorf("a warning for a profile that older programs know:\n%s", out)
	}
	seen := false
	app.live = writerFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), warning) {
			srv, err := app.store.GetServerByName(app.ctx, "main")
			seen = err == nil && !srv.UsesNewProfiles()
		}
		return len(p), nil
	})
	profileCommand(t, app, "enable", "main", "xhttp-reality")
	if !seen {
		t.Error("no warning before the profile was saved")
	}
	app.live = nil
	if out := profileCommand(t, app, "disable", "main", "xhttp-reality") + profileCommand(t, app, "switch", "main", "xhttp-reality"); strings.Contains(out, warning) {
		t.Errorf("the warning is repeated:\n%s", out)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The command line shows the warning at once, not with the result of the job.
func TestProfileCommandShowsTheWarning(t *testing.T) {
	f := newUpdateFixture(t)
	out, err := f.run(t, "server", "profile", "enable", "main", model.TransportProfileXHTTPReality)
	if err != nil || strings.Count(out, "or later, also after") != 1 || strings.Index(out, "or later, also after") > strings.Index(out, "enabled profile") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A backup brings the delivery program and the subscriptions of its time back.
func TestRestoreForgetsTheVersionAndSendsSubscriptionsAgain(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.deliverFromMain(t)
	main := f.server(t, f.main.ID)
	f.markDeployed(t, &main, model.NewProfilesRelease)
	if old, err := f.app.oldDeliveryServer(); err != nil || old != "" {
		t.Fatalf("%q, %v", old, err)
	}
	if out, err := f.run(t, "server", "restore", "main", "--remote-path", "/opt/xraykeeper-backups/main-1.tgz"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if old, err := f.app.oldDeliveryServer(); err != nil || old != "main" {
		t.Errorf("lists for the restored server can have Hysteria2: %q, %v", old, err)
	}
	if f.listed(t).Deployed.Known {
		t.Error("the profiles of the backup are not known")
	}
	raw, err := os.ReadFile(f.log)
	if err != nil {
		t.Fatal(err)
	}
	restored := strings.LastIndex(string(raw), "/opt/xraykeeper-backups/main-1.tgz")
	if sent := strings.LastIndex(string(raw), "/opt/xraykeeper/delivery"); restored < 0 || sent < restored {
		t.Errorf("the subscriptions were not sent after the restore: %d, %d", restored, sent)
	}
}

func TestDeployedServerAsksOnlyWithoutARecord(t *testing.T) {
	a := newTestAppWithServer(t, false)
	asked := 0
	a.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		asked++
		return ssh.Result{Stdout: `{"inbounds":[{"tag":"vless-reality","settings":{"clients":[]}}]}` + "\n" + serverConfigEnd}, nil
	}
	const reality = model.TransportProfileRealityTCPVision
	srv := profilesSavedAfterDeploy(t, a, reality)
	if _, err := a.deployedServer(srv); err != nil || asked != 0 {
		t.Fatalf("asked %d times, %v", asked, err)
	}
	srv = profilesSavedAfterDeploy(t, a, reality+","+model.TransportProfileXHTTPReality)
	if live, err := a.deployedServer(srv); err != nil || asked != 1 || live.EnabledProfilesCSV() != reality {
		t.Fatalf("asked %d times, %v, %s", asked, err, live.EnabledProfilesCSV())
	}
	if err := a.store.AddDeployRevision(a.ctx, &model.DeployRevision{ServerID: srv.ID, Revision: "r", Status: "ok", Description: "core=2.3.0 default=" + reality + " profiles=" + reality}); err != nil {
		t.Fatal(err)
	}
	if live, err := a.deployedServer(srv); err != nil || asked != 1 || live.EnabledProfilesCSV() != reality {
		t.Fatalf("asked %d times, %v, %s", asked, err, live.EnabledProfilesCSV())
	}
}
