package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

// profilePort is a port that the managed firewall does not open by itself.
type profilePort struct {
	label   string
	number  int
	network string // tcp or udp
}

// checkedProfilePorts lists the ports of the enabled profiles that doctor looks at.
func checkedProfilePorts(srv model.Server) []profilePort {
	var ports []profilePort
	for _, name := range srv.NormalizedEnabledProfiles() {
		profile, _ := model.LookupTransportProfile(name)
		port := profilePort{label: profile.Label, number: srv.TransportProfilePort(name), network: profile.Network()}
		switch {
		case port.number == 443 && port.network == "tcp", name == model.TransportProfilePlainXHTTP:
			continue
		case name == model.TransportProfileVLESSEncXHTTP:
			port.label = "VLESS Encryption"
		}
		ports = append(ports, port)
	}
	return ports
}

// portState asks the server whether something listens on a port and what the managed ufw does with it.
func (a *App) portState(runner *ssh.Runner, cfg ssh.Config, port profilePort) (map[string]string, error) {
	res, err := a.execRemote(runner, cfg, 15*time.Second, strings.Join([]string{
		"set -u",
		fmt.Sprintf("if sudo -n ss -ln%sH 2>/dev/null | grep -Eq '[:.]%d[[:space:]]'; then echo PORT_LISTEN=1; else echo PORT_LISTEN=0; fi", port.network[:1], port.number),
		"if ! command -v ufw >/dev/null 2>&1; then echo PORT_UFW=unmanaged",
		"elif sudo -n ufw status 2>/dev/null | head -n1 | grep -qi inactive; then echo PORT_UFW=inactive",
		fmt.Sprintf("elif sudo -n ufw status 2>/dev/null | grep -Eq '^%d(/%s)?[[:space:]]+ALLOW'; then echo PORT_UFW=allowed", port.number, port.network),
		"else echo PORT_UFW=blocked; fi",
	}, "; "))
	return doctor.ParseKV(res.Stdout), err
}

func (a *App) checkProfilePort(runner *ssh.Runner, cfg ssh.Config, port profilePort) doctor.Check {
	name, public := port.label+" profile port", fmt.Sprintf("%s/%d", strings.ToUpper(port.network), port.number)
	variable := "xraykeeper_firewall_extra_" + port.network + "_ports"
	kv, err := a.portState(runner, cfg, port)
	if err != nil {
		return doctor.Check{
			Name:    name,
			Status:  doctor.StatusWarn,
			Message: "could not verify the listener and firewall of the profile",
			Details: []string{err.Error()},
			Hint:    fmt.Sprintf("Verify %s manually, add it to `%s`, then run Ansible and `xraykeeper deploy <server>`.", public, variable),
		}
	}

	listening := kv["PORT_LISTEN"] == "1"
	ufwState := kvOr(kv, "PORT_UFW", "unknown")
	check := doctor.Check{
		Name:    name,
		Status:  doctor.StatusPass,
		Message: public + " is listening and is not blocked by managed UFW",
		Details: []string{
			"listen=" + kvOr(kv, "PORT_LISTEN", "0"),
			"ufw=" + ufwState,
		},
	}
	if !listening {
		check.Status = doctor.StatusWarn
		check.Message = fmt.Sprintf("the enabled %s profile is not listening on %s", port.label, public)
		check.Hint = "Run `xraykeeper deploy <server>` and inspect Xray config/logs before issuing client links."
		return check
	}
	if ufwState == "blocked" || ufwState == "unknown" {
		check.Status = doctor.StatusWarn
		check.Message = public + " is listening but managed UFW does not allow it"
		check.Hint = fmt.Sprintf("Add %d to `%s`, apply the Ansible security role, then rerun `xraykeeper doctor <server>`.", port.number, variable)
	}
	return check
}

