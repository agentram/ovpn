package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/spf13/cobra"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/version"
)

// updateCmd builds `update`, which only reports, and `update apply`, which updates servers.
func (a *App) updateCmd() *cobra.Command {
	var offline, jsonOutput bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Show which servers are behind this XrayKeeper release",
		Long: `Show which servers are behind this XrayKeeper release. Nothing is changed.

The command reads every enabled server over SSH and asks GitHub for the newest
XrayKeeper release; --offline skips the question to GitHub.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			servers, err := a.store.ListServers(a.ctx)
			if err != nil {
				return err
			}
			enabled := servers[:0]
			for _, srv := range servers {
				if srv.Enabled {
					enabled = append(enabled, srv)
				}
			}
			states, err := a.updateStates(enabled)
			if err != nil {
				return err
			}
			report := updateReport{CLI: version.Current(), Command: installedPackageCommand(), Servers: states}
			if report.Waiting, err = a.waitingNames(); err != nil {
				return err
			}
			if !offline {
				if report.Latest, err = latestRelease(a.ctx); err != nil {
					report.LatestError = "the newest release could not be read from GitHub"
				}
			}
			if jsonOutput {
				raw, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(a.output(), string(raw))
				return nil
			}
			fmt.Fprint(a.output(), report.text())
			if note := waitingNote(report.Waiting, "it is not in the list"); note != "" {
				fmt.Fprintln(a.output(), note)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&offline, "offline", false, "Do not ask GitHub for the newest XrayKeeper release")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print the report as JSON")
	cmd.AddCommand(a.updateApplyCmd())
	return cmd
}

func (a *App) updateApplyCmd() *cobra.Command {
	var all, dropOldClients bool
	cmd := &cobra.Command{
		Use:   "apply <server> [server...]",
		Short: "Back up and update servers one at a time; a failed update is rolled back",
		Long: `Update the named servers, or every enabled one with --all, to this XrayKeeper release.

Servers are updated one at a time: VPN servers first, pool entries last. Each one
is checked, backed up, updated and checked again. When a check fails, the server
returns to the backup and the remaining servers are not touched. --dry-run shows
the plan.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if all == (len(args) > 0) {
				return fmt.Errorf("name the servers to update or pass --all")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.operationTarget != 0 {
				srv, err := a.store.GetServerByID(a.ctx, a.operationTarget)
				if err != nil {
					return err
				}
				return a.updateServer(*srv)
			}
			targets, err := a.updateTargets(args, all, dropOldClients)
			if err != nil {
				return err
			}
			states, err := a.updateStates(targets)
			if err != nil {
				return err
			}
			fmt.Fprintln(a.output(), "Order of the update:")
			for i, u := range states {
				fmt.Fprintf(a.output(), "%d. %s\n", i+1, u.summary())
			}
			if note := a.leftOut(operations.Plan{Action: "update.apply", Request: operations.Request{Values: map[string]string{"all": strconv.FormatBool(all)}}}); note != "" {
				fmt.Fprintln(a.output(), note)
			}
			fmt.Fprintln(a.output(), "Nothing was changed. Run the command without --dry-run to update.")
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "Update every enabled server")
	cmd.Flags().BoolVar(&dropOldClients, "drop-old-clients", false, "Update Xray also on servers where it cuts off old client apps")
	return cmd
}

type updateReport struct {
	CLI         string         `json:"cli"`
	Latest      string         `json:"latest_release,omitempty"`
	LatestError string         `json:"latest_release_error,omitempty"`
	Command     string         `json:"update_command,omitempty"` // of the package manager, when one installed this CLI
	Servers     []serverUpdate `json:"servers"`
	Waiting     []string       `json:"waiting_servers,omitempty"` // adopted, and not accepted yet
}

// packageCommand names the update command of the package manager that installed the program at path.
// It is empty for an unpacked archive and for a downloaded .deb or .rpm, which no command updates.
func packageCommand(path string) string {
	path = strings.ToLower(strings.ReplaceAll(path, `\`, "/"))
	switch {
	case strings.Contains(path, "/cellar/xraykeeper/"):
		return "brew upgrade xraykeeper"
	case strings.Contains(path, "/scoop/apps/xraykeeper/"):
		return "scoop update xraykeeper"
	}
	return ""
}

func installedPackageCommand() string {
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return packageCommand(path)
}

func (c versionChange) String() string {
	return fmt.Sprintf("%s %s -> %s", c.Component, c.From, c.To)
}

func (u serverUpdate) summary() string {
	switch {
	case u.Note != "":
		return u.Name + ": " + u.Note
	case u.State == updateNotDeployed:
		return u.Name + ": not deployed yet"
	case u.State == updateCurrent:
		return u.Name + ": up to date"
	}
	changes := make([]string, 0, len(u.Changes))
	for _, change := range u.Changes {
		changes = append(changes, change.String())
	}
	return u.Name + ": " + strings.Join(changes, ", ")
}

func (r updateReport) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "This CLI is XrayKeeper %s", r.CLI)
	order, ok := defaults.CompareVersions(r.CLI, r.Latest)
	switch {
	case r.LatestError != "":
		fmt.Fprintf(&b, "; %s.\n", r.LatestError)
	case ok && order < 0:
		fmt.Fprintf(&b, "; %s is available: https://github.com/agentram/xraykeeper/releases/tag/%s\n", r.Latest, r.Latest)
		if r.Command != "" {
			fmt.Fprintf(&b, "Install it with `%s`, then run `xraykeeper update` again.\n", r.Command)
		} else {
			b.WriteString("Install it first, then run `xraykeeper update` again.\n")
		}
	case ok:
		b.WriteString(", the newest release.\n")
	default:
		b.WriteString(".\n")
	}
	if len(r.Servers) == 0 {
		b.WriteString("There are no enabled servers.\n")
		return b.String()
	}
	tw := table.NewWriter()
	tw.SetStyle(table.StyleRounded)
	tw.AppendHeader(table.Row{"Server", "Role", "State", "XrayKeeper", "Xray", "Other images"})
	var notes, behind []string
	for _, u := range r.Servers {
		core, xray, other := "-", "-", 0
		if u.State != updateNotDeployed && u.State != updateUnreachable {
			core, xray = "current", "current"
		}
		for _, change := range u.Changes {
			switch change.Component {
			case "xraykeeper":
				core = change.From + " -> " + change.To
			case "xray":
				xray = change.From + " -> " + change.To
			default:
				other++
			}
		}
		images := xray
		if images != "-" {
			images = "current"
		}
		if other > 0 {
			images = fmt.Sprintf("%d to update", other)
		}
		tw.AppendRow(table.Row{u.Name, u.Role, u.State, core, xray, images})
		if u.Note != "" {
			notes = append(notes, u.Name+": "+u.Note)
		}
		if u.OldClients {
			notes = append(notes, u.Name+": "+oldClientsNote)
		}
		for _, warning := range u.Security {
			notes = append(notes, "security: "+u.Name+": "+warning)
		}
		if u.RestartNeeded {
			notes = append(notes, u.Name+": the host waits for a restart to finish its system updates")
		}
		if u.State == updateAvailable {
			behind = append(behind, u.Name)
		}
	}
	b.WriteString(tw.Render() + "\n")
	for _, note := range notes {
		fmt.Fprintf(&b, "- %s\n", note)
	}
	if len(behind) > 0 {
		fmt.Fprintf(&b, "Update one server: xraykeeper update apply %s\n", behind[0])
		if len(behind) > 1 {
			b.WriteString("Update all of them, one at a time: xraykeeper update apply --all\n")
		}
	}
	return b.String()
}
