package cli

import (
	"fmt"
	"strconv"

	"github.com/jedib0t/go-pretty/v6/table"

	"xraykeeper/internal/model"
)

func renderTrafficTotalsTable(rows []model.UserTraffic) string {
	tw := table.NewWriter()
	tw.SetStyle(table.StyleRounded)
	tw.AppendHeader(table.Row{"Email", "Total", "Uplink", "Downlink"})
	for _, row := range rows {
		total := row.UplinkBytes + row.DownlinkBytes
		tw.AppendRow(table.Row{
			row.Email,
			formatTrafficBytes(total),
			formatTrafficBytes(row.UplinkBytes),
			formatTrafficBytes(row.DownlinkBytes),
		})
	}
	if len(rows) == 0 {
		tw.AppendRow(table.Row{"-", "-", "-", "-"})
	}
	return tw.Render()
}

func renderDailyTrafficTable(rows []model.UserTraffic, day string) string {
	tw := table.NewWriter()
	tw.SetStyle(table.StyleRounded)
	tw.AppendHeader(table.Row{"Email", "Date", "Total", "Uplink", "Downlink"})
	for _, row := range rows {
		total := row.UplinkBytes + row.DownlinkBytes
		tw.AppendRow(table.Row{
			row.Email,
			day,
			formatTrafficBytes(total),
			formatTrafficBytes(row.UplinkBytes),
			formatTrafficBytes(row.DownlinkBytes),
		})
	}
	if len(rows) == 0 {
		tw.AppendRow(table.Row{"-", day, "-", "-", "-"})
	}
	return tw.Render()
}

// renderProfileUsage prints the per-profile usage of `xraykeeper stats`.
func renderProfileUsage(report statsReport, server string) string {
	if report.Profiles == nil {
		if report.ProfilesCode == "AGENT_UPDATE_REQUIRED" {
			return fmt.Sprintf("usage per profile: unavailable; the agent on %s does not report it yet (`xraykeeper deploy %s` updates it)", server, server)
		}
		return fmt.Sprintf("usage per profile: unavailable; the agent on %s did not answer (see `xraykeeper doctor %s`)", server, server)
	}
	tw := table.NewWriter()
	tw.SetStyle(table.StyleRounded)
	tw.SetTitle("Usage per profile, " + report.Profiles.Date + " UTC")
	tw.AppendHeader(table.Row{"Profile", "Today", "Total", "Connections", "Blocked", "Active users"})
	count := func(v *int64) string {
		if v == nil {
			return "n/a"
		}
		return strconv.FormatInt(*v, 10)
	}
	for _, row := range report.Profiles.Profiles {
		name := row.Profile
		if name == "" {
			name = row.InboundTag
		}
		tw.AppendRow(table.Row{
			name,
			formatTrafficBytes(row.UplinkBytes + row.DownlinkBytes),
			formatTrafficBytes(row.TotalUplinkBytes + row.TotalDownlinkBytes),
			count(row.AcceptedConnections),
			count(row.BlockedConnections),
			count(row.ActiveUsers),
		})
	}
	if len(report.Profiles.Profiles) == 0 {
		tw.AppendRow(table.Row{"-", "-", "-", "-", "-", "-"})
	}
	out := tw.Render()
	if !report.Profiles.ConnectionsAvailable {
		out += "\nconnections and active users: unavailable (connection diagnostics are off on " + server + ")"
	}
	return out
}
