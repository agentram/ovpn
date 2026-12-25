package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/preflight"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/ssh/sshtest"
)

// preflightOutput is what the check prints on a clean server, with more lines at the end.
func preflightOutput(extra ...string) string {
	return fmt.Sprintf("TIME=%d\nACCESS=root\nKERNEL=Linux\nMACHINE=x86_64\nOS_ID=debian\nOS_VERSION=12\nAPT=1\nMemTotal=1000000\nMemAvailable=800000\nDISK=/opt|9000000\nLISTENERS=tcp\n%s\nEND=1\n",
		time.Now().Unix(), strings.Join(extra, "\n"))
}

func newPreflightApp(t *testing.T, output string, err error) (*App, *bytes.Buffer) {
	t.Helper()
	clearTelegramSetupEnv(t)
	for _, name := range []string{"XRAYKEEPER_AGENT_HOST_PORT", "XRAYKEEPER_AGENT_GOARCH", "XRAYKEEPER_AGENT_BINARY"} {
		t.Setenv(name, "")
	}
	app := newTestAppWithServer(t, false)
	out := &bytes.Buffer{}
	app.writer = out
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if cmd == deploy.InstalledKeyCommand() {
			return ssh.Result{Stdout: "none\n"}, nil
		}
		if !strings.Contains(cmd, "/proc/net/tcp") {
			t.Fatalf("unexpected remote command %q", cmd)
		}
		return ssh.Result{Stdout: output}, err
	}
	return app, out
}

func runPreflightCommand(app *App, args ...string) error {
	cmd := app.serverCmd()
	cmd.SetArgs(args)
	cmd.SetOut(app.writer)
	cmd.SetErr(app.writer)
	return cmd.Execute()
}

func TestServerTestReportsAReadyServer(t *testing.T) {
	app, out := newPreflightApp(t, preflightOutput(), nil)
	if err := runPreflightCommand(app, "test", "main"); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, "[PASS] Port 443: free") || !strings.Contains(text, "The server is ready for installation.") {
		t.Fatal(text)
	}
}

func TestServerTestFailsWhilePort443IsTaken(t *testing.T) {
	app, out := newPreflightApp(t, preflightOutput("LISTEN=00000000:01BB 5", "OWNER=5 812 nginx"), nil)
	err := runPreflightCommand(app, "test", "main")
	if !errors.Is(err, operations.ErrServerNotReady) || !strings.Contains(err.Error(), "port 443: used by nginx") {
		t.Fatalf("err = %v", err)
	}
	if text := out.String(); !strings.Contains(text, "[FAIL] Port 443: used by nginx (process 812)") || !strings.Contains(text, "hint: ") || strings.Contains(text, "ready for installation.") {
		t.Fatal(text)
	}
}

func TestServerTestPrintsJSONForPrograms(t *testing.T) {
	app, out := newPreflightApp(t, preflightOutput("LISTEN=00000000:01BB 5"), nil)
	cmd := app.newServerTestCmd()
	cmd.SetArgs([]string{"main", "--json"})
	cmd.SilenceErrors = true
	if err := cmd.Execute(); err == nil {
		t.Fatal("a failed check was reported as a success")
	}
	var report doctor.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err, out.String())
	}
	found := false
	for _, check := range report.Checks {
		found = found || check.ID == "port_443" && check.Status == doctor.StatusFail
	}
	if !found || report.OverallStatus != doctor.StatusFail {
		t.Fatalf("%+v", report)
	}
}

func TestServerTestKeepsTheAccessCode(t *testing.T) {
	app, out := newPreflightApp(t, "", errors.New("ssh exec failed: Permission denied"))
	if err := runPreflightCommand(app, "test", "main"); errtext.Code(err) != "SSH_ACCESS_FAILED" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out.String(), "Permission denied") {
		t.Fatal("the reason of the failed login is missing", out.String())
	}
	// Clients explain the same code with the missing sudo rights.
	app, _ = newPreflightApp(t, strings.Replace(preflightOutput(), "ACCESS=root", "ACCESS=sudo_refused", 1), nil)
	if err := runPreflightCommand(app, "test", "main"); !errors.Is(err, operations.ErrSSHAccessFailed) {
		t.Fatalf("err = %v", err)
	}
}

