package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/certificate"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/subscription"
)

// The tests of this file join adopt with the parts of the program that keep something about a server:
// its last change, its settings, its certificate and its backups.

func (f *adoptFixture) knows(record string) bool {
	f.t.Helper()
	st := f.open(f.dir)
	defer st.Close()
	known, err := st.KnowsChange(f.t.Context(), changeID(record))
	if err != nil {
		f.t.Fatal(err)
	}
	return known
}

// outdated is the check of a job before it changes the adopted server.
func (f *adoptFixture) outdated(name string) error {
	f.t.Helper()
	st := f.open(f.dir)
	defer st.Close()
	srv, err := st.GetServerByName(f.t.Context(), name)
	if err != nil {
		f.t.Fatal(err)
	}
	f.server.answer = func(command string) (string, bool) { return "none", command == deploy.OwnerCommand() }
	return (&App{ctx: f.t.Context(), dataDir: f.dir, store: st, writer: io.Discard, remoteExecHook: f.server.ssh}).refuseOutdated(*srv)
}

func TestAdoptKnowsTheLastChangeOfTheServer(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	first := f.server.files["last-change"]
	if len(changeID(first)) < 20 {
		t.Fatalf("the deploy recorded no change: %q", first)
	}
	f.mustAdopt("main", "so the server is in use")
	if !f.knows(first) {
		t.Fatal("the change is not known")
	}
	if err := f.outdated("main"); err != nil {
		t.Error(err)
	}
	f.server.files["last-change"] = otherChange
	if err := f.outdated("main"); errtext.Code(err) != stateOutdated {
		t.Errorf("a later change from another computer: %v", err)
	}
}

func TestAdoptOfAServerWithoutARecordedChange(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	delete(f.server.files, "last-change")
	f.mustAdopt("main", "so the server is in use")
	if err := f.outdated("main"); err != nil {
		t.Error(err)
	}
	if err := f.deploy(f.dir); err != nil {
		t.Error(err)
	}
}

// TestAcceptRefusesAServerThatChangedMeanwhile: the records of the workspace are older than the change.
func TestAcceptRefusesAServerThatChangedMeanwhile(t *testing.T) {
	for name, first := range map[string]string{"a recorded change": "", "a server of version 2.1": "none"} {
		t.Run(name, func(t *testing.T) {
			f := newAdoptFixture(t)
			f.install()
			if first != "" {
				delete(f.server.files, "last-change")
			}
			f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "full")
			f.mustAdopt("main", "out of use")
			if record := f.server.files["last-change"]; record != "" && !f.knows(record) {
				t.Fatal("the change of a server that waits is not known")
			}
			f.server.files["last-change"] = otherChange
			for _, mode := range []string{"--dry-run", "--yes"} {
				out, err := f.adopt("", "--accept", "main", mode)
				if errtext.Code(err) != stateOutdated || !strings.Contains(err.Error(), "server remove main --confirm main") || !strings.Contains(err.Error(), "server adopt --host 203.0.113.10 --name main") {
					t.Errorf("%s: %v\n%s", mode, err, out)
				}
			}
			if f.knows(otherChange) || f.saved("main").Enabled {
				t.Fatal("the later change was accepted")
			}
			// The way out that the message names.
			st := f.open(f.dir)
			if err := st.DeleteServerByName(t.Context(), "main"); err != nil {
				t.Fatal(err)
			}
			st.Close()
			f.mustAdopt("main", "out of use")
			if out, err := f.adopt("", "--accept", "main", "--yes"); err != nil {
				t.Errorf("%v\n%s", err, out)
			}
			if err := f.outdated("main"); err != nil {
				t.Error(err)
			}
		})
	}
}

// chosenSettings are the variables of the old computer, one of every kind.
var chosenSettings = map[string]string{
	setSecurityProfile: "off", setDiagnostics: "debug", setAgentPort: "19100", setNotifyChatIDs: "41,42", setOwnerUserID: "42",
	setGrafanaPassword: "synthetic#password", setGrafanaImage: "registry.example.test/grafana:1", setAdminToken: "synthetic-admin",
	setLimitUpload + limitAfterBytes: "0", setLimitUpload + limitBytesPerSec: "10", setLimitUpload + limitBurstPerSec: "20",
}

