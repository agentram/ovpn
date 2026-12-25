package cli

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/realitytarget"
	"xraykeeper/internal/ssh"
)

const goodRealityFromServer = `|exit=0
|ca=1
|pq=0
|CONNECTED(00000003)
|Server Temp Key: X25519, 253 bits
|New, TLSv1.3, Cipher is TLS_AES_256_GCM_SHA384
|ALPN protocol: h2
|Verify return code: 0 (ok)
|http_code=200
|time_connect=0.010
|time_appconnect=0.022
`

// newRealityTestApp has a server whose target is www.example.com. This computer reaches a local
// site for each name in open, and nothing else.
func newRealityTestApp(t *testing.T, open ...string) *App {
	t.Helper()
	app := newTestAppWithServer(t, false)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	srv.RealityTarget, srv.RealityServerName = "www.example.com:443", "www.example.com"
	if err := app.store.UpdateServer(app.ctx, srv); err != nil {
		t.Fatal(err)
	}
	site := httptest.NewUnstartedServer(http.NotFoundHandler())
	site.EnableHTTP2 = true
	site.StartTLS()
	t.Cleanup(site.Close)
	roots := x509.NewCertPool()
	roots.AddCert(site.Certificate())
	app.realityCheckOptions = realitytarget.Options{Roots: roots, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		for _, name := range open {
			if address == name+":443" {
				return (&net.Dialer{}).DialContext(ctx, network, site.Listener.Addr().String())
			}
		}
		return nil, errors.New("blocked")
	}}
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		var out strings.Builder
		for i := range strings.Count(cmd, "check_tls ") {
			out.WriteString(strings.ReplaceAll(goodRealityFromServer, "|", string(rune('0'+i))+"|"))
		}
		return ssh.Result{Stdout: out.String()}, nil
	}
	return app
}

func runReality(t *testing.T, app *App, args ...string) (string, error) {
	t.Helper()
	cmd := app.newServerRealityCmd()
	cmd.SilenceErrors = true
	cmd.SetArgs(args)
	stdout, _, err := captureStdoutStderr(t, cmd.Execute)
	return stdout, err
}

func TestRealityCheckShowsBothEndsAndChangesNothing(t *testing.T) {
	app := newRealityTestApp(t, "www.example.com", "shop.example.com")
	out, err := runReality(t, app, "check", "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"www.example.com:443 with the name www.example.com: OK", "From the server: OK, 12 ms", "From this computer: OK", "[OK] Certificate"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "set-reality-target") {
		t.Errorf("the target in use needs no change:\n%s", out)
	}

	out, err = runReality(t, app, "check", "main", "--target", "shop.example.com")
	if err != nil || !strings.Contains(out, "Nothing was changed") || !strings.Contains(out, "xraykeeper server set-reality-target main shop.example.com:443\n") {
		t.Fatalf("%v\n%s", err, out)
	}
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil || srv.RealityTarget != "www.example.com:443" {
		t.Fatalf("the check changed the server: %v %+v", err, srv)
	}
}

func TestRealityCheckFindsASiteThatIsBlockedOnlyHere(t *testing.T) {
	app := newRealityTestApp(t)
	out, err := runReality(t, app, "check", "main", "--json")
	if err == nil {
		t.Error("a blocked target must fail the command")
	}
	var report realitytarget.Result
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if report.Status != realitytarget.StatusProblem || report.Computer.Status != realitytarget.StatusProblem || report.Server.Status != realitytarget.StatusOK {
		t.Errorf("%+v", report)
	}
	if out, _ = runReality(t, app, "check", "main"); !strings.Contains(out, "Only this computer sees a problem") || !strings.Contains(out, "xraykeeper server reality suggest main") {
		t.Errorf("no explanation:\n%s", out)
	}
}

