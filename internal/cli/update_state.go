package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/version"
)

// latestReleaseURL is the public API of the project's releases; tests replace it.
var latestReleaseURL = "https://api.github.com/repos/agentram/xraykeeper/releases/latest"

// deployImages are the images a deploy with these settings uses, by container name.
func deployImages(xrayVersion string, settings deploySettings) map[string]string {
	return map[string]string{
		"xraykeeper-xray":          defaults.DefaultXrayImage(normalizeXrayVersionTag(xrayVersion)),
		"xraykeeper-agent":         defaults.DefaultAgentImage,
		"xraykeeper-delivery":      defaults.DefaultAgentImage,
		"xraykeeper-certificate":   defaults.DefaultAgentImage,
		"xraykeeper-web":           defaults.DefaultWebImage,
		"xraykeeper-haproxy":       settings.get(setHAProxyImage),
		"xraykeeper-telegram-bot":  settings.get(setBotImage),
		"xraykeeper-prometheus":    settings.get(setPrometheusImage),
		"xraykeeper-alertmanager":  settings.get(setAlertmanagerImg),
		"xraykeeper-grafana":       settings.get(setGrafanaImage),
		"xraykeeper-node-exporter": settings.get(setNodeExporterImg),
		"xraykeeper-cadvisor":      settings.get(setCAdvisorImage),
	}
}

// runtimeVersions is what a server runs now.
type runtimeVersions struct {
	Images        map[string]string // by container name, running containers of the stack only
	RestartNeeded bool              // the system waits for a restart after its own updates
	MPTCP         bool              // the public port listens with MPTCP
}

// Docker's DNS resolver listens with MPTCP on 127.0.0.11 inside the container; only listeners that
// can be reached from outside count.
const runtimeVersionsCommand = `set -eu
names=$(sudo -n docker ps --format 'IMAGE_{{.Names}}={{.Image}}')
printf '%s\n' "$names" | grep '^IMAGE_xraykeeper-' || true
if [ -e /var/run/reboot-required ]; then echo RESTART_NEEDED=1; fi
pid=$(sudo -n docker inspect -f '{{.State.Pid}}' xraykeeper-xray 2>/dev/null || echo 0)
if [ "$pid" -gt 0 ] && command -v ss >/dev/null 2>&1; then
  listeners=$(sudo -n nsenter -t "$pid" -n ss -HlMn 2>/dev/null || true)
  if printf '%s\n' "$listeners" | awk 'NF && $4 !~ /^(127\.|\[::1\])/ {found=1} END {exit !found}'; then echo MPTCP=1; fi
fi`

// readRuntimeVersions reads the running images and the host state in one session. It changes nothing.
func (a *App) readRuntimeVersions(runner *ssh.Runner, cfg ssh.Config) (runtimeVersions, error) {
	res, err := a.execRemote(runner, cfg, 25*time.Second, runtimeVersionsCommand)
	if err != nil {
		return runtimeVersions{}, err
	}
	kv := doctor.ParseKV(res.Stdout)
	out := runtimeVersions{Images: map[string]string{}, RestartNeeded: kv["RESTART_NEEDED"] == "1", MPTCP: kv["MPTCP"] == "1"}
	known := deployImages("", deploySettings{})
	for key, image := range kv {
		if name, ok := strings.CutPrefix(key, "IMAGE_"); ok && known[name] != "" {
			out.Images[name] = image
		}
	}
	return out, nil
}

// securityWarnings explains the known security problems of the running versions.
func (v runtimeVersions) securityWarnings() []string {
	var out []string
	for _, name := range sortedKeys(v.Images) {
		reason := defaults.SecurityProblem(v.Images[name])
		if name == "xraykeeper-xray" && v.MPTCP {
			reason = "MPTCP is on for the public port; it exposes a Linux kernel bug (CVE-2026-98432)"
		}
		if reason != "" {
			out = append(out, fmt.Sprintf("%s: %s", strings.TrimPrefix(name, "xraykeeper-"), reason))
		}
	}
	return out
}

type versionChange struct {
	Component string `json:"component"`
	From      string `json:"from"`
	To        string `json:"to"`
}

// serverUpdate compares a server with what this CLI deploys.
type serverUpdate struct {
	Name          string          `json:"server"`
	Role          string          `json:"role"`
	State         string          `json:"state"`
	Changes       []versionChange `json:"changes"`
	Security      []string        `json:"security"`
	RestartNeeded bool            `json:"restart_needed"`
	Note          string          `json:"note,omitempty"`
	// OldClients is set when the new Xray refuses clients that the server lets in now.
	OldClients bool `json:"old_clients_lose_access"`

	server     model.Server
	targetXray string
}

// States of a server in `xraykeeper update`.
const (
	updateCurrent     = "current"
	updateAvailable   = "update"
	updatePending     = "pending"
	updateNotDeployed = "not deployed"
	updateUnreachable = "unreachable"
	updateUnreadable  = "settings unreadable"
	updateNewerCLI    = "newer cli"
)

