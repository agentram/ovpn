package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"
	"xraykeeper/internal/xraycfg"
)

// Names of the settings that the code reads one by one.
const (
	setSecurityProfile  = "XRAYKEEPER_SECURITY_PROFILE"
	setThreatDNS        = "XRAYKEEPER_THREAT_DNS_SERVERS"
	setLimitUpload      = "XRAYKEEPER_REALITY_LIMIT_FALLBACK_UPLOAD"
	setLimitDownload    = "XRAYKEEPER_REALITY_LIMIT_FALLBACK_DOWNLOAD"
	setDiagnostics      = "XRAYKEEPER_CONNECTION_DIAGNOSTICS"
	setAccessLog        = "XRAYKEEPER_XRAY_ACCESS_LOG"
	setAccessLogMax     = "XRAYKEEPER_XRAY_ACCESS_LOG_MAX_BYTES"
	setAgentPort        = "XRAYKEEPER_AGENT_HOST_PORT"
	setBotPort          = "XRAYKEEPER_TELEGRAM_BOT_HOST_PORT"
	setAgentCertFile    = "XRAYKEEPER_AGENT_CERT_FILE"
	setCertPath         = "XRAYKEEPER_CERT_FULLCHAIN_PATH"
	setNotifyChatIDs    = "XRAYKEEPER_TELEGRAM_NOTIFY_CHAT_IDS"
	setOwnerUserID      = "XRAYKEEPER_TELEGRAM_OWNER_USER_ID"
	setClientsPDF       = "XRAYKEEPER_TELEGRAM_CLIENTS_PDF_PATH"
	setClientsRUPDF     = "XRAYKEEPER_TELEGRAM_CLIENTS_RU_PDF_PATH"
	setAPIFallbackIPs   = "XRAYKEEPER_TELEGRAM_API_FALLBACK_IPS"
	setBotToken         = "XRAYKEEPER_TELEGRAM_BOT_TOKEN"
	setAdminToken       = "XRAYKEEPER_TELEGRAM_ADMIN_TOKEN"
	setGrafanaUser      = "XRAYKEEPER_GRAFANA_ADMIN_USER"
	setGrafanaPassword  = "XRAYKEEPER_GRAFANA_ADMIN_PASSWORD"
	setGrafanaPort      = "XRAYKEEPER_GRAFANA_PORT"
	setHAProxyImage     = "XRAYKEEPER_HAPROXY_IMAGE"
	setBotImage         = "XRAYKEEPER_TELEGRAM_BOT_IMAGE"
	setPrometheusImage  = "XRAYKEEPER_PROMETHEUS_IMAGE"
	setAlertmanagerImg  = "XRAYKEEPER_ALERTMANAGER_IMAGE"
	setGrafanaImage     = "XRAYKEEPER_GRAFANA_IMAGE"
	setNodeExporterImg  = "XRAYKEEPER_NODE_EXPORTER_IMAGE"
	setCAdvisorImage    = "XRAYKEEPER_CADVISOR_IMAGE"
	settingPrefix       = "XRAYKEEPER_"
	limitAfterBytes     = "_AFTER_BYTES"
	limitBytesPerSec    = "_BYTES_PER_SEC"
	limitBurstPerSec    = "_BURST_BYTES_PER_SEC"
	settingsReadTimeout = 25 * time.Second
)

// deploySetting is one setting of a deploy that is not part of the server record. Its name is also
// the variable that replaces it for one command.
type deploySetting struct {
	name, fallback string
	// remote is the name in the .env of the server; empty when the server keeps it elsewhere.
	remote string
	secret bool
	// earlier are the default images of releases that did not save settings.
	earlier string
}