// checkAgentHealth verifies that xraykeeper-agent is reachable and that its Xray API checks pass.
func (a *App) checkAgentHealth(runner *ssh.Runner, cfg ssh.Config, srv model.Server) doctor.Check {
	agentBaseURL := a.agentBaseURL()
	check := doctor.Check{
		Name:    "Xray API and xraykeeper-agent health",
		Status:  doctor.StatusPass,
		Message: "xraykeeper-agent is reachable and API checks passed",
	}
	healthBody, err := a.fetchRemoteAgent(srv, "GET", a.agentURL("/health"), nil)
	if err != nil {
		check.Status = doctor.StatusFail
		check.Message = "xraykeeper-agent health endpoint is not reachable"
		check.Details = []string{err.Error()}
		check.Hint = fmt.Sprintf("Check `xraykeeper-agent` container logs and ensure the service is running on %s.", agentBaseURL)
		return check
	}
	var health agentHealth
	if err := json.Unmarshal(healthBody, &health); err != nil {
		check.Status = doctor.StatusWarn
		check.Message = "health endpoint returned non-JSON response"
		check.Details = []string{string(healthBody)}
		check.Hint = "Ensure xraykeeper-agent is up-to-date and healthy."
		return check
	}
	check.Details = append(check.Details, "xray_api="+health.XrayAPI)
	if health.DBPath != "" {
		check.Details = append(check.Details, "db_path="+health.DBPath)
	}
	if health.LastCollectAt != "" {
		check.Details = append(check.Details, "last_collect_at="+health.LastCollectAt)
	}
	if health.LastResetAt != "" {
		check.Details = append(check.Details, "last_reset_at="+health.LastResetAt)
	}
	if health.XrayAPIReachable != nil && !*health.XrayAPIReachable {
		check.Status = doctor.StatusFail
		check.Message = "xraykeeper-agent is up, but xray API is unreachable"
		check.Hint = "Check xray container health and API config binding."
	}

	statsBody, statsErr := a.fetchRemoteAgent(srv, "GET", a.agentURL("/stats/total"), nil)
	if statsErr != nil {
		if check.Status != doctor.StatusFail {
			check.Status = doctor.StatusWarn
			check.Message = "agent health is reachable, but stats endpoint failed"
		}
		check.Details = append(check.Details, "stats_error="+statsErr.Error())
		if check.Hint == "" {
			check.Hint = "Verify agent DB permissions and xray stats collection."
		}
	} else {
		check.Details = append(check.Details, fmt.Sprintf("stats_total_bytes=%d", len(statsBody)))
	}

	// Authenticate the probe the same way real agent calls do (token sourced from the host .env),
	// so a token-protected runtime route answers with 405 (GET on a POST-only endpoint) rather
	// than 401. A bare unauthenticated probe would otherwise look unhealthy.
	runtimeProbeCmd := agentTokenPrelude() + fmt.Sprintf("curl -sS -o /dev/null -w '%%{http_code}' -H \"Authorization: Bearer ${XRAYKEEPER_AGENT_TOKEN}\" %s", agentShellURL(a.agentURL("/runtime/user/add")))
	runtimeRes, runtimeErr := a.execRemote(runner, cfg, 10*time.Second, runtimeProbeCmd)
	if runtimeErr != nil {
		if check.Status == doctor.StatusPass {
			check.Status = doctor.StatusWarn
			check.Message = "runtime route probe failed"
			check.Hint = "Check xraykeeper-agent runtime handlers."
		}
		check.Details = append(check.Details, "runtime_probe_error="+runtimeErr.Error())
	} else {
		code := strings.TrimSpace(runtimeRes.Stdout)
		check.Details = append(check.Details, "runtime_probe="+code)
		// 405 is the expected liveness signal (GET on a POST-only route); 401 still proves the
		// agent is up and the route is protected, so both count as healthy.
		if code != "405" && code != "200" && code != "204" && code != "401" {
			if check.Status == doctor.StatusPass {
				check.Status = doctor.StatusWarn
				check.Message = "runtime endpoint returned unexpected status"
				check.Hint = "Check xraykeeper-agent runtime route behavior and logs."
			}
		}
	}

	return check
}