// targetXrayVersion moves an older pin to the version of this release. A newer pin and a tag
// that is not a version were chosen by the operator, so they stay.
func targetXrayVersion(pin string) string {
	if order, ok := defaults.CompareVersions(normalizeXrayVersionTag(pin), defaults.DefaultXrayVersion); ok && order < 0 {
		return defaults.DefaultXrayVersion
	}
	return pin
}

// needsPostQuantumKey is the first Xray whose REALITY server refuses clients without the key, and
// sendsPostQuantumKey is the first one that sends it with the fingerprints REALITY links accept.
const (
	needsPostQuantumKey = "26.9.8"
	sendsPostQuantumKey = "26.3.27"
)

func xrayOlder(version, than string) bool {
	order, ok := defaults.CompareVersions(normalizeXrayVersionTag(version), than)
	return ok && order < 0
}

// entryTooOld reports whether a pool entry could not connect to a pool server with the target Xray:
// the entry is a REALITY client of its servers.
func entryTooOld(entry model.Server, target string) bool {
	return entry.IsProxy() && xrayOlder(entry.XrayVersion, sendsPostQuantumKey) && !xrayOlder(target, needsPostQuantumKey)
}

// dropsOldClients reports whether moving to the target Xray cuts off clients that the server lets
// in now. Since 26.9.8 a REALITY server needs a post-quantum key (X25519MLKEM768) in the first
// packet. Clients older than 26.3.27 may not send it. From 26.7.11 until then Xray refused such
// clients by default, so only an older pin or a lowered minimum version lets them in.
func dropsOldClients(srv model.Server, target string) bool {
	older := xrayOlder
	if !srv.IsTransportProfileEnabled(model.TransportProfileRealityTCPVision) || !older(srv.XrayVersion, needsPostQuantumKey) || older(target, needsPostQuantumKey) {
		return false
	}
	if minimum := strings.TrimSpace(srv.RealityMinClientVersion); minimum != "" {
		return older(minimum, sendsPostQuantumKey)
	}
	return older(srv.XrayVersion, "26.7.11")
}

const oldClientsNote = "old apps connect to it now, and the new Xray refuses them; see docs/upgrades.md#old-client-apps"

// deployedCore returns the XrayKeeper version of the last recorded deploy, or an empty string.
func (a *App) deployedCore(serverID int64) (string, error) {
	rev, err := a.store.LatestDeployRevision(a.ctx, serverID)
	if err != nil || rev == nil {
		return "", err
	}
	for _, field := range strings.Fields(rev.Description) {
		if core, ok := strings.CutPrefix(field, "core="); ok {
			return core, nil
		}
	}
	return "", nil
}

// localUpdateState checks what the workspace alone can tell. State is empty when the server
// itself has to be asked.
func (a *App) localUpdateState(srv model.Server) (serverUpdate, error) {
	u := serverUpdate{Name: srv.Name, Role: srv.NormalizedRole(), Changes: []versionChange{}, Security: []string{}, server: srv, targetXray: targetXrayVersion(srv.XrayVersion)}
	u.OldClients = dropsOldClients(srv, u.targetXray)
	if srv.LastDeployAt == nil {
		u.State = updateNotDeployed
		return u, nil
	}
	core, err := a.deployedCore(srv.ID)
	if err != nil {
		return u, err
	}
	if core != version.Current() {
		from := core
		if from == "" {
			from = "unknown"
		}
		u.Changes = append(u.Changes, versionChange{"xraykeeper", from, version.Current()})
	}
	if order, ok := defaults.CompareVersions(core, version.Current()); ok && order > 0 {
		u.State, u.Note = updateNewerCLI, fmt.Sprintf("deployed with XrayKeeper %s; upgrade this CLI first", core)
		return u, nil
	}
	state, err := a.store.ServerDeployState(a.ctx, srv.ID)
	if err != nil {
		return u, err
	}
	if state.Deploy == model.DeployPending {
		u.State, u.Note = updatePending, fmt.Sprintf("saved settings are not deployed; run `xraykeeper deploy %s` first", srv.Name)
	}
	return u, nil
}

// updateState compares a server with this release. A server that cannot be read is reported as
// unreachable, not as an error.
func (a *App) updateState(srv model.Server) (serverUpdate, error) {
	u, err := a.localUpdateState(srv)
	if err != nil || u.State == updateNotDeployed {
		return u, err
	}
	// A preview reads the servers too: reading changes nothing.
	versions, err := a.readRuntimeVersions(a.newReader(), sshFromServer(srv))
	if err != nil {
		u.State, u.Note = updateUnreachable, fmt.Sprintf("not reachable; see `xraykeeper doctor %s`", srv.Name)
		return u, nil
	}
	settings, err := a.settingsOf(srv)
	if err != nil {
		return u, err
	}
	if !settings.recorded && !a.offlineSSH {
		// Compare with what the update will use: it keeps the settings of the server.
		if settings.saved, _, err = a.readServerSettings(a.newReader(), srv); err != nil {
			u.State, u.Note = updateUnreadable, fmt.Sprintf("its settings could not be read, so an update would stop; see `xraykeeper server settings %s`", srv.Name)
			return u, nil
		}
	}
	want := deployImages(u.targetXray, settings)
	for _, name := range sortedKeys(versions.Images) {
		if have := versions.Images[name]; have != want[name] {
			_, from := defaults.SplitImage(have)
			_, to := defaults.SplitImage(want[name])
			u.Changes = append(u.Changes, versionChange{strings.TrimPrefix(name, "xraykeeper-"), from, to})
		}
	}
	u.Security = append(u.Security, versions.securityWarnings()...)
	u.RestartNeeded = versions.RestartNeeded
	if u.State == "" {
		u.State = updateCurrent
		if len(u.Changes) > 0 || versions.Images["xraykeeper-xray"] == "" {
			u.State = updateAvailable
		}
	}
	return u, nil
}

