package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/realitytarget"
	"xraykeeper/internal/ssh"

	"github.com/spf13/cobra"
)

const realityTargetCheckName = "REALITY target"

func (a *App) newServerRealityCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "reality", Short: "Check and choose the site behind REALITY"}
	cmd.AddCommand(a.newServerRealityCheckCmd(), a.newServerRealitySuggestCmd())
	return cmd
}

func (a *App) newServerRealityCheckCmd() *cobra.Command {
	var target, serverName string
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:          "check <server>",
		Short:        "Check a REALITY target from this computer and from the server",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			checked, err := realityTargetFromFlags(*srv, target, serverName)
			if err != nil {
				return err
			}
			result := a.checkRealityTargets(*srv, []realitytarget.Target{checked})[0]
			change := realityTargetCommand(*srv, result.Target)
			if result.Status == realitytarget.StatusProblem || checked == currentRealityTarget(*srv) {
				change = ""
			}
			report := struct {
				Server string `json:"server"`
				realitytarget.Result
				Command string `json:"command,omitempty"`
			}{srv.Name, result, change}
			a.sharedData, _ = json.Marshal(report)
			if jsonOutput {
				raw, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(a.output(), string(raw))
			} else {
				fmt.Fprint(a.output(), formatRealityResult(result))
				a.printRealityChange(*srv, change)
				if result.Status != realitytarget.StatusOK {
					fmt.Fprintf(a.output(), "\nTo compare other sites, run `xraykeeper server reality suggest %s`.\n", srv.Name)
				}
			}
			if result.Status == realitytarget.StatusProblem {
				return fmt.Errorf("%s is not a working REALITY target for %s", result.Address, srv.Name)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&target, "target", "", "Site to check as host or host:port (default: the target of the server)")
	cmd.Flags().StringVar(&serverName, "server-name", "", "REALITY SNI/serverName (default: the host of --target)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print the result as JSON")
	return cmd
}

func (a *App) newServerRealitySuggestCmd() *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:          "suggest <server>",
		Short:        "Check known sites from both ends and suggest a REALITY target",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			report := a.suggestRealityTarget(*srv)
			a.sharedData, _ = json.Marshal(report)
			if jsonOutput {
				raw, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(a.output(), string(raw))
				return nil
			}
			a.printRealitySuggestion(*srv, report)
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print the result as JSON")
	return cmd
}

func usesRealityTarget(srv model.Server) bool {
	return srv.IsTransportProfileEnabled(model.TransportProfileRealityTCPVision)
}

func currentRealityTarget(srv model.Server) realitytarget.Target {
	host, port := splitRealityTargetHostPort(srv.RealityTarget)
	return realitytarget.Target{
		Address:    net.JoinHostPort(host, cmp.Or(port, "443")),
		ServerName: cmp.Or(strings.TrimSpace(srv.RealityServerName), host),
	}
}

func realityTargetFromFlags(srv model.Server, target, serverName string) (realitytarget.Target, error) {
	serverName = strings.TrimSpace(serverName)
	if serverName != "" {
		if err := validateRealityServerName(serverName); err != nil {
			return realitytarget.Target{}, err
		}
	}
	if strings.TrimSpace(target) != "" {
		address, host, err := normalizeRealityTarget(target)
		return realitytarget.Target{Address: address, ServerName: cmp.Or(serverName, host)}, err
	}
	if !usesRealityTarget(srv) {
		return realitytarget.Target{}, fmt.Errorf("server %s does not use REALITY; name a site with --target", srv.Name)
	}
	current := currentRealityTarget(srv)
	current.ServerName = cmp.Or(serverName, current.ServerName)
	return current, nil
}

// checkRealityTargets looks at the targets from this computer and from the server at the same
// time. It changes nothing, and the server needs no XrayKeeper on it yet.
func (a *App) checkRealityTargets(srv model.Server, targets []realitytarget.Target) []realitytarget.Result {
	fromServer := make(chan []realitytarget.View, 1)
	go func() {
		fromServer <- a.realityTargetsFromServer(a.newRunner("server.reality"), sshFromServer(srv), targets, true)
	}()
	computer := realitytarget.FromComputer(a.ctx, targets, a.realityCheckOptions)
	server := <-fromServer
	results := make([]realitytarget.Result, len(targets))
	for i, target := range targets {
		results[i] = realitytarget.NewResult(target, computer[i], server[i])
	}
	return results
}