func (f *adoptFixture) installWith(settings map[string]string) {
	f.t.Helper()
	clearSettingVariables(f.t)
	for name, value := range settings {
		f.t.Setenv(name, value)
	}
	f.install()
	clearSettingVariables(f.t)
	f.server.files[botTokenFile] = "1:synthetic\n"
}

func (f *adoptFixture) settings(name string, pending ...string) map[string]string {
	f.t.Helper()
	st := f.open(f.dir)
	defer st.Close()
	settings, recorded, err := st.DeploySettings(f.t.Context(), f.saved(name).ID)
	if err != nil || !recorded || !slices.Equal(settings.Pending, pending) {
		f.t.Fatalf("recorded %v, pending %v, %v", recorded, settings.Pending, err)
	}
	return settings.Values
}

func TestAdoptKeepsTheSettingsOfTheServer(t *testing.T) {
	f := newAdoptFixture(t)
	f.installWith(chosenSettings)
	// A variable of this terminal is not a setting of the server.
	t.Setenv(setGrafanaPort, "3999")
	t.Setenv(setSecurityProfile, "minimal")
	out := f.mustAdopt("main", "so the server is in use")
	for _, want := range []string{setSecurityProfile + "=off", setAdminToken + "=set", setBotToken + "=set", setGrafanaPassword + "=set"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output misses %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "synthetic") {
		t.Errorf("the output has a secret:\n%s", out)
	}
	clearSettingVariables(t)
	want := maps.Clone(chosenSettings)
	want[setBotToken] = "1:synthetic"
	sameSettings(t, f.settings("main"), want)
	raw, err := os.ReadFile(filepath.Join(f.dir, "xraykeeper.db"))
	if err != nil || os.Getenv(testEncrypted) != "" && bytes.Contains(raw, []byte("synthetic-admin")) {
		t.Errorf("the settings are not encrypted: %v", err)
	}

	before := maps.Clone(f.server.files)
	xray, users := f.access()
	if err := f.deploy(f.dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".env", botTokenFile, adminTokenFile} {
		if f.server.files[name] != before[name] {
			t.Errorf("the deploy changed %s", name)
		}
	}
	var was, is any
	if err := errors.Join(json.Unmarshal([]byte(before["xray/config.json"]), &was), json.Unmarshal([]byte(f.server.files["xray/config.json"]), &is)); err != nil {
		t.Fatal(err)
	}
	changed := map[string]bool{}
	if diffSettings("", was, is, changed); len(changed) > 0 {
		t.Errorf("the deploy changed %v", changed)
	}
	if afterXray, afterUsers := f.access(); !maps.Equal(xray, afterXray) || !reflect.DeepEqual(users, afterUsers) {
		t.Error("the deploy changed the access of somebody")
	}
}

