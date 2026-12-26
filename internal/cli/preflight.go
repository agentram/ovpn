package cli

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/preflight"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/ssh"
)

const preflightTimeout = 45 * time.Second

// preflightServer checks in one read-only SSH call whether XrayKeeper can be installed on srv. The error
// is the SSH failure; everything the server itself lacks is in the report.
func (a *App) preflightServer(srv model.Server) (doctor.Report, error) {
	report := doctor.NewReport(srv.Name)
	runner := a.newRunner("preflight")
	if runner.DryRun && a.remoteExecHook == nil {
		report.Add(doctor.Check{ID: preflight.CheckSSH, Name: "SSH access", Status: doctor.StatusSkip, Message: "a dry run does not connect to the server"})
		report.Finalize()
		return report, nil
	}
	target := a.preflightTarget(srv)
	// The check must leave the server as it is, so root without sudo is handled by the script.
	ctx := a.ctx
	a.ctx = ssh.WithoutSudoHelper(ctx)
	defer func() { a.ctx = ctx }()
	facts := preflight.Facts{Before: time.Now()}
	res, err := a.execRemote(runner, sshFromServer(srv), preflightTimeout, preflight.Script(target.Ports))
	facts.Output, facts.After = res.Stdout, time.Now()
	if err != nil {
		text, _ := errtext.Lookup(errtext.Code(accessFailure(err)))
		report.Add(doctor.Check{
			ID: preflight.CheckSSH, Name: "SSH access", Status: doctor.StatusFail,
			Message: text.Cause,
			Details: []string{err.Error()},
			Hint:    text.Next,
		})
		report.Finalize()
		return report, err
	}
	report.Add(doctor.Check{ID: preflight.CheckSSH, Name: "SSH access", Status: doctor.StatusPass, Message: "logged in as " + srv.SSHUser})
	for _, check := range preflight.Checks(facts, target) {
		report.Add(check)
	}
	report.Finalize()
	return report, nil
}

// preflightTarget lists what the stack of srv takes on the server.
func (a *App) preflightTarget(srv model.Server) preflight.Target {
	// Every stack publishes 443, whichever profiles it has.
	target := preflight.Target{Ports: []preflight.Port{{Number: 443, Hint: "XrayKeeper needs this port."}}}
	for _, name := range srv.NormalizedEnabledProfiles() {
		profile, ok := model.LookupTransportProfile(name)
		number, udp := srv.TransportProfilePort(name), profile.Network() == "udp"
		if !ok || slices.ContainsFunc(target.Ports, func(p preflight.Port) bool { return p.Number == number && p.UDP == udp }) {
			continue
		}
		target.Ports = append(target.Ports, preflight.Port{
			Number: number,
			UDP:    udp,
			Hint:   fmt.Sprintf("Without this connection method the port is not needed: `xraykeeper server profile disable %s %s`.", srv.Name, profile.Name),
		})
	}
	settings, err := a.settingsOf(srv)
	if err != nil {
		settings = deploySettings{terminal: terminalSettings()}
	}
	if port, err := strconv.Atoi(settings.port(setAgentPort)); err == nil {
		target.Ports = append(target.Ports, preflight.Port{Number: port, Loopback: true, Hint: "Or choose another local port for XrayKeeper: `xraykeeper server set-settings <server> AGENT_HOST_PORT=<port>`."})
	}
	// Without a setting the programs follow the server, and the type of a supplied program is not known.
	if wanted := strings.TrimSpace(os.Getenv("XRAYKEEPER_AGENT_GOARCH")); wanted != "" && strings.TrimSpace(os.Getenv("XRAYKEEPER_AGENT_BINARY")) == "" {
		if arch, err := normalizedRuntimeGOARCH(wanted, "XRAYKEEPER_AGENT_GOARCH"); err == nil {
			target.Arch = arch
		}
	}
	return target
}

// notReadyError says why a server cannot be installed. Clients of the worker get a stable code.
type notReadyError struct {
	message string
	code    error
}

func (e *notReadyError) Error() string { return e.message }
func (e *notReadyError) Unwrap() error { return e.code }

// preflightError turns a failed report into an error, or returns nil.
func preflightError(report doctor.Report) error {
	if report.OverallStatus != doctor.StatusFail {
		return nil
	}
	code := operations.ErrServerNotReady
	var reasons []string
	for _, check := range report.Checks {
		if check.Status != doctor.StatusFail {
			continue
		}
		if check.ID == preflight.CheckAccess {
			// Clients already explain this code with the sudo rights that are missing.
			code = operations.ErrSSHAccessFailed
		}
		reasons = append(reasons, strings.ToLower(check.Name[:1])+check.Name[1:]+": "+check.Message)
	}
	return &notReadyError{message: "the server is not ready for installation; " + strings.Join(reasons, "; "), code: code}
}

// requireServerReady stops an installation before it changes a server that cannot take it.
// Warnings are printed and do not stop it.
func (a *App) requireServerReady(srv model.Server) error {
	if a.dryRun || a.offlineSSH {
		return nil
	}
	return progress.Step(a.ctx, srv.Name, "preflight", func() error {
		report, err := a.preflightServer(srv)
		if err != nil {
			return fmt.Errorf("check server %s before the installation: %w", srv.Name, err)
		}
		problems := report
		problems.Checks = slices.DeleteFunc(slices.Clone(report.Checks), func(c doctor.Check) bool { return c.Status == doctor.StatusPass })
		if len(problems.Checks) > 0 {
			fmt.Fprintln(a.output(), doctor.FormatHuman(problems, false))
		}
		if err := preflightError(report); err != nil {
			return err
		}
		fmt.Fprintln(a.output(), "server check passed")
		return nil
	})
}
