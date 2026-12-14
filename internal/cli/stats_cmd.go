package cli

import (
	"encoding/json"
	"fmt"
	neturl "net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"ovpn/internal/model"
)

// statsCmd builds the `stats` command group for viewing and syncing traffic stats.
func (a *App) statsCmd() *cobra.Command {
	var server string
	var day string
	var asJSON bool

	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Show/sync traffic stats",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			trimmedServer, err := requiredFlagValue("--server", server)
			if err != nil {
				return err
			}
			server = trimmedServer
			srv, err := a.store.GetServerByName(a.ctx, server)
			if err != nil {
				return err
			}
			// One connection reads both; an agent older than per-profile usage answers 404.
			replies := a.getRemoteAgentAll(*srv, a.agentURL("/stats/total"), a.agentURL("/stats/profiles"))
			if replies[0].err != nil {
				return replies[0].err
			}
			body := replies[0].body
			a.log().Debug("stats total fetched", "server", srv.Name, "bytes", len(body))
			var rows []model.UserTraffic
			if err := json.Unmarshal(body, &rows); err != nil {
				return err
			}
			report := statsReport{Server: srv.Name, Users: rows}
			if report.Users == nil {
				report.Users = []model.UserTraffic{}
			}
			var profiles model.ProfileUsageReport
			if replies[1].err != nil || json.Unmarshal(replies[1].body, &profiles) != nil {
				report.ProfilesCode = "AGENT_UPDATE_REQUIRED"
			} else {
				if profiles.Profiles == nil {
					profiles.Profiles = []model.ProfileUsage{}
				}
				report.Profiles = &profiles
			}
			if asJSON {
				raw, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(a.output(), string(raw))
				return nil
			}
			fmt.Fprintln(a.output(), renderTrafficTotalsTable(rows))
			fmt.Fprintln(a.output(), renderProfileUsage(report, srv.Name))
			return nil
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "Server name")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print user totals and per-profile usage as JSON")
	_ = cmd.MarkFlagRequired("server")

	userCmd := &cobra.Command{
		Use:   "user",
		Short: "Show daily per-user traffic",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			trimmedServer, err := requiredFlagValue("--server", server)
			if err != nil {
				return err
			}
			server = trimmedServer
			day = strings.TrimSpace(day)
			if day == "" {
				day = time.Now().UTC().Format("2006-01-02")
			} else if _, err := time.Parse("2006-01-02", day); err != nil {
				return fmt.Errorf("--date must be YYYY-MM-DD")
			}
			srv, err := a.store.GetServerByName(a.ctx, server)
			if err != nil {
				return err
			}
			url := a.agentURL("/stats/daily?date=" + neturl.QueryEscape(day))
			body, err := a.fetchRemoteAgent(*srv, "GET", url, nil)
			if err != nil {
				return err
			}
			a.log().Debug("stats daily fetched", "server", srv.Name, "date", day, "bytes", len(body))
			var rows []model.UserTraffic
			if err := json.Unmarshal(body, &rows); err != nil {
				return err
			}
			fmt.Fprintln(a.output(), renderDailyTrafficTable(rows, day))
			return nil
		},
	}
	userCmd.Flags().StringVar(&server, "server", "", "Server name")
	userCmd.Flags().StringVar(&day, "date", "", "Date YYYY-MM-DD")
	_ = userCmd.MarkFlagRequired("server")

	syncCmd := &cobra.Command{
		Use:   "sync",
		Short: "Collect remote totals and cache in local SQLite",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			trimmedServer, err := requiredFlagValue("--server", server)
			if err != nil {
				return err
			}
			server = trimmedServer
			srv, err := a.store.GetServerByName(a.ctx, server)
			if err != nil {
				return err
			}
			body, err := a.fetchRemoteAgent(*srv, "GET", a.agentURL("/stats/total"), nil)
			if err != nil {
				return err
			}
			a.log().Debug("stats sync fetched", "server", srv.Name, "bytes", len(body))
			var rows []model.UserTraffic
			if err := json.Unmarshal(body, &rows); err != nil {
				return err
			}
			now := time.Now().UTC().Truncate(time.Hour)
			for _, r := range rows {
				r.ServerID = srv.ID
				r.WindowType = "total"
				r.WindowStart = now
				if err := a.store.UpsertStatsCache(a.ctx, r); err != nil {
					return err
				}
			}
			fmt.Fprintf(a.output(), "synced %d rows\n", len(rows))
			return nil
		},
	}
	syncCmd.Flags().StringVar(&server, "server", "", "Server name")
	_ = syncCmd.MarkFlagRequired("server")

	cmd.AddCommand(userCmd, syncCmd)
	return cmd
}

// statsReport is the JSON form of `ovpn stats`. Profiles holds aggregates only.
type statsReport struct {
	Server       string                    `json:"server"`
	Users        []model.UserTraffic       `json:"users"`
	Profiles     *model.ProfileUsageReport `json:"profiles"`
	ProfilesCode string                    `json:"profiles_code,omitempty"`
}
