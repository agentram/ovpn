package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/subscription"
	"xraykeeper/internal/telegrambot"
	"xraykeeper/internal/util"
	"xraykeeper/internal/version"
	"xraykeeper/internal/xraycfg"
)

// deployUnchecked runs the full deploy workflow (optionally bootstrapping the host) and notifies Telegram of the outcome.
func (a *App) deployUnchecked(srv model.Server, bootstrap bool) error {
	step := "deploy"
	if bootstrap {
		step = "init"
	}
	return progress.Step(a.ctx, srv.Name, step, func() error { return a.deployServer(srv, bootstrap) })
}

func (a *App) deployServer(srv model.Server, bootstrap bool) (err error) {
	event := "deploy"
	if bootstrap {
		event = "init"
	}
	defer func() {
		status := "success"
		severity := "info"
		message := fmt.Sprintf("server=%s host=%s bootstrap=%v", srv.Name, srv.Host, bootstrap)
		if err != nil {
			status = "failure"
			severity = "error"
			message = err.Error()
		}
		a.sendTelegramNotifyEvent(srv, telegrambot.NotifyEvent{
			Event:    event,
			Status:   status,
			Severity: severity,
			Source:   "xraykeeper-cli",
			Message:  message,
		})
	}()

	if err := a.checkUserNames(srv); err != nil {
		return fmt.Errorf("nothing was changed on %s: %w", srv.Name, err)
	}
	if err := a.refuseOtherInstall(srv); err != nil {
		return err
	}
	// Fingerprint the settings this deploy starts from, before anything else can
	// change them. A concurrent edit then reads as pending, never as applied.
	settingsHash, hashErr := a.store.DeploySettingsHash(a.ctx, srv)
	if hashErr != nil {
		a.log().Warn("deploy state not recorded", "server", srv.Name, "error", hashErr)
		settingsHash = ""
	}
	runner := a.newRunner("deploy")
	sshCfg := sshFromServer(srv)
	a.log().Info("starting deploy workflow", "server", srv.Name, "host", srv.Host, "bootstrap", bootstrap, "dry_run", a.dryRun)
	agentBinary, err := a.ensureAgentBinary(srv)
	if err != nil {
		return err
	}
	telegramBotBinary, err := a.ensureTelegramBotBinary(srv)
	if err != nil {
		return err
	}
	// Ask about users before anything changes on the server.
	var extra *extraUsersError
	if _, err := a.canonicalUsersOnServer(srv); errors.As(err, &extra) {
		return extra
	}
	notEmpty := false
	if bootstrap {
		if notEmpty, err = a.prepareReinstall(&srv); err != nil {
			return err
		}
		if err = progress.Step(a.ctx, srv.Name, "install.docker", func() error { return deploy.BootstrapRemote(a.ctx, runner, sshCfg) }); err != nil {
			return fmt.Errorf("bootstrap remote host %s for server %s: %w", srv.Host, srv.Name, err)
		}
	}
	if err := a.keepServerSettings(srv); err != nil {
		if !a.dryRun {
			return err
		}
		fmt.Fprintf(a.output(), "warning: the deploy will stop: %v\n", err)
	}
	settings, err := a.settingsOf(srv)
	if err != nil {
		return err
	}
	if a.dryRun {
		if err := a.refuseOutdated(srv); err != nil {
			fmt.Fprintf(a.output(), "warning: the deploy will stop: %v\n", err)
		}
		a.printSettings(srv, settings)
	} else {
		a.noteTerminalSettings(srv, settings)
	}
	bundle, deployInput, err := a.renderDeployBundle(srv, agentBinary, telegramBotBinary)
	if err != nil {
		if notEmpty {
			return explainNotEmpty(srv, err)
		}
		return err
	}
	defer deploy.CleanupBundle(bundle)
	if err := a.markBundle(bundle); err != nil {
		return err
	}
	a.log().Debug("bundle rendered", "server", srv.Name, "bundle_dir", bundle.Dir, "config_bytes", len(bundle.ConfigRaw))
	diagnostics := deployDiagnosticsMode(deployInput.ConnectionDiagnostics)
	if diagnostics == "off" {
		a.log().Warn("connection diagnostics are off for this deploy; the Xray access log will be disabled", "server", srv.Name)
		fmt.Fprintf(a.output(), "connection diagnostics: off (Xray access log disabled on %s)\n", srv.Name)
	}
	if deployInput.SubscriptionDelivery {
		// Copy subscriptions before the delivery routes go live. A failed copy is retried by the
		// next subscription sync and does not block the runtime deploy, but a new host must
		// not start serving an empty delivery directory.
		push := a.pushConfirmedDelivery
		if a.deployForUser {
			push = a.pushSubscriptionDelivery
		}
		if err := push(); err != nil {
			if bootstrap && !a.allowEmptyDelivery {
				if err := a.requireDeliveredSubscriptions(srv, err); err != nil {
					return err
				}
			}
			fmt.Fprintln(a.output(), "warning: subscriptions were not copied to the server; run `xraykeeper subscription sync` after the deploy")
		}
	}
	if !a.dryRun && srv.IsProxy() {
		// Count the new backends as routed before the entry can go live with them;
		// the routes shrink to exactly these only after the deploy succeeds.
		if err := a.store.AddProxyRoutes(a.ctx, srv.ID, serverIDs(deployInput.BackendServers)); err != nil {
			return err
		}
	}
	a.log().Info("uploading rendered bundle", "server", srv.Name, "host", srv.Host)
	if err := progress.Step(a.ctx, srv.Name, "upload", func() error { return deploy.UploadBundle(a.ctx, runner, sshCfg, bundle.Dir) }); err != nil {
		return fmt.Errorf("upload bundle to %s for server %s: %w", srv.Host, srv.Name, err)
	}
	a.log().Info("applying staged bundle on remote host", "server", srv.Name, "host", srv.Host)
	// From here until the deploy is recorded nobody knows what the server runs.
	var record local.DeployRecord
	if !a.dryRun {
		if record, err = a.store.DeployRecord(a.ctx, srv.ID); err != nil {
			return err
		}
		if err := a.store.ClearDeploySettings(a.ctx, srv.ID); err != nil {
			return err
		}
	}
	err = progress.Step(a.ctx, srv.Name, "start", func() error { return deploy.DeployRemote(a.ctx, runner, sshCfg) })
	var applied *deploy.AppliedError
	a.runtimeChanged = a.runtimeChanged || err == nil || errors.As(err, &applied)
	if err != nil {
		if !a.dryRun && applied == nil {
			err = errors.Join(err, a.keepingContext(func() error { return a.store.RestoreDeployRecord(a.ctx, srv.ID, record) }))
		}
		return fmt.Errorf("deploy remote stack on %s for server %s: %w", srv.Host, srv.Name, err)
	}
	if err := a.syncPolicies(srv); err != nil {
		return fmt.Errorf("%w (host %s, server %s)", err, srv.Host, srv.Name)
	}
	if a.dryRun {
		// A preview changes nothing remotely, so it must not record a deploy either.
		fmt.Fprintln(a.output(), "dry-run complete; no deploy revision recorded")
		return nil
	}
	if err := a.recordFirstSettings(srv); err != nil {
		return err
	}
	rev := &model.DeployRevision{
		ServerID:    srv.ID,
		Revision:    time.Now().UTC().Format("20060102T150405"),
		ConfigHash:  util.SHA256Bytes(bundle.ConfigRaw),
		AppliedBy:   os.Getenv("USER"),
		AppliedAt:   time.Now().UTC(),
		Status:      "ok",
		Description: deployRevisionDescription(version.Current(), version.Build(), diagnostics) + deployedProfilesText(srv),
	}
	if err := a.store.RecordDeployRevision(a.ctx, rev, settingsHash, settings.stillPending()...); err != nil {
		return err
	}
	if bootstrap && !srv.Enabled {
		// `server cleanup` took the server out of use; a new installation takes it back.
		if _, err := a.takeServerIntoUse(srv); err != nil {
			fmt.Fprintf(a.output(), "warning: server %s stays disabled: %v\nrun `xraykeeper server enable %s` after you fix it\n", srv.Name, err, srv.Name)
		}
	}
	// These may wait for the server; the deploy is recorded already.
	if a.haApply && srv.IsProxy() {
		// The operation shrinks the routes after it verifies the entry: a detached backend
		// stays routed, and keeps its pool service user, while the entry may still use it.
		a.verifiedProxyRoutes = serverIDs(deployInput.BackendServers)
	} else if err := a.recordDirectProxyRoutes(srv, deployInput.BackendServers); err != nil {
		return err
	}
	a.detectServerCountry(srv, bootstrap)
	a.log().Info("deploy workflow completed", "server", srv.Name, "host", srv.Host, "config_hash", rev.ConfigHash, "build", rev.Description)
	return nil
}

