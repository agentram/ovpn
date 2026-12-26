package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"
)

// plainSettingsAnswer is the shortest complete answer of a server with default settings.
const plainSettingsAnswer = `XRAYKEEPER_AGENT_HOST_PORT=19000
CONFIG
{"dns":{"servers":["9.9.9.9","149.112.112.112"]},"inbounds":[{}]}
` + serverSettingsEnd + "\n"

// ownSettingsAnswer is a server that was deployed with variables of a terminal.
const ownSettingsAnswer = `HAPROXY_IMAGE=` + defaults.DefaultHAProxyImage + `
GRAFANA_IMAGE=registry.example.test/grafana:1
GRAFANA_ADMIN_PASSWORD=synthetic-password
XRAYKEEPER_AGENT_HOST_PORT=19100
XRAYKEEPER_CONNECTION_DIAGNOSTICS=off
XRAYKEEPER_TELEGRAM_OWNER_USER_ID=42
BOT_TOKEN=1:synthetic
ADMIN_TOKEN=
CONFIG
{"inbounds":[{"streamSettings":{"realitySettings":{"limitFallbackUpload":{"afterBytes":0,"bytesPerSec":10,"burstBytesPerSec":20}}}}]}
` + serverSettingsEnd + "\n"

var ownSettings = map[string]string{
	setGrafanaImage: "registry.example.test/grafana:1", setGrafanaPassword: "synthetic-password", setAgentPort: "19100",
	setDiagnostics: "off", setOwnerUserID: "42", setBotToken: "1:synthetic", setSecurityProfile: "off",
	setLimitUpload + limitAfterBytes: "0", setLimitUpload + limitBytesPerSec: "10", setLimitUpload + limitBurstPerSec: "20",
}

func clearSettingVariables(t *testing.T) {
	t.Helper()
	for _, s := range deploySettingList {
		t.Setenv(s.name, "")
		t.Setenv(s.name+"_FILE", "")
	}
}

// answers makes main answer the question for its settings.
func (f *updateFixture) answers(settings string) {
	next := f.exec
	f.exec = func(host, cmd string) (string, bool) {
		if host == f.main.Host && cmd == serverSettingsCommand() {
			return settings, true
		}
		if next != nil {
			return next(host, cmd)
		}
		return "", false
	}
}

func sameSettings(t *testing.T, got, want map[string]string) {
	t.Helper()
	for _, name := range sortedKeys(want) {
		if got[name] != want[name] {
			t.Errorf("%s = %q, want %q", name, got[name], want[name])
		}
	}
	if len(got) != len(want) {
		t.Errorf("settings %v, want %v", sortedKeys(got), sortedKeys(want))
	}
}

