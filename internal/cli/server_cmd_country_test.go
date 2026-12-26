package cli

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

func serverCommand(t *testing.T, app *App, args ...string) (string, error) {
	t.Helper()
	cmd := app.serverCmd()
	cmd.SetArgs(args)
	out, _, err := captureStdoutStderr(t, cmd.Execute)
	return out, err
}

func TestServerSetCountry(t *testing.T) {
	app := newTestAppWithServer(t, false)
	country := func() string {
		t.Helper()
		srv, err := app.store.GetServerByName(app.ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		return srv.Country
	}
	out, err := serverCommand(t, app, "set-country", "main", "de")
	if err != nil || country() != "DE" || !strings.Contains(out, "🇩🇪 DE") || !strings.Contains(out, "xraykeeper subscription sync") {
		t.Fatalf("set-country: %q, %v", out, err)
	}
	if _, err := serverCommand(t, app, "set-country", "main", "Germany"); err == nil || country() != "DE" {
		t.Fatal("a country name was accepted as a code")
	}
	app.dryRun = true
	if _, err := serverCommand(t, app, "set-country", "main", "none"); err != nil || country() != "DE" {
		t.Fatalf("dry run changed the country: %v", err)
	}
	app.dryRun = false
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	user := model.User{Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Enabled: true}
	link, err := buildUserProfileLink(*srv, user, model.TransportProfileRealityTCPVision)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil || !strings.HasPrefix(parsed.Fragment, "🇩🇪 xraykeeper-alice") {
		t.Fatalf("link name %q, %v", parsed.Fragment, err)
	}
	if _, err := serverCommand(t, app, "set-country", "main", "none"); err != nil || country() != "" {
		t.Fatalf("clear country: %v", err)
	}
}

func TestManagedSubscriptionNamesCarryTheCountryFlag(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", reality, plain)
	lab.publish("main")
	lab.deploy("main")
	lab.issue()
	issued := lab.bundle()
	routes := lab.routes()

	setCountry := func(code string) {
		t.Helper()
		if err := lab.app.store.SetServerCountry(lab.app.ctx, lab.server("main").ID, code, true); err != nil {
			t.Fatal(err)
		}
		lab.operate("server.set-country", "main")
	}
	setCountry("DE")
	lab.expectNames("🇩🇪 main · REALITY", "🇩🇪 main · Plain XHTTP")
	named := lab.bundle()
	if named.TokenHash != issued.TokenHash || named.ID != issued.ID {
		t.Fatal("the country rotated the subscription link")
	}
	strip := func(link string) string { base, _, _ := strings.Cut(link, "#"); return base }
	for name, link := range lab.routes() {
		if strip(routes[strings.TrimPrefix(name, "🇩🇪 ")]) != strip(link) {
			t.Fatalf("the country changed the connection of %s", name)
		}
	}

	// The operator's own flag in a custom name wins.
	labels := filepath.Join(lab.app.dataDir, "delivery", subscriptionLabelsFile)
	if err := os.MkdirAll(filepath.Dir(labels), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(labels, []byte(`{"main":{"name":"🇳🇱 VPN"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lab.sync()
	lab.expectNames("🇳🇱 VPN · REALITY", "🇳🇱 VPN · Plain XHTTP")
	if err := os.Remove(labels); err != nil {
		t.Fatal(err)
	}
	setCountry("")
	lab.expectNames("main · REALITY", "main · Plain XHTTP")
}

func TestParseCountryLookup(t *testing.T) {
	lookup := func(answers ...string) string {
		var b strings.Builder
		b.WriteString("Welcome\nNO\n") // a login banner
		for i, answer := range answers {
			b.WriteString("source " + countrySources[i] + "\n" + answer + "\n")
		}
		return b.String()
	}
	for name, tc := range map[string]struct{ out, want string }{
		"trace":           {lookup("fl=1\nip=203.0.113.5\nloc=DE\ntls=TLSv1.3\n", "NL\n"), "DE"},
		"bare code":       {lookup("", "NL\n", ""), "NL"},
		"json":            {lookup("", "", `{"ip":"203.0.113.5","country":"FR"}`), "FR"},
		"unknown is next": {lookup("loc=XX\n", "SE\n"), "SE"},
		"error page":      {lookup("<html>\nIT\n</html>\n", "<html>\nIT\n</html>\n", ""), ""},
		"nothing":         {lookup("", "", ""), ""},
		"interrupted":     {"NO\n", ""},
	} {
		if got := parseCountryLookup(tc.out); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestDeployDetectsTheCountryOnce(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	fakeRemote(t, app)
	lookups, answer := 0, ""
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if cmd == countryLookupScript() {
			lookups++
			return ssh.Result{Stdout: "source " + countrySources[0] + "\n" + answer}, nil
		}
		return ssh.Result{Stdout: "CERT_END=1\n" + plainSettingsAnswer}, nil // the certificate is not from XrayKeeper
	}
	deploy := func(init bool) (model.Server, string) {
		t.Helper()
		current, err := app.store.GetServerByID(app.ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		app.writer = &out
		if _, _, err := captureStdoutStderr(t, func() error { return app.initOrDeployServer(*current, init) }); err != nil {
			t.Fatal(err)
		}
		if current, err = app.store.GetServerByID(app.ctx, srv.ID); err != nil {
			t.Fatal(err)
		}
		return *current, out.String()
	}

	answer = "\n"
	if got, out := deploy(false); got.Country != "" || !strings.Contains(out, "not detected") {
		t.Fatalf("a failed lookup: %q, %s", got.Country, out)
	}
	answer = "loc=DE\n"
	if got, out := deploy(false); got.Country != "DE" || got.CountryManual || !strings.Contains(out, "🇩🇪 DE") {
		t.Fatalf("detected %q, %s", got.Country, out)
	}
	answer = "loc=NL\n"
	if got, _ := deploy(false); got.Country != "DE" || lookups != 2 {
		t.Fatalf("a deploy looked up a known country again: %q, %d lookups", got.Country, lookups)
	}
	if got, _ := deploy(true); got.Country != "NL" {
		t.Fatalf("an install on a possibly new host kept %q", got.Country)
	}
	answer = "\n"
	if got, _ := deploy(true); got.Country != "" {
		t.Fatalf("a possibly new host kept the old country %q", got.Country)
	}
	answer = "loc=NL\n"
	if _, err := serverCommand(t, app, "set-country", srv.Name, "none"); err != nil {
		t.Fatal(err)
	}
	lookups = 0
	if got, _ := deploy(true); got.Country != "" || lookups != 0 {
		t.Fatalf("detection replaced the operator's choice: %q, %d lookups", got.Country, lookups)
	}
	if _, err := serverCommand(t, app, "set-country", srv.Name, "auto"); err != nil {
		t.Fatal(err)
	}
	if got, _ := deploy(false); got.Country != "NL" || got.CountryManual {
		t.Fatalf("automatic mode: %+v", got.Country)
	}
}

func TestCountryLookupScriptTriesEverySource(t *testing.T) {
	dir := t.TempDir()
	stub := "#!/bin/sh\nfor a; do url=$a; done\ncase $url in *ipinfo*) echo DE;; *) exit 22;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := exec.Command("sh", "-c", countryLookupScript()).Output()
	if err != nil || parseCountryLookup(string(out)) != "DE" || strings.Count(string(out), "source ") != len(countrySources) {
		t.Fatalf("output %q, %v", out, err)
	}
}
