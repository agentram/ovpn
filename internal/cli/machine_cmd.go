package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"xraykeeper/internal/app"
	"xraykeeper/internal/machine"
	"xraykeeper/internal/machine/protocol"
)

func (a *App) machineCmd() *cobra.Command {
	var stdio bool
	var requestedProtocol int
	cmd := &cobra.Command{Use: "machine", Short: "Serve the local desktop JSON-lines protocol", Args: cobra.NoArgs,
		// The worker serves many jobs for as long as Desk runs: each job opens and closes
		// its own SSH connections (deskControl.BeginJob), so none outlives its job.
		Annotations: map[string]string{"xraykeeper.local-state": "none", sshMuxAnnotation: "per-job"}, SilenceErrors: true, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !stdio || requestedProtocol != protocol.Version || a.dryRun {
				return fmt.Errorf("machine requires --stdio --protocol %d and does not support --dry-run", protocol.Version)
			}
			backend := app.NewDesktopService(cmd.Context(), a.dataDir)
			control := &deskControl{dataDir: a.dataDir, template: a, interactive: true}
			backend.AttachControl(cmd.Context(), control)
			refreshCtx, stop := context.WithCancel(cmd.Context())
			defer stop()
			go control.watchManagedSubscriptions(refreshCtx)
			defer backend.Close()
			return machine.Serve(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), backend)
		}}
	cmd.Flags().BoolVar(&stdio, "stdio", false, "Use bounded JSON lines on stdin/stdout")
	cmd.Flags().IntVar(&requestedProtocol, "protocol", 0, "Required machine protocol version")
	return cmd
}
