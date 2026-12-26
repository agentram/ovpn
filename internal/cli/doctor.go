package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

type doctorOptions struct {
	jsonOutput  bool
	includeLogs bool
	tail        int
}

type agentHealth struct {
	OK               bool   `json:"ok"`
	Service          string `json:"service"`
	XrayAPI          string `json:"xray_api"`
	XrayAPIReachable *bool  `json:"xray_api_reachable,omitempty"`
	LastCollectAt    string `json:"last_collect_at,omitempty"`
	LastResetAt      string `json:"last_reset_at,omitempty"`
	DBPath           string `json:"db_path,omitempty"`
}

// doctorCmd builds the `doctor` command that runs end-to-end diagnostics against a server.
func (a *App) doctorCmd() *cobra.Command {
	var opts doctorOptions
	cmd := &cobra.Command{
		Use:   "doctor <server>",
		Short: "Run diagnostics for a server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.tail <= 0 {
				return errors.New("--tail must be > 0")
			}
			report, err := a.runDoctor(args[0], opts)
			verboseOutput := a.verbose || a.debug || strings.EqualFold(a.logLevel, "debug")
			if printErr := printDoctorReport(report, opts.jsonOutput, verboseOutput, a.output()); printErr != nil {
				return printErr
			}
			if err != nil {
				return err
			}
			if report.OverallStatus == doctor.StatusFail {
				return errors.New("doctor detected failing checks")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&opts.jsonOutput, "json", false, "Print diagnostics report as JSON")
	cmd.Flags().BoolVar(&opts.includeLogs, "include-logs", false, "Include recent logs from remote services")
	cmd.Flags().IntVar(&opts.tail, "tail", 100, "Number of log lines per service when --include-logs is used")
	return cmd
}

// runDoctor executes the local and remote diagnostic checks for a server and returns the assembled report.
func (a *App) runDoctor(serverName string, opts doctorOptions) (doctor.Report, error) {
	report := doctor.NewReport(serverName)
	srv, err := a.store.GetServerByName(a.ctx, serverName)
	if err != nil {
		report.Add(doctor.Check{
			Name:    "Local config sanity",
			Status:  doctor.StatusFail,
			Message: "server not found in local state",
			Details: []string{err.Error()},
			Hint:    "Run `xraykeeper server list` and register the server with `xraykeeper server add` if missing.",
		})
		addRemoteSkips(&report, true)
		report.Finalize()
		return report, err
	}

	report.Add(checkLocalConfig(*srv))
	report.Add(a.checkProxyTopology(*srv))
	report.Add(a.doctorUserNames(*srv))
	if check, waits := a.checkWaitingUsers(*srv); waits {
		report.Add(check)
	}
	if check, differ := a.checkUserLists(); differ {
		report.Add(check)
	}
	report.Add(a.checkWorkspaceCopy())
	if held, err := a.store.DeliveryHeld(a.ctx); err == nil && held {
		report.Add(doctor.Check{Name: "Subscriptions after an import", Status: doctor.StatusWarn, Message: "not sent to the server: the workspace came from a copy, and nobody confirmed yet that it is complete",
			Hint: "Compare `xraykeeper user list` with the people who should have access. Then run `xraykeeper subscription sync`: it replaces the subscriptions on the server."})
	}
	delivery, deliveryErr := a.store.SubscriptionDelivery(a.ctx, srv.ID)
	cfg := sshFromServer(*srv)
	runner := a.newRunner("doctor")

	sshCheck, sshOK := a.checkSSH(runner, cfg)
	report.Add(sshCheck)
	if !sshOK {
		// Stop remote checks early when SSH is broken; keep report readable with explicit skips.
		addRemoteSkips(&report, false)
		if delivery {
			report.Add(doctor.Check{Name: deliveryCheckName, Status: doctor.StatusSkip, Message: "skipped due previous failure"})
		}
		if usesSelfSNIProfile(*srv) {
			report.Add(doctor.Check{Name: certificateCheckName, Status: doctor.StatusSkip, Message: "skipped due previous failure"})
		}
		if usesRealityTarget(*srv) {
			report.Add(doctor.Check{Name: realityTargetCheckName, Status: doctor.StatusSkip, Message: "skipped due previous failure"})
		}
		report.Finalize()
		return report, nil
	}

	add := func(check func(*ssh.Runner, ssh.Config) doctor.Check) func() doctor.Check {
		return func() doctor.Check { return check(runner, cfg) }
	}
	addServer := func(check func(*ssh.Runner, ssh.Config, model.Server) doctor.Check) func() doctor.Check {
		return func() doctor.Check { return check(runner, cfg, *srv) }
	}
	checks := []func() doctor.Check{add(a.checkSudo), add(a.checkDocker), addServer(a.checkDeployFiles)}
	serviceUsers, err := a.vpnServiceUsers(*srv)
	if err != nil {
		identity := doctor.Check{
			Name:    identityCheckName,
			Status:  doctor.StatusFail,
			Message: "backend proxy relay identity is misconfigured in local state",
			Details: []string{err.Error()},
			Hint:    "Re-attach the backend to a proxy or set proxy_service_uuid before deploying HA.",
		}
		checks = append(checks, func() doctor.Check { return identity })
	} else if len(serviceUsers) > 0 {
		checks = append(checks, addServer(a.checkProxyServiceRuntimeIdentity))
	}
	checks = append(checks, addServer(a.checkComposeState))
	if srv.IsTransportProfileEnabled(model.TransportProfileVLESSEncXHTTP) {
		checks = append(checks, add(a.checkVLESSEncryptionProfilePort))
	}
	checks = append(checks, add(a.checkXrayConfig), addServer(a.checkAgentHealth))
	switch {
	case deliveryErr != nil:
		checks = append(checks, func() doctor.Check {
			return doctor.Check{
				Name:    deliveryCheckName,
				Status:  doctor.StatusFail,
				Message: "subscription delivery state could not be read from local state",
				Details: []string{deliveryErr.Error()},
			}
		})
	case delivery:
		checks = append(checks, addServer(a.checkSubscriptionDelivery))
	}
	if usesSelfSNIProfile(*srv) {
		checks = append(checks, addServer(a.checkCertificate))
	}
	if usesRealityTarget(*srv) {
		checks = append(checks, addServer(a.checkRealityTarget))
	}
	checks = append(checks, add(a.checkDisk), addServer(a.checkVersions))
	for _, check := range runReadOnly(a.ctx, checks) {
		report.Add(check)
	}

	if opts.includeLogs {
		logs := a.collectDoctorLogs(*srv, opts.tail)
		if len(logs) > 0 {
			report.Logs = logs
		}
	}

	report.Finalize()
	return report, nil
}

