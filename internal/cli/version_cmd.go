package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"xraykeeper/internal/version"
)

// versionCmd prints the pinned CLI version.
func (a *App) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "version",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{"xraykeeper.local-state": "none"},
		Short:       "Print pinned xraykeeper version",
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Fprintln(a.output(), version.Current())
			return nil
		},
	}
}