// renderDeployBundle prepares local state and renders the bundle that a deploy uploads.
// It performs no remote writes, so tests and previews exercise the exact deploy render path.
func (a *App) renderDeployBundle(srv model.Server, agentBinary, telegramBotBinary string) (*deploy.Bundle, deploy.Input, error) {
	if err := a.ensureRealityParity(); err != nil {
		return nil, deploy.Input{}, err
	}
	if err := a.ensureVLESSEncryptionParity(); err != nil {
		return nil, deploy.Input{}, err
	}
	var users []model.User
	if a.dryRun {
		// A preview renders the users a deploy would materialize without saving them (#107).
		materialized, err := a.canonicalUsersOnServer(srv)
		if err != nil {
			return nil, deploy.Input{}, fmt.Errorf("materialize global users on %s: %w", srv.Name, err)
		}
		users = materialized.users
	} else {
		if err := a.materializeCanonicalUsersOnServer(srv); err != nil {
			return nil, deploy.Input{}, fmt.Errorf("materialize global users on %s: %w", srv.Name, err)
		}
		// The bundle carries every change saved until now; a verified deploy finishes them.
		pending, err := a.store.ListPendingUserChanges(a.ctx, srv.ID)
		if err != nil {
			return nil, deploy.Input{}, err
		}
		a.appliedUsers = pending
		listed, err := a.store.ListUsers(a.ctx, srv.ID)
		if err != nil {
			return nil, deploy.Input{}, err
		}
		users = listed
	}
	users, err := a.usersForRuntimeConfig(srv, users)
	if err != nil {
		return nil, deploy.Input{}, err
	}
	a.log().Debug("loaded users for deploy", "server", srv.Name, "users", len(users))
	deployInput, err := a.buildDeployInput(srv, users, agentBinary, telegramBotBinary)
	if err != nil {
		return nil, deploy.Input{}, err
	}
	if deployInput.CertificateRenewal, err = a.renewsCertificate(srv); err != nil {
		return nil, deploy.Input{}, err
	}
	deployInput.WorkDir = a.bundleDir
	bundle, err := deploy.RenderBundle(deployInput)
	if err != nil {
		return nil, deploy.Input{}, fmt.Errorf("render deploy bundle for server %s: %w", srv.Name, err)
	}
	return bundle, deployInput, nil
}