// checkDisk verifies that disk usage on the host stays within safe thresholds.
func (a *App) checkDisk(runner *ssh.Runner, cfg ssh.Config) doctor.Check {
	cmd := buildDoctorDiskCommand()
	res, err := a.execRemote(runner, cfg, 25*time.Second, cmd)
	if err != nil {
		return doctor.Check{
			Name:    "Disk and filesystem health",
			Status:  doctor.StatusWarn,
			Message: "disk checks could not be completed",
			Details: []string{err.Error()},
			Hint:    "Check free space manually (`df -h`) and verify docker storage.",
		}
	}
	lines := strings.Split(res.Stdout, "\n")
	kv := doctor.ParseKV(res.Stdout)
	status := doctor.StatusPass
	message := "disk usage is within safe thresholds"
	var details []string
	hint := ""
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "DF=") {
			continue
		}
		val := strings.TrimPrefix(line, "DF=")
		parts := strings.Split(val, ",")
		if len(parts) != 5 {
			continue
		}
		path := parts[0]
		usedPctRaw := strings.TrimSuffix(parts[4], "%")
		usedPct, _ := strconv.Atoi(usedPctRaw)
		details = append(details, fmt.Sprintf("%s used=%d%% avail_kb=%s", path, usedPct, parts[3]))
		switch {
		case usedPct >= 95:
			status = doctor.StatusFail
			message = "critical disk pressure detected"
			hint = "Free disk space under /var/lib/docker and /opt/xraykeeper before restarting services."
		case usedPct >= 85:
			if status != doctor.StatusFail {
				status = doctor.StatusWarn
				message = "disk usage is high"
			}
			if hint == "" {
				hint = "Plan cleanup of Docker images/logs and old backups."
			}
		}
	}
	if dbPath := strings.TrimSpace(kv["AGENT_DB_PATH"]); dbPath != "" {
		details = append(details, "agent_db="+dbPath)
		if kv["AGENT_DB_EXISTS"] != "1" {
			if status == doctor.StatusPass {
				status = doctor.StatusWarn
				message = "agent stats database is missing"
			}
			if hint == "" {
				hint = "Check xraykeeper-agent volume mount and permissions."
			}
		}
	}
	if kv["BACKUP_DIR"] != "1" {
		if status == doctor.StatusPass {
			status = doctor.StatusWarn
			message = "backup directory is missing"
		}
		if hint == "" {
			hint = "Create /opt/xraykeeper-backups to keep remote backup flow operational."
		}
	}
	if len(details) == 0 {
		details = []string{"no filesystem metrics returned by remote host"}
	}
	return doctor.Check{
		Name:    "Disk and filesystem health",
		Status:  status,
		Message: message,
		Details: details,
		Hint:    hint,
	}
}

// buildDoctorDiskCommand renders the shell command that reports root filesystem usage.
func buildDoctorDiskCommand() string {
	cmd := strings.Join([]string{
		"set -u",
		"for p in / /var /opt/xraykeeper /var/lib/docker; do",
		"  if [ -d \"$p\" ]; then",
		"    df -Pk \"$p\" | awk -v path=\"$p\" 'NR==2{printf \"DF=%s,%s,%s,%s,%s\\n\", path,$2,$3,$4,$5}'",
		"  fi",
		"done",
		fmt.Sprintf("if [ -d %s ]; then echo BACKUP_DIR=1; else echo BACKUP_DIR=0; fi", shellQuote(deploy.RemoteBackupDir)),
		"if sudo -n docker inspect xraykeeper-agent >/dev/null 2>&1; then",
		"  SRC=$(sudo -n docker inspect xraykeeper-agent --format '{{range .Mounts}}{{if eq .Destination \"/var/lib/xraykeeper-agent\"}}{{.Source}}{{end}}{{end}}' 2>/dev/null || true)",
		"  if [ -n \"$SRC\" ]; then",
		"    echo AGENT_DB_PATH=$SRC/stats.db",
		"    if sudo -n test -f \"$SRC/stats.db\"; then echo AGENT_DB_EXISTS=1; else echo AGENT_DB_EXISTS=0; fi",
		"  fi",
		"fi",
	}, "\n")
	return cmd
}

// collectDoctorLogs fetches recent logs for each runtime service, keyed by service name.
func (a *App) collectDoctorLogs(srv model.Server, tail int) map[string]string {
	services := []string{"xray", "xraykeeper-agent"}
	if srv.IsProxy() {
		services = append(services, "haproxy")
	}
	out := map[string]string{}
	runner := a.newRunner("doctor.logs")
	cfg := sshFromServer(srv)
	for _, svc := range services {
		serviceArg, err := validateComposeService(svc)
		if err != nil {
			continue
		}
		cmd := withRemoteTimeout(15, fmt.Sprintf("set -e; cd %s; sudo -n docker compose --env-file .env -f docker-compose.yml logs --tail %d%s 2>&1", deploy.RemoteDir, tail, serviceArg))
		res, runErr := a.execRemote(runner, cfg, 30*time.Second, cmd)
		if runErr != nil {
			out[svc] = "failed to fetch logs: " + runErr.Error()
			continue
		}
		text := strings.TrimSpace(res.Stdout)
		if text == "" {
			text = "(no log lines)"
		}
		out[svc] = text
	}
	return out
}

// addRemoteSkips records skipped entries for the remote checks when SSH connectivity is unavailable.
func addRemoteSkips(report *doctor.Report, includeSSH bool) {
	names := []string{
		"Sudo and permissions",
		"Docker and Compose availability",
		filesCheckName,
		composeCheckName,
		"Xray config validation",
		"Xray API and xraykeeper-agent health",
		"Disk and filesystem health",
		versionsCheckName,
	}
	if includeSSH {
		names = append([]string{"SSH connectivity"}, names...)
	}
	for _, name := range names {
		report.Add(doctor.Check{Name: name, Status: doctor.StatusSkip, Message: "skipped due previous failure"})
	}
}