func (a *App) realityTargetsFromServer(runner *ssh.Runner, cfg ssh.Config, targets []realitytarget.Target, frontPage bool) []realitytarget.View {
	// The checks of all targets run at the same time: 8 s for the handshake and 8 s for the page.
	limit := 10
	if frontPage {
		limit = 20
	}
	res, err := a.execRemote(runner, cfg, time.Duration(limit+10)*time.Second, withRemoteTimeout(limit, realitytarget.ServerScript(targets, frontPage)))
	if err == nil {
		return realitytarget.ParseServer(targets, res.Stdout)
	}
	a.log().Debug("REALITY target not checked from the server", "error", err)
	views := make([]realitytarget.View, len(targets))
	for i := range views {
		views[i] = realitytarget.NotChecked("the check could not run on the server")
	}
	return views
}

// realitySuggestion is what a suggestion is based on. Nothing is changed: Command is the
// command that would apply it.
type realitySuggestion struct {
	Server     string                 `json:"server"`
	Current    *realitytarget.Result  `json:"current,omitempty"`
	Candidates []realitytarget.Result `json:"candidates"`
	Suggested  *realitytarget.Target  `json:"suggested,omitempty"`
	Reason     string                 `json:"reason,omitempty"`
	Command    string                 `json:"command,omitempty"`
}

// suggestRealityTarget checks the current target and the known sites, and picks the best of
// the sites. The server may be one that is not installed yet.
func (a *App) suggestRealityTarget(srv model.Server) realitySuggestion {
	report := realitySuggestion{Server: srv.Name}
	current := currentRealityTarget(srv)
	var targets []realitytarget.Target
	inUse := usesRealityTarget(srv) && strings.TrimSpace(srv.RealityTarget) != ""
	if inUse {
		targets = append(targets, current)
	}
	for _, candidate := range realitytarget.Candidates {
		if !slices.Contains(targets, candidate) {
			targets = append(targets, candidate)
		}
	}
	results := a.checkRealityTargets(srv, targets)
	if inUse {
		report.Current = &results[0]
		if !slices.Contains(realitytarget.Candidates, current) {
			results = results[1:]
		}
	}
	report.Candidates = realitytarget.Rank(results)
	if best, ok := realitytarget.Suggest(report.Candidates); ok {
		report.Suggested, report.Reason = &best.Target, realitytarget.Reason(best)
		if !inUse || best.Target != current {
			report.Command = realityTargetCommand(srv, best.Target)
		}
	}
	return report
}

func realityTargetCommand(srv model.Server, target realitytarget.Target) string {
	command := fmt.Sprintf("xraykeeper server set-reality-target %s %s", srv.Name, target.Address)
	if host, _, err := net.SplitHostPort(target.Address); err == nil && host != target.ServerName {
		command += " --server-name " + target.ServerName
	}
	return command
}

func (a *App) printRealityChange(srv model.Server, command string) {
	if command == "" {
		return
	}
	fmt.Fprintf(a.output(), "\nNothing was changed. To use this site:\n  %s\n  xraykeeper deploy %s\nThen send new REALITY links: the old ones stop working with the deploy. Subscriptions update themselves.\n", command, srv.Name)
}

func (a *App) printRealitySuggestion(srv model.Server, report realitySuggestion) {
	out := a.output()
	if report.Current != nil {
		fmt.Fprintln(out, "Now in use:")
		fmt.Fprint(out, formatRealityResult(*report.Current))
		fmt.Fprintln(out)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "SITE\tRESULT\tFROM SERVER\tFROM THIS COMPUTER\tREMARKS")
	for _, result := range report.Candidates {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", result.Address, realityStatusText(result.Status), realityViewText(result.Server), realityViewText(result.Computer), realityRemarks(result))
	}
	_ = w.Flush()
	switch {
	case report.Suggested == nil:
		fmt.Fprintln(out, "\nNo site passed all checks from both ends, so none is suggested. Check another one with `xraykeeper server reality check "+srv.Name+" --target <host>`.")
	case report.Command == "":
		fmt.Fprintf(out, "\nSuggested: keep %s. %s\n", report.Suggested.Address, report.Reason)
	default:
		fmt.Fprintf(out, "\nSuggested: %s. %s\n", report.Suggested.Address, report.Reason)
		if report.Current != nil && report.Current.Status == realitytarget.StatusOK {
			fmt.Fprintf(out, "The current target works too, so there is no need to change it.\n")
		}
		a.printRealityChange(srv, report.Command)
	}
}