var deploySettingList = []deploySetting{
	{name: setSecurityProfile, fallback: xraycfg.SecurityProfileMinimal},
	{name: setThreatDNS, fallback: "9.9.9.9,149.112.112.112"},
	{name: setLimitUpload + limitAfterBytes}, {name: setLimitUpload + limitBytesPerSec}, {name: setLimitUpload + limitBurstPerSec},
	{name: setLimitDownload + limitAfterBytes}, {name: setLimitDownload + limitBytesPerSec}, {name: setLimitDownload + limitBurstPerSec},
	{name: setDiagnostics, fallback: "basic", remote: setDiagnostics},
	{name: setAccessLog, fallback: "/var/log/xraykeeper/xray-access.log", remote: setAccessLog},
	{name: setAccessLogMax, fallback: "31457280", remote: setAccessLogMax},
	{name: setAgentPort, fallback: "19000", remote: setAgentPort},
	{name: setBotPort, fallback: "19001", remote: setBotPort},
	{name: setAgentCertFile, fallback: "/tmp/xraykeeper-agent-cert.pem", remote: setAgentCertFile},
	{name: setCertPath, fallback: "/dev/null", remote: setCertPath},
	{name: setNotifyChatIDs, remote: setNotifyChatIDs},
	{name: setOwnerUserID, remote: setOwnerUserID},
	{name: setClientsPDF, fallback: "/opt/xraykeeper-telegram-bot/assets/clients.pdf", remote: setClientsPDF},
	{name: setClientsRUPDF, fallback: "/opt/xraykeeper-telegram-bot/assets/clients-ru.pdf", remote: setClientsRUPDF},
	{name: setAPIFallbackIPs, fallback: "149.154.167.220", remote: setAPIFallbackIPs},
	{name: setBotToken, secret: true},
	{name: setAdminToken, secret: true},
	{name: setGrafanaUser, fallback: "xraykeeper", remote: "GRAFANA_ADMIN_USER"},
	{name: setGrafanaPassword, fallback: "change-me-now", remote: "GRAFANA_ADMIN_PASSWORD", secret: true},
	{name: setGrafanaPort, fallback: "3000", remote: "GRAFANA_PORT"},
	{name: setHAProxyImage, fallback: defaults.DefaultHAProxyImage, remote: "HAPROXY_IMAGE", earlier: "haproxy:3.2.29-alpine3.25"},
	{name: setBotImage, fallback: defaults.DefaultTelegramBotImage, remote: setBotImage, earlier: "alpine:3.25.1"},
	{name: setPrometheusImage, fallback: defaults.DefaultPrometheusImage, remote: "PROMETHEUS_IMAGE", earlier: "prom/prometheus:v3.17.0"},
	{name: setAlertmanagerImg, fallback: defaults.DefaultAlertmanagerImage, remote: "ALERTMANAGER_IMAGE", earlier: "prom/alertmanager:v0.35.1"},
	{name: setGrafanaImage, fallback: defaults.DefaultGrafanaImage, remote: "GRAFANA_IMAGE", earlier: "grafana/grafana:12.4.18"},
	{name: setNodeExporterImg, fallback: defaults.DefaultNodeExporterImage, remote: "NODE_EXPORTER_IMAGE", earlier: "prom/node-exporter:v1.13.1"},
	{name: setCAdvisorImage, fallback: defaults.DefaultCAdvisorImage, remote: "CADVISOR_IMAGE", earlier: "ghcr.io/google/cadvisor:0.61.1"},
}

// findSetting accepts the name with or without XRAYKEEPER_.
func findSetting(name string) (deploySetting, bool) {
	name = strings.ToUpper(strings.TrimSpace(name))
	if !strings.HasPrefix(name, settingPrefix) {
		name = settingPrefix + name
	}
	i := slices.IndexFunc(deploySettingList, func(s deploySetting) bool { return s.name == name })
	if i < 0 {
		return deploySetting{}, false
	}
	return deploySettingList[i], true
}

// show returns the value for a person. A secret is only "set" or "not set".
func (s deploySetting) show(value string) string {
	switch {
	case s.secret && (value == "" || value == s.fallback):
		return "not set"
	case s.secret:
		return "set"
	case value == "":
		return "not set"
	}
	return value
}

// deploySettings are the settings of one server: what the workspace saved, and the variables of
// this terminal, which count for this command only.
type deploySettings struct {
	saved    map[string]string
	terminal map[string]string
	recorded bool     // the workspace knows the settings of this server
	pending  []string // names of saved values that were not deployed yet
}

// terminalSettings reads the variables of this terminal.
func terminalSettings() map[string]string {
	out := map[string]string{}
	for _, s := range deploySettingList {
		if value, ok := envWithFileOverride(s.name); ok {
			out[s.name] = cleanSetting(s.name, value)
		}
	}
	return out
}

