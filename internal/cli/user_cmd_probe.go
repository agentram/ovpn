package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/spf13/cobra"

	"xraykeeper/internal/app"
	"xraykeeper/internal/model"
	"xraykeeper/internal/probe"
)

func (a *App) newUserProbeCmd() *cobra.Command {
	var server, username, profile string
	var jsonOutput, allProfiles bool
	speedURL := app.SpeedURL
	opts := probe.Options{}
	cmd := &cobra.Command{
		Use: "probe", Short: "Check HTTPS traffic through a user's client configuration", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.dryRun {
				return fmt.Errorf("user probe sends traffic; --dry-run is not supported")
			}
			if err := opts.Validate(); err != nil {
				return err
			}
			if cmd.Flags().Changed("speed-url") {
				if !allProfiles {
					return fmt.Errorf("--speed-url works only with --all-profiles")
				}
				if check := opts; speedURL != "" {
					if check.URL = speedURL; check.Validate() != nil {
						return fmt.Errorf("--speed-url must be an absolute HTTPS URL without credentials or a fragment")
					}
				}
			}
			srv, err := a.store.GetServerByName(a.ctx, server)
			if err != nil {
				return err
			}
			user, err := a.store.GetUser(a.ctx, srv.ID, username)
			if err != nil {
				return err
			}
			if allProfiles {
				return a.compareProfiles(*srv, *user, opts, speedURL, jsonOutput)
			}
			result, checkErr := app.CheckClient(a.ctx, *srv, *user, profile, opts)
			if checkErr != nil && result.ErrorCode == "" {
				return checkErr
			}
			if jsonOutput {
				if err := json.NewEncoder(a.output()).Encode(result); err != nil {
					return err
				}
			} else if result.Success {
				fmt.Fprintf(a.output(), "traffic probe passed: HTTP %d, %d bytes, %d ms (TTFB %d ms)\n", result.StatusCode, result.Bytes, result.DurationMS, result.TTFBMS)
			} else {
				fmt.Fprintf(a.output(), "traffic probe failed: %s (%d ms)\n", result.ErrorCode, result.DurationMS)
			}
			return checkErr
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "Server name")
	cmd.Flags().StringVar(&username, "username", "", "Username")
	cmd.Flags().StringVar(&profile, "profile", "", "Transport profile (default: server primary profile)")
	cmd.Flags().BoolVar(&allProfiles, "all-profiles", false, "Compare all enabled profiles: works or not, delay and speed")
	cmd.Flags().StringVar(&speedURL, "speed-url", speedURL, "With --all-profiles: HTTPS file of up to 16 MiB for the speed; empty skips it")
	cmd.MarkFlagsMutuallyExclusive("profile", "all-profiles")
	cmd.Flags().StringVar(&opts.URL, "url", "https://example.com/", "HTTPS URL to request through the tunnel")
	cmd.Flags().IntVar(&opts.ExpectedStatus, "expect-status", 200, "Required HTTP response status")
	cmd.Flags().DurationVar(&opts.Timeout, "timeout", 20*time.Second, "Overall probe timeout (maximum 5m)")
	cmd.Flags().Int64Var(&opts.MaxBodyBytes, "max-bytes", 1<<20, "Maximum response body bytes (maximum 16 MiB)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print a credential-free JSON result")
	_ = cmd.MarkFlagRequired("server")
	_ = cmd.MarkFlagRequired("username")
	return cmd
}

// compareProfiles shows which profile works and how well from this computer.
func (a *App) compareProfiles(srv model.Server, user model.User, opts probe.Options, speedURL string, jsonOutput bool) error {
	checks, err := app.CompareProfiles(a.ctx, srv, user, opts, speedURL)
	if err != nil {
		return err
	}
	report := struct {
		Server   string             `json:"server"`
		Profiles []app.ProfileCheck `json:"profiles"`
	}{srv.Name, checks}
	if a.sharedData, err = json.Marshal(report); err != nil {
		return err
	}
	tw := table.NewWriter()
	tw.SetStyle(table.StyleRounded)
	tw.AppendHeader(table.Row{"Profile", "Port", "Result", "Delay", "Speed"})
	failed, skipped := 0, false
	for _, check := range checks {
		row := table.Row{check.Profile, fmt.Sprintf("%d/%s", check.Port, check.Network), "works", fmt.Sprintf("%d ms", check.TTFBMS), "-"}
		switch {
		case !check.Checked:
			row[2], row[3], skipped = "not checked", "-", true
		case !check.Success:
			row[2], row[3] = "does not work: "+strings.ReplaceAll(check.ErrorCode, "_", " "), "-"
			failed++
		case check.SpeedMbps > 0:
			row[4] = fmt.Sprintf("%.1f Mbit/s", check.SpeedMbps)
		}
		tw.AppendRow(row)
	}
	if jsonOutput {
		if err := json.NewEncoder(a.output()).Encode(report); err != nil {
			return err
		}
	} else {
		fmt.Fprintln(a.output(), tw.Render())
		if skipped {
			fmt.Fprintf(a.output(), "%s is not checked: %v\n", model.TransportProfilePlainXHTTP, probe.ErrRefused)
		}
		fmt.Fprintln(a.output(), "This is the view from the network of this computer. People in other networks can see another picture.")
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d profiles do not work from here; look at the port in both firewalls and run `xraykeeper doctor %s`", failed, len(checks), srv.Name)
	}
	return nil
}