// maxParallelChecks stays below the default sshd limit of 10 sessions per connection and
// keeps the load on a small server low.
const maxParallelChecks = 4

// runReadOnly runs checks that change nothing and returns their results in order. They run
// at the same time only as sessions of one shared connection, which the caller has already
// opened; without connection reuse each would log in on its own, so they run in turn.
func runReadOnly[T any](ctx context.Context, checks []func() T) []T {
	results := make([]T, len(checks))
	if ssh.MuxFrom(ctx) == nil {
		for i, check := range checks {
			results[i] = check()
		}
		return results
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxParallelChecks)
	for i, check := range checks {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			results[i] = check()
		})
	}
	wg.Wait()
	return results
}

func (a *App) checkProxyTopology(srv model.Server) doctor.Check {
	check := doctor.Check{
		Name:    "Proxy topology",
		Status:  doctor.StatusPass,
		Message: "server role topology is coherent",
	}
	if !srv.IsProxy() {
		check.Details = []string{"role=" + srv.NormalizedRole()}
		return check
	}
	backends, err := a.attachedBackendServers(srv)
	if err != nil {
		check.Status = doctor.StatusFail
		check.Message = "proxy backend attachments could not be read"
		check.Details = []string{err.Error()}
		check.Hint = "Use `xraykeeper server backend list --proxy <server>` and repair local state."
		return check
	}
	if len(backends) == 0 {
		check.Status = doctor.StatusFail
		check.Message = "proxy has no attached backends"
		check.Hint = "Attach at least one vpn backend with `xraykeeper server backend attach --proxy <proxy> --backend <vpn>`."
		return check
	}
	if err := a.ensureVPNBackendsCompatible(backends); err != nil {
		check.Status = doctor.StatusFail
		check.Message = "attached backends are not parity-compatible"
		check.Details = []string{err.Error()}
		check.Hint = "Keep vless-reality-tcp-vision enabled on backend vpn servers and align their REALITY and proxy service UUID values."
		return check
	}
	var names []string
	for _, backend := range backends {
		names = append(names, backend.Name)
	}
	check.Details = []string{
		"role=proxy",
		"proxy_preset=" + srv.NormalizedProxyPreset(),
		fmt.Sprintf("backends=%s", strings.Join(names, ",")),
	}
	geodataDetails, geodataStale, err := a.proxyGeodataState(srv)
	if err != nil {
		check.Status = doctor.StatusFail
		check.Message = "proxy geodata assets are missing or unreadable"
		check.Details = append(check.Details, err.Error())
		check.Hint = "Run `xraykeeper config validate --server <proxy>` or deploy the proxy to refresh geodata assets."
		return check
	}
	check.Details = append(check.Details, geodataDetails...)
	if geodataStale {
		check.Status = doctor.StatusWarn
		check.Message = "proxy topology is coherent but geodata assets are stale"
		check.Hint = "Re-run proxy deploy or `xraykeeper config validate --server <proxy>` to refresh geodata assets."
	}
	return check
}