var realityCheckLabels = map[string]string{
	realitytarget.CheckConnection:  "Connection",
	realitytarget.CheckTLS:         "TLS",
	realitytarget.CheckKeyExchange: "Key exchange",
	realitytarget.CheckHTTP2:       "HTTP/2",
	realitytarget.CheckCertificate: "Certificate",
	realitytarget.CheckRedirect:    "Redirect",
	realitytarget.CheckCDN:         "Network",
}

func realityStatusText(status realitytarget.Status) string {
	return strings.ToUpper(strings.ReplaceAll(string(status), "_", " "))
}

func realityViewText(view realitytarget.View) string {
	text := realityStatusText(view.Status)
	if view.HandshakeMS != nil {
		text += fmt.Sprintf(", %d ms", *view.HandshakeMS)
	}
	return text
}

func realityRemarks(result realitytarget.Result) string {
	var remarks []string
	for _, view := range []realitytarget.View{result.Server, result.Computer} {
		findings := view.Findings()
		if view.Status == realitytarget.StatusNotChecked && len(findings) == 0 {
			findings = slices.DeleteFunc(slices.Clone(view.Checks), func(check realitytarget.Check) bool {
				return check.Status != realitytarget.StatusNotChecked || check.Name == realitytarget.CheckRedirect || check.Name == realitytarget.CheckCDN
			})
		}
		for _, check := range findings {
			if !slices.Contains(remarks, check.Message) {
				remarks = append(remarks, check.Message)
			}
		}
	}
	return cmp.Or(strings.Join(remarks, "; "), "-")
}

func formatRealityResult(result realitytarget.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "REALITY target %s with the name %s: %s\n", result.Address, result.ServerName, realityStatusText(result.Status))
	for _, end := range []struct {
		title string
		view  realitytarget.View
	}{{"From the server", result.Server}, {"From this computer", result.Computer}} {
		fmt.Fprintf(&b, "%s: %s\n", end.title, realityViewText(end.view))
		for _, check := range end.view.Checks {
			fmt.Fprintf(&b, "  [%s] %s: %s\n", realityStatusText(check.Status), realityCheckLabels[check.Name], check.Message)
		}
	}
	if result.Computer.Status == realitytarget.StatusProblem && result.Server.Status != realitytarget.StatusProblem {
		b.WriteString("Only this computer sees a problem. If your users are in the same network, they may see it too.\n")
	}
	return b.String()
}

// checkRealityTarget looks at the target from the server only, with one TLS handshake. The site
// is not ours and may be slow for a moment, so the check never fails the report.
func (a *App) checkRealityTarget(runner *ssh.Runner, cfg ssh.Config, srv model.Server) doctor.Check {
	target := currentRealityTarget(srv)
	view := a.realityTargetsFromServer(runner, cfg, []realitytarget.Target{target}, false)[0]
	check := doctor.Check{
		Name:    realityTargetCheckName,
		Status:  doctor.StatusPass,
		Message: "the site works as a REALITY target",
		Details: []string{"target=" + target.Address, "server_name=" + target.ServerName},
	}
	switch view.Status {
	case realitytarget.StatusOK:
	case realitytarget.StatusNotChecked:
		check.Status = doctor.StatusSkip
		check.Message = "not checked"
	default:
		check.Status = doctor.StatusWarn
		check.Message = "the site has a problem, so clients may fail to connect or the server may stand out"
		check.Hint = fmt.Sprintf("Run `xraykeeper server reality check %s`, then `xraykeeper server reality suggest %s` to compare other sites.", srv.Name, srv.Name)
	}
	for _, item := range view.Checks {
		if item.Name != realitytarget.CheckRedirect && item.Name != realitytarget.CheckCDN {
			check.Details = append(check.Details, fmt.Sprintf("%s=%s: %s", item.Name, item.Status, item.Message))
		}
	}
	return check
}