// cleanSetting returns a value as the deploy writes it: people put spaces around it and after the
// commas of a list, and the shell of a server would take the rest for a command.
func cleanSetting(name, value string) string {
	value = strings.TrimSpace(value)
	switch name {
	case setNotifyChatIDs, setOwnerUserID:
		if ids, err := parseTelegramIDsOrdered(value); err == nil {
			list := make([]string, 0, len(ids))
			for _, id := range ids {
				list = append(list, strconv.FormatInt(id, 10))
			}
			return strings.Join(list, ",")
		}
	case setThreatDNS, setAPIFallbackIPs:
		return strings.Join(util.ParseCSV(value), ",")
	}
	return value
}

func (s deploySettings) get(name string) string {
	// Only telegram-setup reads the variable of the bot token.
	if value := s.terminal[name]; value != "" && name != setBotToken {
		return value
	}
	if value := cleanSetting(name, s.saved[name]); value != "" {
		return value
	}
	setting, _ := findSetting(name)
	return setting.fallback
}

// onlyNow lists the variables of this terminal that replace a saved value.
func (s deploySettings) onlyNow() []string {
	var out []string
	saved := deploySettings{saved: s.saved}
	for _, setting := range deploySettingList {
		if value := s.terminal[setting.name]; value != "" && setting.name != setBotToken && value != saved.get(setting.name) {
			out = append(out, setting.name)
		}
	}
	return out
}

// stillPending lists the saved values that a deploy with these settings does not bring to the
// server, because a variable of this terminal replaced them.
func (s deploySettings) stillPending() []string {
	now := s.onlyNow()
	return slices.DeleteFunc(slices.Clone(s.pending), func(name string) bool { return !slices.Contains(now, name) })
}

func (s deploySettings) port(name string) string {
	raw := s.get(name)
	if port, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && port > 0 && port <= 65535 {
		return strconv.Itoa(port)
	}
	setting, _ := findSetting(name)
	return setting.fallback
}

func (s deploySettings) accessLogPath() string {
	return deploy.AccessLogPath(s.get(setDiagnostics), s.get(setAccessLog))
}

// check refuses values that a deploy could not use.
func (s deploySettings) check() error {
	if _, err := s.securityProfile(); err != nil {
		return err
	}
	if _, err := s.threatDNSServers(); err != nil {
		return err
	}
	if _, _, err := s.fallbackRateLimits(); err != nil {
		return err
	}
	if _, _, err := normalizeTelegramDeployIDs(s.get(setNotifyChatIDs), s.get(setOwnerUserID)); err != nil {
		return err
	}
	if mode := strings.ToLower(s.get(setDiagnostics)); !slices.Contains([]string{"off", "basic", "debug"}, mode) {
		return fmt.Errorf("%s must be \"basic\", \"debug\" or \"off\"", setDiagnostics)
	}
	for _, name := range []string{setAgentPort, setBotPort, setGrafanaPort} {
		if port, err := strconv.Atoi(s.get(name)); err != nil || port <= 0 || port > 65535 {
			return fmt.Errorf("%s must be a port number", name)
		}
	}
	return nil
}

// checkSettingText refuses characters that the shell of the server would read in its .env.
func checkSettingText(name, value string) error {
	if strings.ContainsFunc(value, func(r rune) bool { return r < ' ' || r == 0x7f || strings.ContainsRune(" '\"`$\\;&|<>()#", r) }) {
		return fmt.Errorf("the value of %s has a character that cannot be used: spaces, quotes and any of $ ` \\ ; & | < > ( ) #", name)
	}
	return deploy.CheckEnvValue(name, value)
}

