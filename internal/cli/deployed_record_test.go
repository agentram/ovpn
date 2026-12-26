package cli

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"xraykeeper/internal/app"
	"xraykeeper/internal/app/dto"
	"xraykeeper/internal/model"
)

// listed is the main server as Desk gets it.
func (f *updateFixture) listed(t *testing.T) dto.Server {
	t.Helper()
	page, err := app.ReadService{DataDir: filepath.Join(f.app.dataDir, "data")}.Servers(t.Context(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, srv := range page.Items {
		if srv.Name == "main" {
			return srv
		}
	}
	t.Fatal("no server")
	return dto.Server{}
}

func TestServerListTellsDeployedFromWantedProfiles(t *testing.T) {
	clearSettingVariables(t)
	const reality, plain = model.TransportProfileRealityTCPVision, model.TransportProfilePlainXHTTP
	f := newUpdateFixture(t).installed()
	command := func(args ...string) {
		t.Helper()
		if out, err := f.run(t, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	expect := func(when, primary string, names ...string) {
		t.Helper()
		got := f.listed(t).Deployed
		var list []string
		for _, p := range got.Profiles {
			list = append(list, p.Name)
		}
		if got.Known != (len(names) > 0) || got.PrimaryProfile != primary || !slices.Equal(list, names) || got.Profiles == nil {
			t.Errorf("%s: %+v", when, got)
		}
	}
	// The record of an older release does not name the profiles.
	expect("nothing changed since the deploy", reality, reality)
	command("server", "profile", "enable", "main", plain)
	expect("changed after a deploy of an older release", "")

	command("deploy", "main")
	expect("after a deploy", reality, reality, plain)
	command("server", "profile", "switch", "main", plain)
	expect("changed after a deploy", reality, reality, plain)
	if srv := f.listed(t); srv.PrimaryProfile != plain {
		t.Errorf("wanted: %+v", srv)
	}

	// A deploy that returns to the backup leaves the old profiles.
	f.failOnce(t, upCommand)
	if _, err := f.run(t, "deploy", "main"); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v", err)
	}
	expect("after a rollback", reality, reality, plain)

	// Without a return nobody knows.
	next := f.app.remoteHTTPHook
	f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
		if srv.ID == f.main.ID && strings.Contains(url, "/health") {
			return []byte(`{"ok":false,"xray_api_reachable":false}`), nil
		}
		return next(srv, method, url, body)
	}
	f.failOnce(t, upCommand)
	if _, err := f.run(t, "deploy", "main"); err == nil || strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v", err)
	}
	expect("after a deploy that failed for good", "")
	if deploy, _ := f.state(t, f.main.ID); deploy != model.DeployUnknown {
		t.Errorf("deploy state %s", deploy)
	}
}

func TestDeployedPortsFollowTheDeployedProfiles(t *testing.T) {
	f := newUpdateFixture(t)
	if err := f.app.store.AddDeployRevision(f.app.ctx, &model.DeployRevision{ServerID: f.main.ID, Revision: "r", Status: "ok",
		Description: "core=2.3.0 default=vless-tcp-tls-selfsni-web profiles=vless-tcp-tls-selfsni-web,vless-xhttp-reality,hysteria2"}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(f.listed(t).Deployed)
	if want := `{"known":true,"primaryProfile":"vless-tcp-tls-selfsni-web","profiles":[{"name":"vless-tcp-tls-selfsni-web","port":443,"network":"tcp"},{"name":"vless-xhttp-reality","port":8443,"network":"tcp"},{"name":"hysteria2","port":443,"network":"udp"}]}`; err != nil || string(raw) != want {
		t.Errorf("%v\n%s", err, raw)
	}
}

func TestAdoptedServerHasNoKnownDeployedProfiles(t *testing.T) {
	a := newTestAppWithServer(t, false)
	srv, err := a.store.GetServerByName(a.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := a.store.DeploySettingsHash(a.ctx, *srv)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.RecordDeploy(a.ctx, srv.ID, hash); err != nil { // as `server adopt` does
		t.Fatal(err)
	}
	if state, err := a.store.ServerDeployState(a.ctx, srv.ID); err != nil || state.Deploy != model.DeployCurrent || state.Deployed.Known {
		t.Errorf("%+v, %v", state, err)
	}
}

// Desk and the commands use the same rules, and Desk gets the reasons with the server.
func TestServerListHasTheReasonsOfTheCommands(t *testing.T) {
	f := newUpdateFixture(t)
	f.deliverFromMain(t)
	options := map[string]model.ProfileOption{}
	for _, option := range f.listed(t).ProfileOptions {
		options[option.Name] = option
	}
	codes := func(reasons []model.ProfileReason) (list []string) {
		for _, r := range reasons {
			list = append(list, r.Code)
		}
		return list
	}
	if got := codes(options[model.TransportProfileTLSSelfSNIWeb].Disable); !slices.Equal(got, []string{model.ReasonDeliveryRequires}) {
		t.Errorf("TLS: %v", got)
	}
	hy2 := options[model.TransportProfileHysteria2]
	if got := codes(hy2.Enable); !slices.Equal(got, []string{model.ReasonXrayTooOld}) || hy2.NeedsRelease != model.NewProfilesRelease {
		t.Errorf("Hysteria2: %+v", hy2)
	}
	if _, err := f.run(t, "server", "profile", "enable", "main", "hysteria2"); err == nil || !strings.Contains(err.Error(), hy2.Enable[0].Text) {
		t.Errorf("err = %v", err)
	}
	first := f.server(t, f.first.ID)
	facts, err := f.app.store.ProfileFacts(f.app.ctx, first.ID)
	if err != nil || !facts.Attached || facts.Entry != f.entry.Name {
		t.Fatalf("%+v, %v", facts, err)
	}
	if got := codes(first.ProfileReasons(model.ProfileMakeDefault, model.TransportProfileTLSSelfSNIWeb, facts)); !slices.Contains(got, model.ReasonEntryNeeds) {
		t.Errorf("backend: %v", got)
	}
}