// deployDiagnosticsMode returns the effective connection diagnostics mode used by the deploy bundle.
func deployDiagnosticsMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		return "basic"
	}
	return mode
}

// deployRevisionDescription records which Core build rendered a deploy and with which diagnostics mode,
// so a deployed config hash can be traced back to a release or an unreleased build.
func deployRevisionDescription(coreVersion string, build version.BuildInfo, diagnostics string) string {
	commit := build.Revision
	if len(commit) > 12 {
		commit = commit[:12]
	}
	if commit == "" {
		commit = "unknown"
	}
	return fmt.Sprintf("core=%s commit=%s modified=%t diagnostics=%s", strings.TrimSpace(coreVersion), commit, build.Modified, deployDiagnosticsMode(diagnostics))
}

// deployedProfilesText names the profiles of a deploy in its record.
func deployedProfilesText(srv model.Server) string {
	return fmt.Sprintf(" default=%s profiles=%s", srv.NormalizedPrimaryProfile(), srv.EnabledProfilesCSV())
}

// buildDeployInput assembles the deploy.Input for a server from local state and its settings.
func (a *App) buildDeployInput(
	srv model.Server,
	users []model.User,
	agentBinary string,
	telegramBotBinary string,
) (deploy.Input, error) {
	settings, err := a.settingsOf(srv)
	if err != nil {
		return deploy.Input{}, err
	}
	if err := settings.checkEnv(srv.Name); err != nil {
		return deploy.Input{}, err
	}
	fallbackUpload, fallbackDownload, err := settings.fallbackRateLimits()
	if err != nil {
		return deploy.Input{}, err
	}
	securityProfile, err := settings.securityProfile()
	if err != nil {
		return deploy.Input{}, err
	}
	var threatDNSServers []string
	if securityProfile == xraycfg.SecurityProfileMinimal {
		threatDNSServers, err = settings.threatDNSServers()
		if err != nil {
			return deploy.Input{}, err
		}
	}
	notifyChatIDs, ownerUserID, err := normalizeTelegramDeployIDs(settings.get(setNotifyChatIDs), settings.get(setOwnerUserID))
	if err != nil {
		return deploy.Input{}, err
	}
	if settings.get(setOwnerUserID) == "" && ownerUserID != "" {
		a.log().Info("XRAYKEEPER_TELEGRAM_OWNER_USER_ID is empty; using first notify chat id as owner fallback", "owner_user_id", ownerUserID)
	}
	agentToken, err := a.agentToken()
	if err != nil {
		return deploy.Input{}, err
	}
	if err := deploy.CheckEnvValue("XRAYKEEPER_AGENT_TOKEN", agentToken); err != nil {
		return deploy.Input{}, fmt.Errorf("%w; nothing was changed on the server. Put a new token into this variable, for example from `openssl rand -hex 32`, or into the file secrets/%s of the workspace, and deploy every server", err, agentTokenFileName)
	}
	delivery, err := a.store.SubscriptionDelivery(a.ctx, srv.ID)
	if err != nil {
		return deploy.Input{}, err
	}
	if delivery {
		if err := validateDeliveryHost(srv); err != nil {
			return deploy.Input{}, fmt.Errorf("subscription delivery on %s: %w (or run `xraykeeper server delivery %s --disable`)", srv.Name, err, srv.Name)
		}
	}
	deliveryOrigin := envOr(subscription.PublicOriginEnv, "")
	if delivery && deliveryOrigin == "" {
		// A domain that is not a plain name is left out; the subscription page works without it.
		deliveryOrigin, _ = subscription.ParsePublicOrigin("https://" + strings.TrimSpace(srv.Domain))
	}
	images := deployImages(srv.XrayVersion, settings)
	// The server keeps its tokens: somebody can have replaced one there. A saved token goes to a
	// new installation, and after a change of this token.
	botToken, adminToken := "", settings.terminal[setAdminToken]
	if srv.LastDeployAt == nil || slices.Contains(settings.pending, setBotToken) {
		botToken = settings.get(setBotToken)
	}
	if srv.LastDeployAt == nil || slices.Contains(settings.pending, setAdminToken) {
		adminToken = settings.get(setAdminToken)
	}
	input := deploy.Input{
		Server:                       srv,
		SubscriptionDelivery:         delivery,
		DeliveryOrigin:               deliveryOrigin,
		Users:                        users,
		SecurityProfile:              securityProfile,
		ThreatDNSServers:             threatDNSServers,
		RealityLimitFallbackUpload:   fallbackUpload,
		RealityLimitFallbackDownload: fallbackDownload,
		AgentBinaryPath:              agentBinary,
		TelegramBotBinaryPath:        telegramBotBinary,
		XrayImage:                    images["xraykeeper-xray"],
		AgentImage:                   images["xraykeeper-agent"],
		TelegramBotImage:             images["xraykeeper-telegram-bot"],
		HAProxyImage:                 images["xraykeeper-haproxy"],
		AgentLogLevel:                a.agentLogLevel(),
		AgentToken:                   agentToken,
		AgentHostPort:                settings.port(setAgentPort),
		TelegramBotHostPort:          settings.port(setBotPort),
		AgentCertFile:                settings.get(setAgentCertFile),
		AgentCertHostPath:            settings.get(setCertPath),
		XrayLogLevel:                 a.xrayLogLevel(),
		ConnectionDiagnostics:        settings.get(setDiagnostics),
		XrayAccessLogPath:            settings.get(setAccessLog),
		XrayAccessLogMaxBytes:        settings.get(setAccessLogMax),
		PrometheusImage:              images["xraykeeper-prometheus"],
		AlertmanagerImage:            images["xraykeeper-alertmanager"],
		GrafanaImage:                 images["xraykeeper-grafana"],
		NodeExporterImage:            images["xraykeeper-node-exporter"],
		CAdvisorImage:                images["xraykeeper-cadvisor"],
		GrafanaAdminUser:             settings.get(setGrafanaUser),
		GrafanaAdminPassword:         settings.get(setGrafanaPassword),
		GrafanaPort:                  settings.get(setGrafanaPort),
		TelegramNotifyChatIDs:        notifyChatIDs,
		TelegramOwnerUserID:          ownerUserID,
		TelegramClientsPDFPath:       settings.get(setClientsPDF),
		TelegramClientsPDFSource:     envOr("XRAYKEEPER_TELEGRAM_CLIENTS_PDF_SOURCE", "docs/clients.pdf"),
		TelegramClientsRUPDFPath:     settings.get(setClientsRUPDF),
		TelegramClientsRUPDFSource:   envOr("XRAYKEEPER_TELEGRAM_CLIENTS_RU_PDF_SOURCE", "docs/clients-ru.pdf"),
		TelegramAPIFallbackIPs:       settings.get(setAPIFallbackIPs),
		TelegramAdminToken:           adminToken,
		TelegramBotToken:             botToken,
		TelegramLinkAddress:          firstNonEmpty(srv.Domain, srv.Host),
		TelegramLinkServerName:       strings.TrimSpace(srv.RealityServerName),
		TelegramLinkPublicKey:        strings.TrimSpace(srv.RealityPublicKey),
		TelegramLinkShortID:          firstShortID(srv.RealityShortIDs),
	}
	serviceUsers, err := a.vpnServiceUsers(srv)
	if err != nil {
		return deploy.Input{}, err
	}
	if len(serviceUsers) > 0 {
		input.ServiceUsers = serviceUsers
	}
	if srv.IsProxy() {
		relay, backends, err := a.buildProxyRelay(srv)
		if err != nil {
			return deploy.Input{}, err
		}
		geositePath, geoipPath, err := a.ensureProxyGeodataAssets(srv)
		if err != nil {
			return deploy.Input{}, err
		}
		input.ProxyRelay = relay
		input.BackendServers = backends
		input.ProxyGeoSitePath = geositePath
		input.ProxyGeoIPPath = geoipPath
	}
	return input, nil
}