// checkEnv refuses values that the deploy would not write into the .env of the server. A server of
// version 2.1 can have such a value, and this workspace read it there.
func (s deploySettings) checkEnv(server string) error {
	for _, setting := range deploySettingList {
		if setting.remote == "" {
			continue
		}
		value := s.get(setting.name)
		if setting.name == setAgentPort || setting.name == setBotPort {
			value = s.port(setting.name)
		}
		err := deploy.CheckEnvValue(setting.name, value)
		if err == nil {
			continue
		}
		name := strings.TrimPrefix(setting.name, settingPrefix)
		how := fmt.Sprintf("`xraykeeper server set-settings %s %s=<value>`", server, name)
		if setting.secret {
			how = fmt.Sprintf("the variable %s in this terminal and `xraykeeper server set-settings %s %s`", setting.name, server, name)
		}
		if s.terminal[setting.name] != "" {
			return fmt.Errorf("%w; correct this variable of your terminal", err)
		}
		return fmt.Errorf("%w; nothing was changed on the server. Set another value with %s, then run `xraykeeper deploy %s`", err, how, server)
	}
	return nil
}

// changedOnly drops the values that are the defaults, so a later release can change them.
func changedOnly(values map[string]string) map[string]string {
	out := map[string]string{}
	for name, value := range values {
		if setting, ok := findSetting(name); ok && value != "" && value != setting.fallback {
			out[name] = value
		}
	}
	return out
}

// settingsOf returns the settings of a server as this command uses them. It asks only the
// workspace; keepServerSettings brings the ones of a server from before 2.2.0 there.
func (a *App) settingsOf(srv model.Server) (deploySettings, error) {
	out := deploySettings{}
	if a.bundleDir == "" {
		out.terminal = terminalSettings()
	}
	if read, ok := a.readSettings[srv.ID]; ok {
		out.saved = read
		return out, nil
	}
	if a.store == nil {
		return out, nil
	}
	saved, recorded, err := a.store.DeploySettings(a.ctx, srv.ID)
	if err != nil {
		return out, err
	}
	out.saved, out.recorded, out.pending = saved.Values, recorded, saved.Pending
	return out, nil
}

// settingsUnreadable is the stable code for a server whose settings are neither saved here nor
// readable there.
const settingsUnreadable = "SETTINGS_UNREADABLE"

// keepServerSettings saves the settings of a server that was deployed before the workspace kept
// them. It reads them from the server, so the next change cannot drop the Telegram bot, the
// security profile or an image that somebody chose with a variable. It stops when they cannot be read.
func (a *App) keepServerSettings(srv model.Server) error {
	if srv.LastDeployAt == nil || a.offlineSSH {
		return nil
	}
	settings, err := a.settingsOf(srv)
	if err != nil || settings.recorded || a.readSettings[srv.ID] != nil {
		return err
	}
	values, doubt, err := a.readServerSettings(a.newReader(), srv)
	if err != nil {
		return err
	}
	if doubt != "" {
		a.warn(srv.Name, "%s", doubt)
	}
	if a.dryRun {
		a.rememberSettings(srv, values)
		return nil
	}
	if err := a.store.SaveDeploySettings(a.ctx, srv.ID, local.DeploySettings{Values: values}); err != nil {
		return fmt.Errorf("save the settings of %s: %w", srv.Name, err)
	}
	if len(values) > 0 {
		a.say(srv.Name, "its settings are saved in the workspace now: %s", strings.Join(sortedKeys(values), ", "))
	}
	return nil
}

// newReader is a runner for commands that change nothing, so a preview may use it.
func (a *App) newReader() *ssh.Runner {
	return &ssh.Runner{DryRun: a.offlineSSH, Logger: a.log()}
}

func (a *App) rememberSettings(srv model.Server, values map[string]string) {
	if a.readSettings == nil {
		a.readSettings = map[int64]map[string]string{}
	}
	a.readSettings[srv.ID] = values
}

// serverSettingsCommand prints the lines of .env that hold settings, the tokens of the bot and the
// Xray configuration. The marker at the end proves that the answer is complete.
func serverSettingsCommand() string {
	var names []string
	for _, s := range deploySettingList {
		if s.remote != "" {
			names = append(names, s.remote)
		}
	}
	return fmt.Sprintf(`set -eu
d=%s
env=$(sudo -n cat "$d/.env")
config=$(sudo -n cat "$d/xray/config.json")
sum=$(sudo -n sha256sum "$d/xray/config.json")
token() { if sudo -n test -s "$d/monitoring/secrets/$1"; then sudo -n head -n 1 "$d/monitoring/secrets/$1"; fi; }
bot=$(token telegram_bot_token)
admin=$(token telegram_admin_token)
printf '%%s\n' "$env" | grep -E '^(%s)=' || true
printf 'BOT_TOKEN=%%s\nADMIN_TOKEN=%%s\nCONFIG_SHA256=%%s\nCONFIG\n%%s\n%s\n' "$bot" "$admin" "${sum%%%% *}" "$config"`, deploy.RemoteDir, strings.Join(names, "|"), serverSettingsEnd)
}