func TestFirstDeployAfterAnUpgradeKeepsTheSettingsOfTheServer(t *testing.T) {
	for _, command := range [][]string{{"deploy", "main"}, {"update", "apply", "main"}, {"user", "add", "--username", "newcomer"}} {
		t.Run(strings.Join(command[:2], " "), func(t *testing.T) {
			clearSettingVariables(t)
			f := newUpdateFixture(t).installed()
			f.answers(ownSettingsAnswer)
			out, err := f.run(t, command...)
			// The fake agent confirms no user, so a user change stays unfinished. It is saved.
			if err != nil && command[0] != "user" {
				t.Fatalf("%v\n%s", err, out)
			}
			a := f.app
			saved, recorded, err := a.store.DeploySettings(a.ctx, f.main.ID)
			if err != nil || !recorded {
				t.Fatalf("the settings were not saved: %v", err)
			}
			sameSettings(t, saved.Values, ownSettings)
			if strings.Contains(out, "synthetic") {
				t.Fatalf("a secret was printed:\n%s", out)
			}
			// What the next deploy uploads.
			srv := f.server(t, f.main.ID)
			input, err := a.buildDeployInput(srv, nil, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if input.GrafanaImage != "registry.example.test/grafana:1" || input.SecurityProfile != "off" || input.ConnectionDiagnostics != "off" ||
				input.TelegramOwnerUserID != "42" || input.AgentHostPort != "19100" || input.RealityLimitFallbackUpload.BurstBytesPerSec != 20 || input.HAProxyImage != defaults.DefaultHAProxyImage {
				t.Fatalf("the settings are lost: %+v", input)
			}
			if input.TelegramBotToken != "" {
				t.Fatal("a deploy replaces the token of a server that has one")
			}
			// What a user change writes.
			spec, err := a.buildXraySpec(srv, nil)
			if err != nil || spec.SecurityProfile != "off" || spec.AccessLogPath != "" || spec.LimitFallbackUpload == nil {
				t.Fatalf("a user change drops settings: %+v, %v", spec, err)
			}
		})
	}
}

// A default image is not a choice: it follows the next release.
func TestDefaultsOfTheServerAreNotKept(t *testing.T) {
	images := ""
	for _, s := range deploySettingList {
		if s.earlier != "" {
			images += s.remote + "=" + s.earlier + "\n"
		}
	}
	values, err := parseServerSettings(images + plainSettingsAnswer)
	if err != nil || len(values) != 0 {
		t.Fatalf("%v, %v", values, err)
	}
}

func TestDeployStopsWhenTheSettingsCannotBeRead(t *testing.T) {
	clearSettingVariables(t)
	for _, answer := range []string{"", strings.TrimSuffix(ownSettingsAnswer, serverSettingsEnd+"\n"), "CONFIG\n{\"inbounds\":[{}]}\n" + serverSettingsEnd + "\n", "XRAYKEEPER_AGENT_HOST_PORT=1\nCONFIG\n{\n" + serverSettingsEnd + "\n"} {
		f := newUpdateFixture(t).installed()
		f.answers(answer)
		_, err := f.run(t, "deploy", "main")
		if errtext.Code(err) != settingsUnreadable || !strings.Contains(errtext.Format(err), "server set-settings <server> --from-terminal") {
			t.Fatalf("answer %q: err = %v", answer, err)
		}
		if f.commands(t, f.main, "/opt/xraykeeper/.incoming") != 0 {
			t.Fatal("the deploy went on without the settings")
		}
		// A preview says so, and the overview does not promise an update.
		out, err := f.run(t, "--dry-run", "deploy", "main")
		if err != nil || !strings.Contains(out, "the deploy will stop") {
			t.Fatalf("%v\n%s", err, out)
		}
		if out, err = f.run(t, "update", "--offline"); err != nil || !strings.Contains(out, updateUnreadable) {
			t.Fatalf("%v\n%s", err, out)
		}
		// The way out: this terminal has the variables.
		t.Setenv(setOwnerUserID, "42")
		if out, err = f.run(t, "server", "set-settings", "main", "--from-terminal"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		t.Setenv(setOwnerUserID, "")
		if out, err = f.run(t, "deploy", "main"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		saved, _, err := f.app.store.DeploySettings(f.app.ctx, f.main.ID)
		if err != nil {
			t.Fatal(err)
		}
		sameSettings(t, saved.Values, map[string]string{setOwnerUserID: "42"})
	}
}

func TestDeployPreviewShowsTheSettings(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.answers(ownSettingsAnswer)
	t.Setenv(setDiagnostics, "basic")
	out, err := f.run(t, "--dry-run", "deploy", "main")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{setSecurityProfile + "=off\n", setGrafanaImage + "=registry.example.test/grafana:1\n", setBotToken + "=set\n", setGrafanaPassword + "=set\n",
		setDiagnostics + "=basic (from this terminal, for this command only)\n", "everything else has its default value"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "synthetic") {
		t.Fatalf("a secret was printed:\n%s", out)
	}
	if _, recorded, err := f.app.store.DeploySettings(f.app.ctx, f.main.ID); err != nil || recorded {
		t.Fatalf("a preview saved the settings: %v", err)
	}
}

func TestVariableOfTheTerminalCountsForOneDeploy(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.answers(ownSettingsAnswer)
	t.Setenv(setSecurityProfile, "minimal")
	out, err := f.run(t, "deploy", "main")
	if err != nil || !strings.Contains(out, "for this deploy only") || !strings.Contains(out, "server set-settings main "+setSecurityProfile) {
		t.Fatalf("%v\n%s", err, out)
	}
	srv := f.server(t, f.main.ID)
	if input, err := f.app.buildDeployInput(srv, nil, "", ""); err != nil || input.SecurityProfile != "minimal" {
		t.Fatalf("the variable does not count: %v", err)
	}
	t.Setenv(setSecurityProfile, "")
	if input, err := f.app.buildDeployInput(srv, nil, "", ""); err != nil || input.SecurityProfile != "off" {
		t.Fatalf("the variable was kept: %v", err)
	}
}

func TestSetSettings(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.answers(ownSettingsAnswer)
	a := f.app
	for args, want := range map[string]string{
		"main": "name at least one setting", "main NO_SUCH=1": "unknown setting", "main TELEGRAM_ADMIN_TOKEN=abc": "is a secret",
		"main TELEGRAM_ADMIN_TOKEN": "is not set in this terminal", "main SECURITY_PROFILE=strange": "must be", "main GRAFANA_PORT=x": "port number",
		"main GRAFANA_ADMIN_USER=$(id)": "cannot be used",
	} {
		if out, err := f.run(t, append([]string{"server", "set-settings"}, strings.Fields(args)...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q\n%s", args, err, want, out)
		}
	}
	t.Setenv(setAdminToken, "synthetic-admin")
	out, err := f.run(t, "server", "set-settings", "main", "TELEGRAM_ADMIN_TOKEN", "security_profile=", "GRAFANA_PORT=3100")
	t.Setenv(setAdminToken, "")
	if err != nil || strings.Contains(out, "synthetic") || !strings.Contains(out, setSecurityProfile+": off -> minimal") || !strings.Contains(out, "xraykeeper deploy main") {
		t.Fatalf("%v\n%s", err, out)
	}
	want := map[string]string{setAdminToken: "synthetic-admin", setGrafanaPort: "3100"}
	for name, value := range ownSettings {
		if name != setSecurityProfile {
			want[name] = value
		}
	}
	saved, _, err := a.store.DeploySettings(a.ctx, f.main.ID)
	if err != nil {
		t.Fatal(err)
	}
	sameSettings(t, saved.Values, want)
	// The journal of operations has no secret either.
	raw, err := exec.Command("grep", "-rl", "synthetic-admin", filepath.Join(a.dataDir, "data", "operations")).Output()
	if len(raw) != 0 {
		t.Fatalf("the secret is in %s (%v)", raw, err)
	}

	// The change waits for a deploy, also after a deploy that was rolled back.
	if state, _ := f.state(t, f.main.ID); state != model.DeployPending {
		t.Fatalf("state = %s", state)
	}
	if _, err := f.run(t, "update", "apply", "main"); err == nil || !strings.Contains(err.Error(), "saved settings are not deployed") {
		t.Fatalf("err = %v", err)
	}
	if input, err := a.buildDeployInput(f.server(t, f.main.ID), nil, "", ""); err != nil || input.TelegramAdminToken != "synthetic-admin" {
		t.Fatalf("the new token is not deployed: %v", err)
	}
	f.broken[f.main.Host] = true
	if _, err := f.run(t, "deploy", "main"); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v", err)
	}
	if state, _ := f.state(t, f.main.ID); state != model.DeployPending {
		t.Fatalf("after the rollback: state = %s", state)
	}
	f.broken[f.main.Host] = false
	if out, err := f.run(t, "deploy", "main"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if state, _ := f.state(t, f.main.ID); state != model.DeployCurrent {
		t.Fatalf("after the deploy: state = %s", state)
	}
	if out, err = f.run(t, "server", "settings", "main"); err != nil || !strings.Contains(out, setGrafanaPort+"=3100") || strings.Contains(out, "synthetic") || strings.Contains(out, "changed after") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestTelegramSetupIsKept(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	if out, err := f.run(t, "server", "monitor", "telegram-setup", "main", "--token", "1:synthetic", "--owner-user-id", "7", "--test-notify=false"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	saved, _, err := f.app.store.DeploySettings(f.app.ctx, f.main.ID)
	if err != nil {
		t.Fatal(err)
	}
	sameSettings(t, saved.Values, map[string]string{setBotToken: "1:synthetic", setOwnerUserID: "7", setNotifyChatIDs: "7"})
	input, err := f.app.buildDeployInput(f.server(t, f.main.ID), nil, "", "")
	if err != nil || input.TelegramOwnerUserID != "7" {
		t.Fatalf("the next deploy drops the bot: %v", err)
	}
	// An installation on an empty machine brings the bot along.
	empty := f.server(t, f.main.ID)
	empty.LastDeployAt = nil
	if input, err = f.app.buildDeployInput(empty, nil, "", ""); err != nil || input.TelegramBotToken != "1:synthetic" {
		t.Fatalf("a new installation has no bot: %v", err)
	}
}

func TestFirstInstallationRecordsTheVariables(t *testing.T) {
	clearSettingVariables(t)
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	fakeRemote(t, app)
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if cmd == deploy.OwnerCommand() {
			return ssh.Result{Stdout: "none"}, nil
		}
		return ssh.Result{Stdout: "absent\nCERT_END=1\n"}, nil
	}
	t.Setenv(setDiagnostics, "off")
	if err := app.store.ClearDeploy(app.ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	srv.LastDeployAt = nil
	if _, _, err := captureStdoutStderr(t, func() error { return app.initOrDeployServer(srv, true) }); err != nil {
		t.Fatal(err)
	}
	saved, recorded, err := app.store.DeploySettings(app.ctx, srv.ID)
	if err != nil || !recorded {
		t.Fatalf("nothing recorded: %v", err)
	}
	sameSettings(t, saved.Values, map[string]string{setDiagnostics: "off"})
}

// The operator can have replaced a token on the server, so only a changed token is uploaded.
func TestUnrelatedSettingDoesNotUploadTheSavedTokens(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.answers(strings.Replace(ownSettingsAnswer, "ADMIN_TOKEN=", "ADMIN_TOKEN=synthetic-admin", 1))
	set := func(args ...string) (bot, admin string) {
		t.Helper()
		if out, err := f.run(t, append([]string{"server", "set-settings", "main"}, args...)...); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		input, err := f.app.buildDeployInput(f.server(t, f.main.ID), nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		return input.TelegramBotToken, input.TelegramAdminToken
	}
	if bot, admin := set("GRAFANA_PORT=3100"); bot != "" || admin != "" {
		t.Fatalf("a changed port uploads the tokens of the workspace: bot %t, admin %t", bot != "", admin != "")
	}
	t.Setenv(setBotToken, "2:synthetic")
	set("TELEGRAM_BOT_TOKEN")
	t.Setenv(setBotToken, "")
	if bot, admin := set("GRAFANA_PORT=3200"); bot != "2:synthetic" || admin != "" {
		t.Fatalf("bot %q, admin %q; want the changed bot token only", bot, admin)
	}
}

// The saved value did not reach the server, so it still waits.
func TestTerminalVariableKeepsTheSavedValueWaiting(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	if out, err := f.run(t, "server", "set-settings", "main", "SECURITY_PROFILE=off", "GRAFANA_PORT=3100"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Setenv(setSecurityProfile, "minimal")
	if out, err := f.run(t, "deploy", "main"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Setenv(setSecurityProfile, "")
	if state, _ := f.state(t, f.main.ID); state != model.DeployPending {
		t.Fatalf("state = %s", state)
	}
	if out, err := f.run(t, "server", "settings", "main"); err != nil || !strings.Contains(out, "changed after the last deploy: "+setSecurityProfile+";") {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := f.run(t, "deploy", "main"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if state, _ := f.state(t, f.main.ID); state != model.DeployCurrent {
		t.Fatalf("state = %s", state)
	}
}

// Version 2.1 kept the IDs only on the server.
func TestTelegramSetupAfterAnUpgradeKeepsTheIDsOfTheServer(t *testing.T) {
	for _, args := range [][]string{nil, {"--owner-user-id", "42"}} {
		clearSettingVariables(t)
		f := newUpdateFixture(t).installed()
		f.answers(strings.Replace(ownSettingsAnswer, "BOT_TOKEN=", "XRAYKEEPER_TELEGRAM_NOTIFY_CHAT_IDS=-100,42\nBOT_TOKEN=", 1))
		command := append([]string{"server", "monitor", "telegram-setup", "main", "--token", "2:synthetic", "--test-notify=false"}, args...)
		if out, err := f.run(t, command...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		saved, _, err := f.app.store.DeploySettings(f.app.ctx, f.main.ID)
		if err != nil || saved.Values[setNotifyChatIDs] != "-100,42" || saved.Values[setOwnerUserID] != "42" || saved.Values[setBotToken] != "2:synthetic" {
			t.Fatalf("%v: %v, chats %q, owner %q", args, err, saved.Values[setNotifyChatIDs], saved.Values[setOwnerUserID])
		}
	}
}

// A user change of 2.1 wrote the configuration again with the variables of its own terminal.
func TestRewrittenConfigurationNeedsALook(t *testing.T) {
	const deployed, rewritten = "aaaa", "bbbb"
	for _, sum := range []string{deployed, rewritten, ""} {
		clearSettingVariables(t)
		f := newUpdateFixture(t).installed()
		f.answers(strings.Replace(ownSettingsAnswer, "\nCONFIG\n", "\nCONFIG_SHA256="+sum+"\nCONFIG\n", 1))
		if err := f.app.store.AddDeployRevision(f.app.ctx, &model.DeployRevision{ServerID: f.main.ID, Revision: "r2", ConfigHash: deployed, Status: "ok"}); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"server", "settings", "main"}, {"--dry-run", "deploy", "main"}, {"deploy", "main"}} {
			out, err := f.run(t, args...)
			if err != nil {
				t.Fatalf("%v: %v\n%s", args, err, out)
			}
			warned := strings.Contains(out, "can run other values") && strings.Contains(out, "SECURITY_PROFILE=off") && strings.Contains(out, "server set-settings main NAME=value")
			if warned != (sum == rewritten) {
				t.Fatalf("%v with sum %q:\n%s", args, sum, out)
			}
		}
	}
	// Desk shows the result of the operation, not its steps.
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.answers(strings.Replace(ownSettingsAnswer, "\nCONFIG\n", "\nCONFIG_SHA256="+rewritten+"\nCONFIG\n", 1))
	if err := f.app.store.AddDeployRevision(f.app.ctx, &model.DeployRevision{ServerID: f.main.ID, Revision: "r2", ConfigHash: deployed, Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	result, err := f.desk(t, operations.Request{Action: "deploy", Arguments: []string{"main"}})
	if err != nil || !strings.Contains(result.Text, "can run other values") {
		t.Fatalf("%v: %q", err, result.Text)
	}
}

// desk runs an operation as Desk does: without a terminal that shows its steps.
func (f *updateFixture) desk(t *testing.T, request operations.Request) (operations.Result, error) {
	t.Helper()
	dir := filepath.Join(f.app.dataDir, "data")
	service := operations.New(f.app.ctx, dir, &deskControl{dataDir: dir, interactive: true, template: &App{ctx: f.app.ctx, dataDir: dir, remoteExecHook: f.app.remoteExecHook, remoteHTTPHook: f.app.remoteHTTPHook, sleepHook: f.app.sleepHook}})
	defer service.Close()
	plan, err := service.Plan(f.app.ctx, request)
	if err != nil {
		return operations.Result{}, err
	}
	job, err := service.Start(f.app.ctx, operations.Start{PlanID: plan.ID, Digest: plan.Digest, Key: operationRequestKey(), Confirmed: true})
	for deadline := time.Now().Add(time.Minute); err == nil && (job.State == "queued" || job.State == "running"); {
		if time.Now().After(deadline) {
			t.Fatal("the operation does not end")
		}
		time.Sleep(20 * time.Millisecond)
		job, err = service.Job(job.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	result, _ := service.Result(job.ID)
	return result, service.Failure(job.ID)
}

// Desk builds its own requests, so a secret in the arguments must not get as far as the journal.
func TestDeskCannotPutASecretIntoTheJournal(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	for _, id := range []string{"server.set-settings", "server.monitor.telegram-setup"} {
		if _, err := f.desk(t, operations.Request{Action: id, Arguments: []string{"main", "TELEGRAM_BOT_TOKEN=synthetic-secret"}}); err == nil {
			t.Errorf("%s accepted a secret as an argument", id)
		}
	}
	journal := filepath.Join(f.app.dataDir, "data", "operations")
	raw, err := exec.Command("grep", "-r", "synthetic-secret", journal).CombinedOutput()
	if len(raw) != 0 {
		t.Fatalf("the secret is in the journal (%v)", err)
	}
	if _, err := os.Stat(journal); err != nil {
		t.Fatal(err)
	}
}

// The command runs in a real shell.
func TestServerSettingsCommand(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "xraykeeper")
	files := map[string]string{
		".env": "XRAY_IMAGE=x\nXRAYKEEPER_AGENT_TOKEN=not-asked-for\nXRAYKEEPER_AGENT_HOST_PORT=19000\nXRAYKEEPER_TELEGRAM_OWNER_USER_ID=42\n",
		"xray/config.json": `{
  "dns": {"servers": ["192.0.2.53"]},
  "inbounds": [{"tag": "api"}]
}`,
		"monitoring/secrets/telegram_bot_token": "1:synthetic\n", "monitoring/secrets/telegram_admin_token": "",
	}
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte("#!/bin/sh\nshift; exec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	read := func() (string, error) {
		cmd := exec.Command("sh", "-c", strings.ReplaceAll(serverSettingsCommand(), deploy.RemoteDir, root))
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.Output()
		return string(out), err
	}
	out, err := read()
	if err != nil || strings.Contains(out, "not-asked-for") {
		t.Fatalf("%v\n%s", err, out)
	}
	values, err := parseServerSettings(out)
	if err != nil {
		t.Fatal(err)
	}
	sameSettings(t, values, map[string]string{setOwnerUserID: "42", setThreatDNS: "192.0.2.53", setBotToken: "1:synthetic"})
	if sum := util.SHA256Bytes([]byte(files["xray/config.json"])); !strings.Contains(out, "\nCONFIG_SHA256="+sum+"\n") {
		t.Fatalf("the sum of the configuration is not %s:\n%s", sum, out)
	}
	if err := os.Remove(filepath.Join(root, "xray", "config.json")); err != nil {
		t.Fatal(err)
	}
	if out, err := read(); err == nil {
		t.Fatalf("a missing configuration was not noticed:\n%s", out)
	}
}

// The agent listens on the port that its server was deployed with, whatever this terminal says.
func TestAgentCallsUseThePortOfTheServer(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"sudo": `case "$*" in *HOST_PORT*) echo 19100;; *) echo token;; esac`,
		"curl": `for a; do last=$a; done; printf '%s' "$last"`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+text+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(setAgentPort, "")
	a := &App{}
	cmd := exec.Command("sh", "-c", buildAgentHTTPCommand("GET", a.agentURL("/quota/status?email=a%40example.test"), nil))
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.Output()
	if err != nil || string(out) != "http://127.0.0.1:19100/quota/status?email=a%40example.test" {
		t.Fatalf("%q, %v", out, err)
	}
	if got := agentShellURL("http://127.0.0.1:19001/health"); got != "'http://127.0.0.1:19001/health'" {
		t.Fatalf("another service got the port of the agent: %s", got)
	}
}

func TestSettingsUnreadableWhenSSHFails(t *testing.T) {
	a := newTestAppWithServer(t, false)
	a.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		return ssh.Result{Stdout: plainSettingsAnswer}, errors.New("connection lost")
	}
	srv, err := a.store.GetServerByName(a.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv.LastDeployAt = &now
	if err := a.keepServerSettings(*srv); errtext.Code(err) != settingsUnreadable {
		t.Fatalf("err = %v", err)
	}
	// Saved settings need no answer.
	if err := a.store.SaveDeploySettings(context.Background(), srv.ID, local.DeploySettings{}); err != nil {
		t.Fatal(err)
	}
	if err := a.keepServerSettings(*srv); err != nil {
		t.Fatal(err)
	}
}

// TestASettingThatADeployRefusesDoesNotStopUserChanges: version 2.1 could write a value with &.
func TestASettingThatADeployRefusesDoesNotStopUserChanges(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.answers(strings.Replace(ownSettingsAnswer, "synthetic-password", "synthetic&password", 1))
	out, err := f.run(t, "user", "add", "--username", "newcomer")
	if err != nil && strings.Contains(err.Error(), "GRAFANA") {
		t.Errorf("%v\n%s", err, out)
	}
	if u, err := f.app.store.GetUser(t.Context(), f.main.ID, "newcomer"); err != nil || !u.Enabled {
		t.Errorf("the user was not saved: %v", err)
	}
	if f.commands(t, f.main, "config.json") == 0 {
		t.Error("the change did not reach the server")
	}
	want := []string{"the value of " + setGrafanaPassword, "`xraykeeper server set-settings main GRAFANA_ADMIN_PASSWORD`", "xraykeeper deploy main"}
	_, err = f.run(t, "deploy", "main")
	for _, part := range want {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("deploy: %v, want %q", err, part)
		}
		if !strings.Contains(out, part) {
			t.Errorf("the first reading does not warn of %q:\n%s", part, out)
		}
	}
	if err != nil && strings.Contains(err.Error()+out, "synthetic") {
		t.Error("the value was printed")
	}
	t.Setenv(setGrafanaPassword, "synthetic-new")
	if out, err := f.run(t, "server", "set-settings", "main", "GRAFANA_ADMIN_PASSWORD"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Setenv(setGrafanaPassword, "")
	if out, err := f.run(t, "deploy", "main"); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	// The rule of the deploy, which knows more kinds of space.
	if _, err := f.run(t, "server", "set-settings", "main", "GRAFANA_ADMIN_USER=a\u00a0b"); err == nil || !strings.Contains(err.Error(), setGrafanaUser) {
		t.Errorf("a value that the deploy refuses was saved: %v", err)
	}
}

// People write "1, 2". The shell of a server would take the 2 for a command.
func TestSpacesInAListOfASettingAreNoProblem(t *testing.T) {
	saved := func(f *updateFixture) map[string]string {
		t.Helper()
		settings, _, err := f.app.store.DeploySettings(f.app.ctx, f.main.ID)
		if err != nil {
			t.Fatal(err)
		}
		return settings.Values
	}
	deployed := func(f *updateFixture) {
		t.Helper()
		if out, err := f.run(t, "deploy", "main"); err != nil {
			t.Errorf("the next deploy: %v\n%s", err, out)
		}
		input, err := f.app.buildDeployInput(f.server(t, f.main.ID), nil, "", "")
		if err != nil || input.TelegramNotifyChatIDs != "1,2" || input.TelegramOwnerUserID != "2" {
			t.Errorf("chats %q, owner %q, %v", input.TelegramNotifyChatIDs, input.TelegramOwnerUserID, err)
		}
	}
	for name, args := range map[string][]string{
		"telegram-setup": {"server", "monitor", "telegram-setup", "main", "--token", "1:synthetic", "--notify-chat-ids", "1, 2", "--owner-user-id", " 2 ", "--test-notify=false"},
		"set-settings":   {"server", "set-settings", "main", "TELEGRAM_NOTIFY_CHAT_IDS=1, 2", "TELEGRAM_OWNER_USER_ID= 2 ", "TELEGRAM_API_FALLBACK_IPS=192.0.2.1, 192.0.2.2"},
	} {
		t.Run(name, func(t *testing.T) {
			clearSettingVariables(t)
			f := newUpdateFixture(t).installed()
			f.answers(ownSettingsAnswer)
			if out, err := f.run(t, args...); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if values := saved(f); values[setNotifyChatIDs] != "1,2" || values[setOwnerUserID] != "2" || strings.Contains(values[setAPIFallbackIPs], " ") {
				t.Errorf("saved %q, %q, %q", values[setNotifyChatIDs], values[setOwnerUserID], values[setAPIFallbackIPs])
			}
			deployed(f)
		})
	}
	t.Run("variables and values saved before", func(t *testing.T) {
		clearSettingVariables(t)
		f := newUpdateFixture(t).installed()
		if err := f.app.store.SaveDeploySettings(f.app.ctx, f.main.ID, local.DeploySettings{Values: map[string]string{setOwnerUserID: " 2 "}}); err != nil {
			t.Fatal(err)
		}
		t.Setenv(setNotifyChatIDs, "1, 2")
		t.Setenv(setAPIFallbackIPs, "192.0.2.1, 192.0.2.2")
		t.Setenv(setAgentPort, "19000;") // not a port, so the default is written
		deployed(f)
	})
}

// A setting that the deploy refuses stops the setup before the new token is saved.
func TestTelegramSetupChecksBeforeItSaves(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	if err := f.app.store.SaveDeploySettings(f.app.ctx, f.main.ID, local.DeploySettings{Values: map[string]string{setGrafanaPassword: "synthetic&password"}}); err != nil {
		t.Fatal(err)
	}
	setup := func() error {
		_, err := f.run(t, "server", "monitor", "telegram-setup", "main", "--token", "1:synthetic", "--owner-user-id", "7", "--notify-chat-ids", "7", "--test-notify=false")
		return err
	}
	err := setup()
	if err == nil || !strings.Contains(err.Error(), setGrafanaPassword) || strings.Contains(err.Error(), "of your terminal") {
		t.Errorf("%v", err)
	}
	settings, _, err := f.app.store.DeploySettings(f.app.ctx, f.main.ID)
	if err != nil || settings.Values[setBotToken] != "" {
		t.Errorf("the token is saved, %v", err)
	}
	// The IDs of this setup replace the ones that a deploy refuses.
	if err := f.app.store.SaveDeploySettings(f.app.ctx, f.main.ID, local.DeploySettings{Values: map[string]string{setNotifyChatIDs: "7;", setOwnerUserID: "7;"}}); err != nil {
		t.Fatal(err)
	}
	if err := setup(); err != nil {
		t.Error(err)
	}
}

func TestARefusedAgentTokenHasAWayOut(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	t.Setenv("XRAYKEEPER_AGENT_TOKEN", "synthetic&token")
	_, err := f.app.buildDeployInput(f.server(t, f.main.ID), nil, "", "")
	if err == nil || !strings.Contains(err.Error(), "XRAYKEEPER_AGENT_TOKEN") || !strings.Contains(err.Error(), "secrets/agent-token") || strings.Contains(err.Error(), "synthetic") {
		t.Error(err)
	}
}