// normalizeTelegramDeployIDs validates and normalizes telegram IDs used in runtime env.
func normalizeTelegramDeployIDs(notifyChatIDsRaw, ownerRaw string) (string, string, error) {
	notifyChatIDs := strings.TrimSpace(notifyChatIDsRaw)
	owner := strings.TrimSpace(ownerRaw)

	if notifyChatIDs != "" {
		ids, err := parseTelegramIDsOrdered(notifyChatIDs)
		if err != nil {
			return "", "", fmt.Errorf("invalid XRAYKEEPER_TELEGRAM_NOTIFY_CHAT_IDS: %w", err)
		}
		normalized := make([]string, 0, len(ids))
		for _, id := range ids {
			normalized = append(normalized, strconv.FormatInt(id, 10))
		}
		notifyChatIDs = strings.Join(normalized, ",")
	}

	if owner != "" {
		ids, err := parseTelegramIDsOrdered(owner)
		if err != nil {
			return "", "", fmt.Errorf("invalid XRAYKEEPER_TELEGRAM_OWNER_USER_ID: %w", err)
		}
		if len(ids) != 1 {
			return "", "", errors.New("invalid XRAYKEEPER_TELEGRAM_OWNER_USER_ID: provide exactly one numeric Telegram user ID")
		}
		owner = strconv.FormatInt(ids[0], 10)
	}

	return notifyChatIDs, inferTelegramOwnerUserID(owner, notifyChatIDs), nil
}