const serverSettingsEnd = "XRAYKEEPER_SETTINGS_END"

// readServerSettings reads from the server what its last deploy used. It returns only the values
// that differ from the defaults, and the reason when they need a look of the operator.
func (a *App) readServerSettings(runner *ssh.Runner, srv model.Server) (values map[string]string, doubt string, err error) {
	// The answer has the user IDs and the short IDs, which no log may show.
	runner.HideOutput = true
	res, err := a.execRemote(runner, sshFromServer(srv), settingsReadTimeout, serverSettingsCommand())
	if err == nil {
		if values, err = parseServerSettings(res.Stdout); err == nil {
			doubt, err = a.doubtServerSettings(srv, res.Stdout, values)
			if bad := (deploySettings{saved: values}).checkEnv(srv.Name); err == nil && bad != nil {
				doubt = strings.TrimPrefix(doubt+"\nwarning: the next deploy will stop: "+bad.Error(), "\n")
			}
			return values, doubt, err
		}
	}
	return nil, "", &detailedError{code: settingsUnreadable, detail: fmt.Errorf(
		"the settings of %s (Telegram bot, security profile, diagnostics, images) are not saved in this workspace yet, and they could not be read from the server: %w; nothing was changed, because the next deploy would drop them", srv.Name, err)}
}

// configSettings are the settings that the server keeps only in its Xray configuration.
var configSettings = []string{
	setSecurityProfile, setThreatDNS,
	setLimitUpload + limitAfterBytes, setLimitUpload + limitBytesPerSec, setLimitUpload + limitBurstPerSec,
	setLimitDownload + limitAfterBytes, setLimitDownload + limitBytesPerSec, setLimitDownload + limitBurstPerSec,
}

// doubtServerSettings compares the Xray configuration that was read with the one of the last deploy.
// Version 2.1 wrote the file again at every user change with the variables of its own terminal, and
// Xray did not restart: it can run other values than the file has.
func (a *App) doubtServerSettings(srv model.Server, answer string, values map[string]string) (string, error) {
	revision, err := a.store.LatestDeployRevision(a.ctx, srv.ID)
	if err != nil || revision == nil || revision.ConfigHash == "" {
		return "", err
	}
	_, sum, _ := strings.Cut(answer, "\nCONFIG_SHA256=")
	sum, _, _ = strings.Cut(sum, "\n")
	if sum == "" || sum == revision.ConfigHash {
		return "", nil
	}
	read := deploySettings{saved: values}
	var list []string
	for _, name := range configSettings {
		if value := read.get(name); value != "" {
			list = append(list, strings.TrimPrefix(name, settingPrefix)+"="+value)
		}
	}
	return fmt.Sprintf("warning: the Xray configuration on the server was written again after its last deploy, for example by a user change of version 2.1, and Xray can run other values than it has. Read there: %s. If one of them is wrong, set it with `xraykeeper server set-settings %s NAME=value` and run `xraykeeper deploy %s`", strings.Join(list, " "), srv.Name, srv.Name), nil
}

func parseServerSettings(raw string) (map[string]string, error) {
	head, rest, ok := strings.Cut(raw, "\nCONFIG\n")
	config, _, end := strings.Cut(rest, "\n"+serverSettingsEnd)
	if !ok || !end {
		return nil, errors.New("the answer of the server is not complete")
	}
	found := map[string]string{}
	for _, line := range strings.Split(head, "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			found[name] = strings.TrimSpace(value)
		}
	}
	if found["XRAYKEEPER_AGENT_HOST_PORT"] == "" {
		return nil, errors.New("its file .env is damaged")
	}
	return settingsFrom(found, []byte(config))
}