// printDoctorReport writes the diagnostics report as JSON or human-readable text.
func printDoctorReport(report doctor.Report, jsonOutput, verbose bool, writers ...io.Writer) error {
	out := outputOrDefault(writers)

	if jsonOutput {
		raw, err := report.JSON()
		if err != nil {
			return err
		}
		fmt.Fprintln(out, string(raw))
		return nil
	}
	fmt.Fprint(out, doctor.FormatHuman(report, verbose))
	return nil
}

// checkLocalConfig validates the locally stored server record before any remote calls.
func checkLocalConfig(srv model.Server) doctor.Check {
	check := doctor.Check{
		Name:    "Local config sanity",
		Status:  doctor.StatusPass,
		Message: "local server record looks valid",
		Details: []string{
			fmt.Sprintf("server=%s", srv.Name),
			fmt.Sprintf("host=%s", srv.Host),
			fmt.Sprintf("domain=%s", srv.Domain),
			fmt.Sprintf("ssh=%s:%d", srv.SSHUser, srv.SSHPort),
			fmt.Sprintf("xray_version=%s", srv.XrayVersion),
		},
	}
	if err := srv.Validate(); err != nil {
		check.Status = doctor.StatusFail
		check.Message = "local server record is invalid"
		check.Details = append(check.Details, "validation_error="+err.Error())
		check.Hint = "Fix server fields in local state or recreate the server entry."
		return check
	}
	var warns []string
	if srv.IsTransportProfileEnabled(model.TransportProfileRealityTCPVision) {
		minimum := srv.RealityMinClientVersion
		if minimum == "" {
			minimum = "not set (Xray 26.7.28 may refuse third-party client cores)"
		} else {
			warns = append(warns, "custom REALITY minimum client version is enabled; keep client TLS fingerprints current")
		}
		check.Details = append(check.Details, "reality_min_client_version="+minimum)
	}
	if srv.IsTransportProfileEnabled(model.TransportProfilePlainXHTTP) && !srv.IsTransportProfileEnabled(model.TransportProfileVLESSEncXHTTP) {
		warns = append(warns, "vless-xhttp-plain is not encrypted and newer apps refuse it, except XrayKeeper Tunnel; "+model.PlainXHTTPReplacement(srv))
	}
	if isFloatingXrayTag(srv.XrayVersion) {
		warns = append(warns, "xray_version uses a floating tag; pin an explicit version")
	}
	if strings.EqualFold(strings.TrimSpace(srv.Domain), strings.TrimSpace(srv.Host)) {
		warns = append(warns, "domain equals host; DNS-based camouflage is limited")
	}
	targetHost, targetPort := splitRealityTargetHostPort(srv.RealityTarget)
	if targetPort == "" {
		warns = append(warns, "reality_target has no explicit port; prefer host:443 for predictable fallback behavior")
	} else if targetPort != "443" {
		warns = append(warns, "reality_target uses non-443 port; this may look less realistic for TLS camouflage")
	}
	if strings.EqualFold(strings.TrimSpace(targetHost), strings.TrimSpace(srv.Host)) || strings.EqualFold(strings.TrimSpace(targetHost), strings.TrimSpace(srv.Domain)) {
		warns = append(warns, "reality_target points to this VPN host/domain; choose an external realistic target")
	}
	if targetHost != "" && strings.TrimSpace(srv.RealityServerName) != "" && !strings.EqualFold(strings.TrimSpace(targetHost), strings.TrimSpace(srv.RealityServerName)) {
		warns = append(warns, "reality_server_name differs from reality_target host; make sure the target certificate covers the configured serverName")
	}
	if len(warns) > 0 {
		check.Status = doctor.StatusWarn
		check.Message = "local server record is usable but has warnings"
		check.Details = append(check.Details, warns...)
	}
	return check
}

// isFloatingXrayTag reports whether floating xray tag.
func isFloatingXrayTag(tag string) bool {
	v := strings.ToLower(strings.TrimSpace(tag))
	switch v {
	case "", "latest", "main":
		return true
	}
	return strings.HasPrefix(v, "dev-")
}

// splitRealityTargetHostPort splits a REALITY target into host and port, defaulting the port to 443.
func splitRealityTargetHostPort(raw string) (string, string) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return "", ""
	}
	if strings.HasPrefix(target, "[") {
		closing := strings.LastIndex(target, "]")
		if closing > 1 {
			host := strings.TrimSpace(target[1:closing])
			rest := strings.TrimSpace(target[closing+1:])
			if strings.HasPrefix(rest, ":") && len(rest) > 1 {
				return host, strings.TrimPrefix(rest, ":")
			}
			return host, ""
		}
	}
	if idx := strings.LastIndex(target, ":"); idx > 0 && idx < len(target)-1 && !strings.Contains(target[idx+1:], ":") {
		return strings.TrimSpace(target[:idx]), strings.TrimSpace(target[idx+1:])
	}
	return target, ""
}