func TestDryRunDoesNotCallTheServerReady(t *testing.T) {
	app := newTestAppWithServer(t, true)
	out := &bytes.Buffer{}
	app.writer = out
	if err := runPreflightCommand(app, "test", "main"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "ready for installation") {
		t.Fatal(out.String())
	}
}

func TestServerInitStopsBeforeItChangesAnything(t *testing.T) {
	log := sshtest.Install(t)
	app, out := newPreflightApp(t, preflightOutput("LISTEN=00000000:01BB 5", "OWNER=5 812 nginx"), nil)
	if err := runPreflightCommand(app, "init", "main"); !errors.Is(err, operations.ErrServerNotReady) {
		t.Fatalf("err = %v", err)
	}
	if n := sshtest.Count(t, log, "session"); n != 0 {
		t.Fatalf("%d commands ran on a server that is not ready", n)
	}
	if text := out.String(); !strings.Contains(text, "[FAIL] Port 443") || strings.Contains(text, "ready for installation.") {
		t.Fatal(text)
	}
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil || srv.LastDeployAt != nil {
		t.Fatal("a refused installation was recorded", err)
	}
}

func TestServerInitContinuesAfterAWarning(t *testing.T) {
	sshtest.Install(t)
	app, out := newPreflightApp(t, strings.Replace(preflightOutput(), "OS_VERSION=12", "OS_VERSION=11", 1), nil)
	for _, name := range []string{"XRAYKEEPER_AGENT_BINARY", "XRAYKEEPER_TELEGRAM_BOT_BINARY"} {
		// The installation starts and stops at the first local file it needs.
		t.Setenv(name, filepath.Join(t.TempDir(), "missing"))
	}
	err := runPreflightCommand(app, "init", "main")
	if err == nil || errors.Is(err, operations.ErrServerNotReady) || !strings.Contains(err.Error(), "missing file") {
		t.Fatalf("err = %v", err)
	}
	if text := out.String(); !strings.Contains(text, "[WARN] Operating system") || !strings.Contains(text, "server check passed") {
		t.Fatal(text)
	}
}

func TestPreflightTargetFollowsTheServer(t *testing.T) {
	app, _ := newPreflightApp(t, "", nil)
	srv := model.Server{Name: "main", EnabledProfiles: strings.Join([]string{model.TransportProfileRealityTCPVision, model.TransportProfileTLSSelfSNIWeb, model.TransportProfileVLESSEncXHTTP}, ",")}
	numbers := func() (out []int) {
		for _, port := range app.preflightTarget(srv).Ports {
			out = append(out, port.Number)
		}
		return out
	}
	if got := fmt.Sprint(numbers()); got != "[443 13180 19000]" {
		t.Fatal(got)
	}
	t.Setenv("XRAYKEEPER_AGENT_HOST_PORT", "19555")
	t.Setenv("XRAYKEEPER_AGENT_GOARCH", "arm64")
	srv.EnabledProfiles = model.TransportProfilePlainXHTTP
	if got := fmt.Sprint(numbers()); got != "[443 13179 19555]" || app.preflightTarget(srv).Arch != "arm64" {
		t.Fatal(got, app.preflightTarget(srv).Arch)
	}
	t.Setenv("XRAYKEEPER_AGENT_BINARY", "/opt/fixture/xraykeeper-agent")
	if arch := app.preflightTarget(srv).Arch; arch != "" {
		t.Fatalf("the type of a supplied program was guessed: %s", arch)
	}
}

// The check itself must not leave the stand-in for sudo on the server.
func TestPreflightSendsOnlyItsScript(t *testing.T) {
	log := sshtest.Install(t)
	app, _ := newPreflightApp(t, "", nil)
	app.remoteExecHook = nil
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.preflightServer(*srv); err != nil {
		t.Fatal(err)
	}
	if err := app.verifySSHAccess(*srv); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if n := sshtest.Count(t, log, "session"); n != 2 || strings.Contains(string(raw), "/usr/local/lib/xraykeeper") || !strings.Contains(string(raw), preflight.Script(app.preflightTarget(*srv).Ports)) {
		t.Fatalf("%d sessions:\n%s", n, raw)
	}
}