func TestRealityCheckWithoutTheServerIsNotOK(t *testing.T) {
	app := newRealityTestApp(t, "www.example.com")
	for name, hook := range map[string]func(ssh.Config, time.Duration, string) (ssh.Result, error){
		"no SSH": func(ssh.Config, time.Duration, string) (ssh.Result, error) { return ssh.Result{}, errors.New("denied") },
		"no openssl": func(ssh.Config, time.Duration, string) (ssh.Result, error) {
			return ssh.Result{Stdout: "0|openssl=missing\n"}, nil
		},
	} {
		app.remoteExecHook = hook
		out, err := runReality(t, app, "check", "main")
		if err != nil || !strings.Contains(out, "www.example.com: NOT CHECKED") || !strings.Contains(out, "From this computer: OK") {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}

func TestRealityCheckValidatesTheTarget(t *testing.T) {
	app := newRealityTestApp(t)
	for _, args := range [][]string{
		{"check", "main", "--target", "https://example.com"}, {"check", "main", "--target", "192.0.2.1:443"},
		{"check", "main", "--server-name", "*.example.com"}, {"check", "nowhere"}, {"suggest", "nowhere"},
	} {
		if out, err := runReality(t, app, args...); err == nil || out != "" {
			t.Errorf("%v: %v %s", args, err, out)
		}
	}
	srv := model.Server{Name: "web", PrimaryProfile: model.TransportProfileTLSSelfSNIWeb, EnabledProfiles: model.TransportProfileTLSSelfSNIWeb}
	if _, err := realityTargetFromFlags(srv, "", ""); err == nil {
		t.Error("a server without REALITY has no target to check")
	}
}

func TestRealitySuggestPicksOnlySitesThatBothEndsReach(t *testing.T) {
	app := newRealityTestApp(t, "www.example.com", "a.example.com", "b.example.com")
	saved := realitytarget.Candidates
	t.Cleanup(func() { realitytarget.Candidates = saved })
	realitytarget.Candidates = []realitytarget.Target{{Address: "blocked.example.com:443", ServerName: "blocked.example.com"}, {Address: "a.example.com:443", ServerName: "a.example.com"}, {Address: "b.example.com:443", ServerName: "b.example.com"}}

	out, err := runReality(t, app, "suggest", "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Now in use:", "Suggested: a.example.com:443. It answers the server in 12 ms", "The current target works too", "xraykeeper server set-reality-target main a.example.com:443\n", "the site cannot be reached"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}

	app.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) { return ssh.Result{}, errors.New("denied") }
	out, err = runReality(t, app, "suggest", "main", "--json")
	var report realitySuggestion
	if err != nil || json.Unmarshal([]byte(out), &report) != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if report.Suggested != nil || report.Command != "" || len(report.Candidates) != 3 || report.Current == nil {
		t.Errorf("a site was suggested without a check from the server: %+v", report)
	}
}

func TestRealitySuggestForAServerWithoutReality(t *testing.T) {
	app := newRealityTestApp(t, "www.example.com")
	saved := realitytarget.Candidates
	t.Cleanup(func() { realitytarget.Candidates = saved })
	realitytarget.Candidates = []realitytarget.Target{{Address: "www.example.com:443", ServerName: "www.example.com"}}
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	srv.PrimaryProfile, srv.EnabledProfiles = model.TransportProfileTLSSelfSNIWeb, model.TransportProfileTLSSelfSNIWeb
	report := app.suggestRealityTarget(*srv)
	if report.Current != nil || report.Suggested == nil || report.Command == "" {
		t.Errorf("a saved target of a disabled profile is shown as used: %+v", report)
	}
}

func TestDoctorChecksTheRealityTargetFromTheServerOnly(t *testing.T) {
	app := newRealityTestApp(t)
	app.realityCheckOptions.Dial = func(context.Context, string, string) (net.Conn, error) {
		t.Error("doctor used the network of this computer")
		return nil, errors.New("no")
	}
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
		return []byte(`{"ok":true,"xray_api_reachable":true}`), nil
	}
	answer := func(output string, err error) {
		app.remoteExecHook = func(cfg ssh.Config, timeout time.Duration, cmd string) (ssh.Result, error) {
			if strings.Contains(cmd, "check_tls ") {
				if strings.Contains(cmd, "; check_page ") {
					t.Error("doctor asks for the front page")
				}
				return ssh.Result{Stdout: output}, err
			}
			return successfulDoctorExecHook(cfg, timeout, cmd)
		}
	}
	good := strings.ReplaceAll(goodRealityFromServer, "|", "0|")
	for name, tc := range map[string]struct {
		output  string
		err     error
		status  doctor.Status
		overall doctor.Status
	}{
		"good":        {good, nil, doctor.StatusPass, doctor.StatusPass},
		"TLS 1.2":     {strings.Replace(good, "TLSv1.3", "TLSv1.2", 1), nil, doctor.StatusWarn, doctor.StatusWarn},
		"unreachable": {"0|exit=124\n", nil, doctor.StatusWarn, doctor.StatusWarn},
		"no openssl":  {"0|openssl=missing\n", nil, doctor.StatusSkip, doctor.StatusPass},
		"failed":      {"", errors.New("timeout"), doctor.StatusSkip, doctor.StatusPass},
	} {
		answer(tc.output, tc.err)
		report, err := app.runDoctor("main", doctorOptions{})
		if err != nil {
			t.Fatal(err)
		}
		check, ok := findDoctorCheck(report, realityTargetCheckName)
		if !ok || check.Status != tc.status || report.OverallStatus != tc.overall {
			t.Errorf("%s: %+v, overall %s", name, check, report.OverallStatus)
		}
	}
}