// TestAdoptLeavesOutASettingThatADeployRefuses: version 2.1 wrote any value into .env.
func TestAdoptLeavesOutASettingThatADeployRefuses(t *testing.T) {
	f := newAdoptFixture(t)
	f.installWith(chosenSettings)
	f.server.setEnv("GRAFANA_ADMIN_PASSWORD", "synthetic&password")
	f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "debug\u202e")
	f.server.setEnv("XRAYKEEPER_TELEGRAM_BOT_HOST_PORT", "99999")
	out := f.mustAdopt("main", "out of use")
	for _, want := range []string{"variable " + setGrafanaPassword, "variable " + setDiagnostics, "variable " + setBotPort,
		"settings with a value that cannot be saved: " + strings.Join([]string{setDiagnostics, setGrafanaPassword, setBotPort}, ", "), "server set-settings main"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "synthetic") || strings.Contains(out, "\u202e") {
		t.Errorf("the output has a value:\n%s", out)
	}

	// Setting it again must not lose the others, and the list then gets shorter.
	set := func(args ...string) string {
		t.Helper()
		out := &bytes.Buffer{}
		root := newRootCmd(&App{ctx: t.Context(), dataDir: f.dir, writer: out, remoteExecHook: f.server.ssh})
		root.SetArgs(append([]string{"--data-dir", f.dir, "server", "set-settings", "main"}, args...))
		root.SilenceUsage, root.SilenceErrors = true, true
		if err := root.Execute(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out.String()
	}
	t.Setenv(setGrafanaPassword, "synthetic-new")
	if out := set("GRAFANA_ADMIN_PASSWORD", "CONNECTION_DIAGNOSTICS=debug"); !strings.Contains(out, "server adopt --accept main") {
		t.Errorf("the next step is missing:\n%s", out)
	}
	t.Setenv(setGrafanaPassword, "")
	want := maps.Clone(chosenSettings)
	want[setBotToken], want[setGrafanaPassword] = "1:synthetic", "synthetic-new"
	sameSettings(t, f.settings("main", setDiagnostics, setGrafanaPassword), want)
	f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "debug")
	out, err := f.adopt("", "--accept", "main", "--yes")
	if err != nil || strings.Contains(out, "variable "+setDiagnostics) || !strings.Contains(out, "variable "+setGrafanaPassword) {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestAcceptNamesATokenThatChanged(t *testing.T) {
	f := newAdoptFixture(t)
	f.installWith(chosenSettings)
	f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "full")
	f.mustAdopt("main", "out of use")
	if out, err := f.adopt("", "--accept", "main", "--dry-run"); err != nil || strings.Contains(out, "another token") {
		t.Errorf("%v\n%s", err, out)
	}
	f.server.files[botTokenFile] = "2:synthetic\n"
	out, err := f.adopt("", "--accept", "main", "--yes")
	if errtext.Code(err) != "STALE_PLAN" || !strings.Contains(out, setBotToken+": the server has another token, and a deploy replaces it (new)") || strings.Contains(out, "synthetic") {
		t.Errorf("%v\n%s", err, out)
	}
	accepted := func(want string) {
		t.Helper()
		if out, err := f.adopt("", "--accept", "main", "--yes"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if err := f.deploy(f.dir); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(f.server.files[botTokenFile]); got != want {
			t.Errorf("after the deploy the server has the token %q, want %q", got, want)
		}
	}
	accepted("1:synthetic") // as the list says

	// A new token, for example because the old one leaked, is saved while the server waits.
	st := f.open(f.dir)
	if err := st.DeleteServerByName(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "full")
	f.mustAdopt("main", "out of use")
	t.Setenv(setBotToken, "3:synthetic")
	set := newRootCmd(&App{ctx: t.Context(), dataDir: f.dir, writer: io.Discard, remoteExecHook: f.server.ssh})
	set.SetArgs([]string{"--data-dir", f.dir, "server", "set-settings", "main", "TELEGRAM_BOT_TOKEN"})
	if err := set.Execute(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(setBotToken, "")
	st = f.open(f.dir)
	saved, _, err := st.DeploySettings(t.Context(), f.saved("main").ID)
	st.Close()
	if err != nil || !slices.Contains(saved.Pending, setBotToken) {
		t.Errorf("the new token does not wait for a deploy: %v, %v", saved.Pending, err)
	}
	if _, err := f.adopt("", "--accept", "main", "--yes"); errtext.Code(err) != "STALE_PLAN" {
		t.Error(err)
	}
	accepted("3:synthetic")
}

func TestAdoptTakesTheAgentTokenOfTheOperator(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	f.server.setEnv("XRAYKEEPER_AGENT_TOKEN", "synthetic&token")
	if out, err := f.adopt("", append(adoptArgs, "--name", "main")...); err == nil || !strings.Contains(err.Error(), "XRAYKEEPER_AGENT_TOKEN") {
		t.Errorf("%v\n%s", err, out)
	}
	f.server.setEnv("XRAYKEEPER_AGENT_TOKEN", "synthetic!token@1#2")
	f.mustAdopt("main", "so the server is in use")
	if err := f.deploy(f.dir); err != nil {
		t.Fatal(err)
	}
	if got := parseServerEnv([]byte(f.server.files[".env"]))["XRAYKEEPER_AGENT_TOKEN"]; got != "synthetic!token@1#2" {
		t.Errorf("the deploy changed the token to %q", got)
	}
}

// TestAdoptKeepsTheRenewalOfTheCertificate: who renews it is known only on the server.
func TestAdoptKeepsTheRenewalOfTheCertificate(t *testing.T) {
	const domain = "vpn.example.test"
	chain := testChain(domain, -24*time.Hour, 60*24*time.Hour)
	settings, err := json.Marshal(certificate.Settings{Domain: domain, Directory: certificate.LetsEncrypt, Leaf: leafHash(t, chain)})
	if err != nil {
		t.Fatal(err)
	}
	for name, managed := range map[string]bool{"xraykeeper": true, "ansible": false} {
		t.Run(name, func(t *testing.T) {
			f := newAdoptFixture(t)
			f.install()
			f.second("203.0.113.11", model.TransportProfileTLSSelfSNIWeb)
			f.server.chain = chain
			if managed {
				f.server.renewal = settings
			}
			asked := 0
			f.server.answer = func(command string) (string, bool) {
				answer, ok := f.server.certificateFacts(command)
				if ok {
					asked++
				}
				return answer, ok
			}
			f.mustAdopt("main", "so the server is in use")
			if asked > 0 {
				t.Error("adopt sent more than one command")
			}
			st := f.open(f.dir)
			defer st.Close()
			app := &App{ctx: t.Context(), dataDir: f.dir, store: st, writer: io.Discard, remoteHTTPHook: f.server.http, remoteExecHook: f.server.ssh}
			bundle, _, err := app.renderDeployBundle(f.saved("main"), "", "")
			if err != nil {
				t.Fatal(err)
			}
			defer deploy.CleanupBundle(bundle)
			compose, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
			if err != nil || strings.Contains(string(compose), deploy.CertificateContainer) != managed {
				t.Errorf("the next deploy renews the certificate: want %v, %v", managed, err)
			}
		})
	}
}

// TestAdoptIntoAnImportedWorkspace: the subscriptions of a copy wait for the operator, also after adopt.
func TestAdoptIntoAnImportedWorkspace(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	st := f.open(f.dir)
	if err := errors.Join(st.HoldDelivery(t.Context()), st.AddKnownChange(t.Context(), changeID(otherChange))); err != nil {
		t.Fatal(err)
	}
	st.Close()
	f.server.delivery, f.server.origin = true, `      `+subscription.PublicOriginEnv+`: "https://sub.example.test:8443"`
	out := f.mustAdopt("main", "out of use")
	if !strings.Contains(out, "delivery from this server at https://sub.example.test:8443, and the links") {
		t.Errorf("the address is missing:\n%s", out)
	}
	if out, err := f.adopt("", "--accept", "main", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	st = f.open(f.dir)
	defer st.Close()
	if held, err := st.DeliveryHeld(t.Context()); err != nil || !held {
		t.Errorf("held %v, %v", held, err)
	}
	if !f.knows(otherChange) {
		t.Error("the changes of the copy are lost")
	}
}

// TestRestoreOnAnAdoptedServerTakesPeopleOut: a backup of the old computer has people of its time.
func TestRestoreOnAnAdoptedServerTakesPeopleOut(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	f.mustAdopt("main", "so the server is in use")
	st := f.open(f.dir)
	defer st.Close()
	srv := f.saved("main")
	app := &App{ctx: t.Context(), dataDir: f.dir, store: st, writer: io.Discard, remoteHTTPHook: f.server.http, remoteExecHook: f.server.ssh, sleepHook: func(time.Duration) {}}
	f.server.answer = func(command string) (string, bool) {
		return "", strings.Contains(command, deploy.RemoteChangeFile+".new")
	}
	t.Setenv("FAKE_SSH_STDIN", f.server.upload)
	before := maps.Clone(f.server.xray)
	// The end date of "lapsed" has passed, and the configuration of the server still has this user.
	if names, err := app.alignRestoredUsers(srv); err != nil || !slices.Equal(names, []string{"lapsed"}) {
		t.Errorf("without a difference: %v, %v", names, err)
	}
	if !maps.Equal(before, f.server.xray) {
		t.Errorf("somebody lost access: %v, %v", before, f.server.xray)
	}

	// The archive knows a person whom the old workspace removed before the adoption, and "disabled" had access.
	f.server.setPolicies(func(list []model.UserPolicy) []model.UserPolicy {
		for i := range list {
			list[i].Enabled = list[i].Enabled || list[i].Username == "disabled"
		}
		return append(list, model.UserPolicy{Username: "gone", Email: "gone@global", UUID: bobUUID, Enabled: true})
	})
	f.server.xray["vless-reality gone@global"] = bobUUID
	f.server.xray["vless-reality disabled@global"] = "00000000-0000-4000-8000-000000000002"
	names, err := app.alignRestoredUsers(srv)
	if err != nil || !slices.Contains(names, "gone") || !slices.Contains(names, "disabled") {
		t.Errorf("%v, %v", names, err)
	}
	if !maps.Equal(before, f.server.xray) {
		t.Errorf("want %v, got %v", before, f.server.xray)
	}
}