// updateStates reads the servers at the same time; each has its own connection.
func (a *App) updateStates(servers []model.Server) ([]serverUpdate, error) {
	out := make([]serverUpdate, len(servers))
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Go(func() { out[i], errs[i] = a.updateState(srv) })
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// updateTargets returns the servers to update in the order of the update: VPN servers first,
// then the pool entries, which need their backends. Only an entry too old for the new Xray goes
// first. It refuses when a server cannot be updated.
func (a *App) updateTargets(names []string, all, dropOldClients bool) ([]model.Server, error) {
	if all == (len(names) > 0) {
		return nil, errors.New("name the servers to update or pass --all")
	}
	servers, err := a.store.ListServers(a.ctx)
	if err != nil {
		return nil, err
	}
	var targets []model.Server
	for _, srv := range servers {
		if all && srv.Enabled && srv.LastDeployAt != nil || slices.Contains(names, srv.Name) {
			targets = append(targets, srv)
		}
	}
	for _, name := range names {
		if !slices.ContainsFunc(targets, func(srv model.Server) bool { return srv.Name == name }) {
			return nil, &local.NotFoundError{Kind: "server", Name: name}
		}
	}
	if len(targets) == 0 {
		for _, srv := range servers {
			if err := a.refuseUnacceptedServer(srv); err != nil {
				return nil, err
			}
		}
		return nil, errors.New("no enabled server is deployed yet")
	}
	var problems []string
	for _, srv := range targets {
		u, err := a.localUpdateState(srv)
		if err != nil {
			return nil, err
		}
		switch u.State {
		case updateNotDeployed:
			problems = append(problems, fmt.Sprintf("%s: not deployed yet; run `xraykeeper server init %s`", srv.Name, srv.Name))
		case "":
			if u.OldClients && !dropOldClients {
				problems = append(problems, fmt.Sprintf("%s: %s. Repeat with --drop-old-clients when they are updated, or run `xraykeeper deploy %s` to update everything except Xray", srv.Name, oldClientsNote, srv.Name))
			}
		default:
			problems = append(problems, srv.Name+": "+u.Note)
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("nothing was updated:\n- %s", strings.Join(problems, "\n- "))
	}
	slices.SortStableFunc(targets, func(x, y model.Server) int {
		return cmp.Compare(updateTurn(x), updateTurn(y))
	})
	return targets, nil
}

func updateTurn(srv model.Server) int {
	switch {
	case entryTooOld(srv, targetXrayVersion(srv.XrayVersion)):
		return 0
	case !srv.IsProxy():
		return 1
	}
	return 2
}

// latestRelease asks GitHub for the newest XrayKeeper release.
func latestRelease(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestReleaseURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "xraykeeper")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected response %d", res.StatusCode)
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&release); err != nil {
		return "", err
	}
	tag := strings.TrimPrefix(release.Tag, "v")
	return tag, version.Validate(tag)
}

// checkVersions warns about versions with a known security problem and a host that waits for a
// restart. A server that is only behind the release passes.
func (a *App) checkVersions(runner *ssh.Runner, cfg ssh.Config, srv model.Server) doctor.Check {
	check := doctor.Check{Name: versionsCheckName, Status: doctor.StatusPass, Message: "no known security problem in the running versions"}
	versions, err := a.readRuntimeVersions(runner, cfg)
	if err != nil {
		check.Status, check.Message = doctor.StatusWarn, "running versions could not be read"
		check.Details = []string{err.Error()}
		return check
	}
	for _, name := range sortedKeys(versions.Images) {
		check.Details = append(check.Details, fmt.Sprintf("%s=%s", strings.TrimPrefix(name, "xraykeeper-"), versions.Images[name]))
	}
	if versions.RestartNeeded {
		check.Status, check.Message = doctor.StatusWarn, "the host waits for a restart to finish its system updates"
		check.Hint = "Restart the host at a quiet time; the services start by themselves. In a pool, restart one server at a time."
	}
	if warnings := versions.securityWarnings(); len(warnings) > 0 {
		check.Status, check.Message = doctor.StatusWarn, "running versions have known security problems"
		check.Details = append(check.Details, warnings...)
		check.Hint = fmt.Sprintf("Run `xraykeeper update` to review and `xraykeeper update apply %s` to update.", srv.Name)
	}
	return check
}

const versionsCheckName = "Versions and host updates"

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