// inferTelegramOwnerUserID returns explicit owner id or fallback from notify-chat ids.
func inferTelegramOwnerUserID(ownerRaw string, notifyChatIDsRaw string) string {
	owner := strings.TrimSpace(ownerRaw)
	if owner != "" {
		return owner
	}
	ids, err := parseTelegramIDsOrdered(strings.TrimSpace(notifyChatIDsRaw))
	if err != nil || len(ids) == 0 {
		return ""
	}
	return strconv.FormatInt(ids[0], 10)
}

// parseTelegramIDsOrdered parses CSV Telegram ids, preserving first-seen order.
func parseTelegramIDsOrdered(raw string) ([]int64, error) {
	items := util.ParseCSV(strings.TrimSpace(raw))
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]int64, 0, len(items))
	seen := make(map[int64]struct{}, len(items))
	for _, item := range items {
		id, err := strconv.ParseInt(item, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid id %q: %w", item, err)
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

// policyRetryDelay is the pause between attempts to reach an agent that may still be starting.
const policyRetryDelay = 3 * time.Second

// syncPolicies mirrors the user state and then the quota policies to the agent. Both travel
// in one session; a call that failed or was not reached goes through its own retry loop.
func (a *App) syncPolicies(srv model.Server, gone ...model.User) error {
	if a.dryRun {
		a.log().Info("dry-run: skipping remote policy sync", "server", srv.Name)
		return nil
	}
	synced := 0
	var batchErr error
	if err := progress.Step(a.ctx, srv.Name, "policy.users", func() error {
		users, err := a.userPolicies(srv, gone...)
		if err != nil {
			return err
		}
		quotas, err := a.quotaPolicies(srv)
		if err != nil {
			return err
		}
		synced, batchErr = a.postRemoteAgentAll(srv, agentPost{"/users/sync", users}, agentPost{"/quota/sync", quotas})
		if synced == 0 {
			progress.Retry(a.ctx, srv.Name, "policy.users", 1, batchErr)
			a.sleep(policyRetryDelay)
			return a.pushUserPolicies(srv, gone...)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("sync user policies: %w", err)
	}
	if err := progress.Step(a.ctx, srv.Name, "policy.quota", func() error {
		if batchErr == nil {
			return nil
		}
		if synced == 1 {
			progress.Retry(a.ctx, srv.Name, "policy.quota", 1, batchErr)
		}
		return a.pushQuotaPolicy(srv)
	}); err != nil {
		return fmt.Errorf("sync quota policy: %w", err)
	}
	return nil
}

// persistConfigOnly installs the rendered runtime config on the host without restarting the runtime.
func (a *App) persistConfigOnly(srv model.Server) error {
	return progress.Step(a.ctx, srv.Name, "config.persist", func() error { return a.persistConfig(srv) })
}

func (a *App) persistConfig(srv model.Server) error {
	// Runtime API changes are ephemeral across Xray restarts unless config.json is updated too.
	// This path persists the reconciled config without forcing an immediate compose restart.
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil {
		return err
	}
	users, err = a.usersForRuntimeConfig(srv, users)
	if err != nil {
		return err
	}
	users = a.startableUsers(srv, users)
	spec, err := a.buildXraySpec(srv, users)
	if err != nil {
		return err
	}
	jsonRaw, err := xraycfg.RenderServerJSON(spec)
	if err != nil {
		return err
	}
	a.log().Debug("persisting config only", "server", srv.Name, "host", srv.Host, "config_bytes", len(jsonRaw))
	return a.writeServerConfig(srv, jsonRaw)
}

// persistConfigCommand installs the config that arrives on its input in one session, not
// an scp and an ssh. Input cut short by a dropped link ends like a complete one, so the
// command installs only content with the expected checksum. The file is private while it
// is written, gets the ownership and mode a deploy installs before it is renamed into
// place on the same filesystem, and is removed on any failure; a readable config.json
// would leak the REALITY key and UUIDs.
func persistConfigCommand(remoteDir string, gid int, config []byte) string {
	sum := sha256.Sum256(config)
	dir := shellQuote(remoteDir + "/xray")
	// A signal from a dropped session must also run the EXIT trap: dash skips it on
	// HUP and TERM unless they exit through it. The traps come before the file exists.
	return fmt.Sprintf(
		"set -e; mkdir -p %[1]s; tmp=''; trap 'rm -f \"$tmp\"' EXIT; trap 'exit 1' HUP INT TERM; tmp=$(mktemp %[1]s/.config.json.XXXXXX); cat > \"$tmp\"; "+
			"printf '%%s  %%s\\n' %[3]s \"$tmp\" | sha256sum -c - >/dev/null; sudo -n chown 0:%[2]d \"$tmp\"; sudo -n chmod 640 \"$tmp\"; mv -f \"$tmp\" %[1]s/config.json; trap - EXIT",
		dir, gid, hex.EncodeToString(sum[:]),
	)
}

// syncQuotaPolicy pushes the current quota policies to the agent and triggers enforcement.
func (a *App) syncQuotaPolicy(srv model.Server) error {
	if a.dryRun {
		a.log().Info("dry-run: skipping remote quota policy sync", "server", srv.Name)
		return nil
	}
	return progress.Step(a.ctx, srv.Name, "policy.quota", func() error { return a.pushQuotaPolicy(srv) })
}

// quotaPolicies is the /quota/sync payload for srv.
func (a *App) quotaPolicies(srv model.Server) (map[string]any, error) {
	// Only effectively enabled users are synced to quota policy so expired/manual-disabled users
	// stay disabled even after automatic rolling-window quota unblocks.
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	inboundTags := runtimeInboundTagsForServer(srv)
	policies := make([]model.QuotaUserPolicy, 0, len(users)*len(inboundTags))
	for _, u := range users {
		if !effectiveUserEnabled(u) {
			continue
		}
		for _, inboundTag := range inboundTags {
			policies = append(policies, model.QuotaUserPolicy{
				Email:            u.Email,
				UUID:             u.UUID,
				InboundTag:       inboundTag,
				QuotaEnabled:     u.QuotaEnabled,
				MonthlyQuotaByte: u.TrafficLimitByte,
			})
		}
	}
	return map[string]any{"users": policies}, nil
}

func (a *App) pushQuotaPolicy(srv model.Server) error {
	payload, err := a.quotaPolicies(srv)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 1; attempt <= 15; attempt++ {
		if _, err := a.fetchRemoteAgent(srv, "POST", a.agentURL("/quota/sync"), payload); err != nil {
			lastErr = err
			progress.Retry(a.ctx, srv.Name, "policy.quota", attempt, err)
			a.sleep(policyRetryDelay)
			continue
		}
		a.log().Info("quota policy synced", "server", srv.Name, "attempt", attempt)
		return nil
	}
	if lastErr == nil {
		return errors.New("quota sync failed after retries")
	}
	agentBase := a.agentBaseURL()
	if strings.Contains(lastErr.Error(), "127.0.0.1 port") {
		return fmt.Errorf("quota sync failed after retries: %w; hint: xraykeeper-agent is not reachable on %s, check `xraykeeper server status %s` and `xraykeeper server logs %s --service xraykeeper-agent --tail 200`", lastErr, agentBase, srv.Name, srv.Name)
	}
	return fmt.Errorf("quota sync failed after retries: %w", lastErr)
}

// userPolicies is the /users/sync payload for srv: the full user state, which the agent
// uses for expiry enforcement and bot views. The people in gone are
// not wanted any more, but the server can still have them. The agent takes people out by email, so
// nobody is named whose email a saved user has.
func (a *App) userPolicies(srv model.Server, gone ...model.User) (map[string]any, error) {
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	for _, u := range gone {
		if !slices.ContainsFunc(users, func(s model.User) bool { return model.SameToXray(s.Email, u.Email) }) {
			u.Enabled = false
			users = append(users, u)
		}
	}
	inboundTags := runtimeInboundTagsForServer(srv)
	policies := make([]model.UserPolicy, 0, len(users)*len(inboundTags))
	for _, u := range users {
		for _, inboundTag := range inboundTags {
			policies = append(policies, model.UserPolicy{
				Username:   u.Username,
				Email:      u.Email,
				UUID:       u.UUID,
				Enabled:    u.Enabled,
				ExpiryAt:   cloneTimePtr(u.ExpiryDate),
				InboundTag: inboundTag,
			})
		}
	}
	return map[string]any{"users": policies}, nil
}

func (a *App) pushUserPolicies(srv model.Server, gone ...model.User) error {
	payload, err := a.userPolicies(srv, gone...)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 1; attempt <= 15; attempt++ {
		if _, err := a.fetchRemoteAgent(srv, "POST", a.agentURL("/users/sync"), payload); err != nil {
			lastErr = err
			progress.Retry(a.ctx, srv.Name, "policy.users", attempt, err)
			a.sleep(policyRetryDelay)
			continue
		}
		a.log().Info("user policy synced", "server", srv.Name, "attempt", attempt)
		return nil
	}
	if lastErr == nil {
		return errors.New("user policy sync failed after retries")
	}
	return fmt.Errorf("user policy sync failed after retries: %w", lastErr)
}

// fetchQuotaStatus reads the rolling-window quota status from the agent, optionally filtered by email.
func (a *App) fetchQuotaStatus(srv model.Server, email string) (model.QuotaStatusResponse, error) {
	url := a.agentURL("/quota/status")
	if strings.TrimSpace(email) != "" {
		url += "?email=" + neturl.QueryEscape(email)
	}
	body, err := a.fetchRemoteAgent(srv, "GET", url, nil)
	if err != nil {
		return model.QuotaStatusResponse{}, err
	}
	var status model.QuotaStatusResponse
	if err := json.Unmarshal(body, &status); err != nil {
		return model.QuotaStatusResponse{}, err
	}
	return status, nil
}

// isUserBlockedByQuota reports whether user blocked by quota.
func (a *App) isUserBlockedByQuota(srv model.Server, email string) (bool, error) {
	status, err := a.fetchQuotaStatus(srv, email)
	if err != nil {
		return false, fmt.Errorf("fetch quota status for %s on %s: %w", email, srv.Host, err)
	}
	if len(status.Users) == 0 {
		return false, nil
	}
	return status.Users[0].BlockedByQuota, nil
}

// usersForRuntimeConfig filters and prepares the user set that should appear in the rendered runtime config.
func (a *App) usersForRuntimeConfig(srv model.Server, users []model.User) ([]model.User, error) {
	// First deploy and dry-run deploys have no safe remote quota_state source.
	// Use local desired state only, preserving the preview contract for --dry-run.
	if srv.LastDeployAt == nil || a.dryRun {
		filtered := make([]model.User, 0, len(users))
		for _, u := range users {
			if !effectiveUserEnabled(u) {
				u.Enabled = false
			}
			filtered = append(filtered, u)
		}
		return filtered, nil
	}
	status, err := a.fetchQuotaStatus(srv, "")
	if err != nil {
		return nil, &quotaStatusError{fmt.Errorf("fetch remote quota status before rendering config on %s: %w", srv.Host, err)}
	}
	blocked := make(map[string]model.QuotaUserStatus, len(status.Users))
	for _, row := range status.Users {
		if row.BlockedByQuota {
			blocked[row.Email] = row
		}
	}
	filtered := make([]model.User, 0, len(users))
	for _, u := range users {
		if !effectiveUserEnabled(u) {
			u.Enabled = false
		}
		if row, ok := blocked[u.Email]; ok {
			// The agent adds the user again when the window moves on, also after a restart of Xray.
			a.log().Info("excluding quota-blocked user from rendered runtime config", "server", srv.Name, "username", u.Username, "email", u.Email)
			u.Enabled = false
			u.QuotaBlocked = true
			u.QuotaBlockedAt = row.BlockedAt
		}
		filtered = append(filtered, u)
	}
	return filtered, nil
}

func effectiveUserEnabled(u model.User) bool {
	return model.IsEffectivelyEnabled(u.Enabled, u.ExpiryDate, time.Now().UTC())
}

func runtimeInboundTagsForServer(srv model.Server) []string {
	profiles := srv.NormalizedEnabledProfiles()
	tags := make([]string, 0, len(profiles))
	seen := map[string]bool{}
	for _, profile := range profiles {
		meta, ok := model.LookupTransportProfile(profile)
		if !ok || strings.TrimSpace(meta.InboundTag) == "" {
			continue
		}
		if seen[meta.InboundTag] {
			continue
		}
		seen[meta.InboundTag] = true
		tags = append(tags, meta.InboundTag)
	}
	if len(tags) == 0 {
		return []string{"vless-reality"}
	}
	return tags
}

// applyRuntimeUser adds or removes a user from every enabled live Xray inbound via the agent. A
// removal also covers the other inbounds, which the server may not have.
func (a *App) applyRuntimeUser(srv model.Server, user model.User, enable bool, others ...string) error {
	step := "runtime.user.remove"
	if enable {
		step = "runtime.user.add"
	}
	var blocked error
	err := progress.Step(a.ctx, srv.Name, step, func() error {
		err := a.applyRuntimeUserNow(srv, user, enable, others)
		if errors.Is(err, errRuntimeQuotaBlocked) {
			// Not a failure: the quota policy keeps the user out of the runtime.
			blocked = err
			return nil
		}
		return err
	})
	if blocked != nil {
		return blocked
	}
	return err
}

func (a *App) applyRuntimeUserNow(srv model.Server, user model.User, enable bool, others []string) error {
	inboundTags := runtimeInboundTagsForServer(srv)
	path := "/runtime/user/remove"
	var pair *model.User
	if !enable {
		var err error
		if pair, err = a.pairOf(srv, user); err != nil {
			return err
		}
	} else {
		blockedByQuota, err := a.isUserBlockedByQuota(srv, user.Email)
		if err != nil {
			return err
		}
		if blockedByQuota {
			return errRuntimeQuotaBlocked
		}
		path = "/runtime/user/add"
	}
	calls := make([]agentPost, 0, len(inboundTags))
	for _, inboundTag := range inboundTags {
		calls = append(calls, agentPost{path, map[string]string{"email": user.Email, "uuid": user.UUID, "inbound_tag": inboundTag}})
		if pair != nil {
			calls = append(calls, agentPost{"/runtime/user/add", map[string]string{"email": pair.Email, "uuid": pair.UUID, "inbound_tag": inboundTag}})
		}
	}
	if !enable {
		for _, inboundTag := range others {
			if !slices.Contains(inboundTags, inboundTag) {
				calls = append(calls, agentPost{path, map[string]string{"email": user.Email, "uuid": user.UUID, "inbound_tag": inboundTag}})
			}
		}
	}
	a.log().Debug("applying runtime user operation", "server", srv.Name, "host", srv.Host, "username", user.Username, "email", user.Email, "inbounds", strings.Join(inboundTags, ","), "operation", path)
	// Runtime operations are a best-effort fast path. If one inbound fails after earlier inbounds changed,
	// callers fall back to a full deploy to reconcile live Xray state from local policy.
	if _, err := a.postRemoteAgentAll(srv, calls...); err != nil {
		return err
	}
	a.log().Info("runtime user operation applied", "server", srv.Name, "username", user.Username, "email", user.Email, "inbounds", strings.Join(inboundTags, ","), "operation", path)
	return nil
}

// recordDirectProxyRoutes records the routes after a deploy outside of ha-apply. Routes
// shrink only when the live entry is verified to use exactly the new backends; until then
// a detached backend stays routed and keeps its pool service user.
func (a *App) recordDirectProxyRoutes(srv model.Server, backends []model.Server) error {
	if !srv.IsProxy() {
		return nil
	}
	routed, err := a.store.ProxyRoutes(a.ctx, srv.ID)
	if err != nil {
		return err
	}
	ids := serverIDs(backends)
	shrinks := slices.ContainsFunc(routed, func(id int64) bool { return !slices.Contains(ids, id) })
	if shrinks && a.verifyHAEntry(srv, backends) != nil {
		fmt.Fprintf(a.output(), "warning: %s could not be verified with its new backends; removed backends keep serving it until `xraykeeper server ha-apply %s` succeeds\n", srv.Name, srv.Name)
		return nil
	}
	return a.recordProxyRoutes(srv, backends)
}

// recordProxyRoutes saves the backends that a deployed entry routes to. Backends it
// no longer routes to may then drop the pool service user.
func (a *App) recordProxyRoutes(srv model.Server, backends []model.Server) error {
	if !srv.IsProxy() {
		return nil
	}
	return a.store.SetProxyRoutes(a.ctx, srv.ID, serverIDs(backends))
}

func serverIDs(servers []model.Server) []int64 {
	ids := make([]int64, 0, len(servers))
	for _, server := range servers {
		ids = append(ids, server.ID)
	}
	return ids
}
