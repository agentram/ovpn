package cli

import (
	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/jedib0t/go-pretty/v6/text"

	"xraykeeper/internal/model"
)

type serverProfileRow struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Port        int    `json:"port"`
	Enabled     bool   `json:"enabled"`
	Primary     bool   `json:"primary"`
	Description string `json:"description"`
}

func serverProfileRows(srv model.Server, enabled map[string]bool) []serverProfileRow {
	profiles := model.SupportedTransportProfiles()
	rows := make([]serverProfileRow, 0, len(profiles))
	primary := srv.NormalizedPrimaryProfile()
	for _, profile := range profiles {
		rows = append(rows, serverProfileRow{
			Name: profile.Name, Status: profile.Status, Port: profile.Port,
			Enabled: enabled[profile.Name], Primary: primary == profile.Name,
			Description: profile.Description,
		})
	}
	return rows
}

func renderServerProfileTable(srv model.Server, enabled map[string]bool) string {
	tw := table.NewWriter()
	tw.SetStyle(table.StyleRounded)
	tw.SetColumnConfigs([]table.ColumnConfig{
		{Name: "Description", WidthMax: 58, WidthMaxEnforcer: text.WrapSoft},
	})
	tw.AppendHeader(table.Row{"Profile", "Status", "Port", "Enabled", "Primary", "Description"})
	for _, p := range serverProfileRows(srv, enabled) {
		tw.AppendRow(table.Row{
			p.Name,
			p.Status,
			p.Port,
			yesDash(p.Enabled),
			yesDash(p.Primary),
			p.Description,
		})
	}
	return tw.Render()
}

func yesDash(v bool) string {
	if v {
		return "yes"
	}
	return "-"
}