// settingsFrom finds the settings in the variables of the .env of a server, together with BOT_TOKEN and
// ADMIN_TOKEN, and in its Xray configuration.
func settingsFrom(found map[string]string, config []byte) (map[string]string, error) {
	values := map[string]string{setBotToken: found["BOT_TOKEN"], setAdminToken: found["ADMIN_TOKEN"]}
	for _, s := range deploySettingList {
		// A default image is not a choice, and must follow the next release.
		if value := found[s.remote]; s.remote != "" && value != s.earlier {
			values[s.name] = value
		}
	}
	type limit struct {
		After int64 `json:"afterBytes"`
		Speed int64 `json:"bytesPerSec"`
		Burst int64 `json:"burstBytesPerSec"`
	}
	var parsed struct {
		DNS *struct {
			Servers []string `json:"servers"`
		} `json:"dns"`
		Inbounds []struct {
			Stream struct {
				Reality struct {
					Upload   *limit `json:"limitFallbackUpload"`
					Download *limit `json:"limitFallbackDownload"`
				} `json:"realitySettings"`
			} `json:"streamSettings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(config, &parsed); err != nil || len(parsed.Inbounds) == 0 {
		return nil, errors.New("its Xray configuration is damaged")
	}
	// Only the minimal profile writes a dns section.
	if parsed.DNS == nil {
		values[setSecurityProfile] = xraycfg.SecurityProfileOff
	} else {
		values[setThreatDNS] = strings.Join(parsed.DNS.Servers, ",")
	}
	for _, inbound := range parsed.Inbounds {
		for prefix, l := range map[string]*limit{setLimitUpload: inbound.Stream.Reality.Upload, setLimitDownload: inbound.Stream.Reality.Download} {
			if l != nil {
				values[prefix+limitAfterBytes] = strconv.FormatInt(l.After, 10)
				values[prefix+limitBytesPerSec] = strconv.FormatInt(l.Speed, 10)
				values[prefix+limitBurstPerSec] = strconv.FormatInt(l.Burst, 10)
			}
		}
	}
	return changedOnly(values), nil
}

// recordFirstSettings keeps the variables of the terminal that installed a server: they are its
// settings from now on.
func (a *App) recordFirstSettings(srv model.Server) error {
	settings, err := a.settingsOf(srv)
	if err != nil || settings.recorded {
		return err
	}
	delete(settings.terminal, setBotToken) // only telegram-setup installs it
	return a.saveSettings(srv, settings.terminal, false)
}

// saveSettings adds values to the saved settings of a server; an empty value removes one.
func (a *App) saveSettings(srv model.Server, values map[string]string, pending bool) error {
	settings, err := a.settingsOf(srv)
	if err != nil {
		return err
	}
	merged := maps.Clone(settings.saved)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, values)
	merged = changedOnly(merged)
	waiting := slices.Clone(settings.pending)
	for _, s := range deploySettingList {
		if pending && merged[s.name] != settings.saved[s.name] && !slices.Contains(waiting, s.name) {
			waiting = append(waiting, s.name)
		}
	}
	return a.store.SaveDeploySettings(a.ctx, srv.ID, local.DeploySettings{Values: merged, Pending: waiting})
}

// printSettings shows the settings that a deploy uses. Defaults are not listed.
func (a *App) printSettings(srv model.Server, settings deploySettings) {
	fmt.Fprintf(a.output(), "settings of %s:\n", srv.Name)
	now, listed := settings.onlyNow(), false
	for _, s := range deploySettingList {
		value, note := settings.get(s.name), ""
		if slices.Contains(now, s.name) {
			note = " (from this terminal, for this command only)"
		}
		if value == s.fallback && note == "" {
			continue
		}
		listed = true
		fmt.Fprintf(a.output(), "  %s=%s%s\n", s.name, s.show(value), note)
	}
	if listed {
		fmt.Fprintln(a.output(), "  everything else has its default value")
	} else {
		fmt.Fprintln(a.output(), "  all have their default values")
	}
}

// noteTerminalSettings says which variables of this terminal the next deploy will not have.
func (a *App) noteTerminalSettings(srv model.Server, settings deploySettings) {
	if now := settings.onlyNow(); len(now) > 0 && settings.recorded {
		fmt.Fprintf(a.output(), "note: %s from this terminal: for this deploy only. To keep: `xraykeeper server set-settings %s %s`\n", strings.Join(now, ", "), srv.Name, strings.Join(now, " "))
	}
}
