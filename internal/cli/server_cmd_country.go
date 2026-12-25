package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"xraykeeper/internal/model"
)

// parseCountry accepts a country code or "none".
func parseCountry(raw string) (string, error) {
	code := model.NormalizeCountry(raw)
	if code == "NONE" {
		code = ""
	}
	return code, model.ValidateCountry(code)
}

// newServerSetCountryCmd overrides the detected country. It changes only the names of
// published profiles, so it needs no deploy.
func (a *App) newServerSetCountryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set-country <server> <auto|code|none>",
		Short: "Set the country whose flag client profiles show",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			auto := strings.EqualFold(strings.TrimSpace(args[1]), "auto")
			var code string
			var err error
			if !auto {
				if code, err = parseCountry(args[1]); err != nil {
					return err
				}
			}
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			if auto {
				if code, err = a.lookupServerCountry(*srv); err != nil {
					return err
				}
			}
			if a.dryRun {
				fmt.Fprintf(a.output(), "dry-run: would set the country of %s: %s -> %s\n", srv.Name, countryText(srv.Country), countryText(code))
				return nil
			}
			if err := a.store.SetServerCountry(a.ctx, srv.ID, code, !auto); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "country of %s: %s\n", srv.Name, countryText(code))
			fmt.Fprintln(a.output(), "Run `xraykeeper subscription sync` to update published profiles; no deploy is needed and existing links stay valid.")
			return nil
		},
	}
}

func countryText(code string) string {
	if code == "" {
		return "none"
	}
	return strings.TrimSpace(model.CountryFlag(code) + " " + code)
}
