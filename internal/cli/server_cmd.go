package cli

import "github.com/spf13/cobra"

// serverCmd builds the `server` command group for managing servers.
func (a *App) serverCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "server", Short: "Manage servers"}
	cmd.AddCommand(
		a.newServerAddCmd(),
		a.newServerAdoptCmd(),
		a.newServerInspectCmd(),
		a.newServerTestCmd(),
		a.newServerSetSSHCmd(),
		a.newServerSetHostCmd(),
		a.newServerBackendCmd(),
		a.newServerHAApplyCmd(),
		a.newServerProfileCmd(),
		a.newServerInitCmd(),
		a.newServerSubscriptionCmd(),
		a.newServerDeliveryCmd(),
		a.newServerListCmd(),
		a.newServerSetXrayVersionCmd(),
		a.newServerSettingsCmd(),
		a.newServerSetSettingsCmd(),
		a.newServerTakeOverCmd(),
		a.newServerSetRealityTargetCmd(),
		a.newServerRealityCmd(),
		a.newServerSetRealityMinClientVersionCmd(),
		a.newServerSetCountryCmd(),
		a.newServerSetDomainCmd(),
		a.newServerCertificateCmd(),
		a.newServerStatusCmd(),
		a.newServerBackupCmd(),
		a.newServerRestoreCmd(),
		a.newServerLogsCmd(),
		a.newServerMonitorCmd(),
		a.newServerDisableCmd(),
		a.newServerEnableCmd(),
		a.newServerCleanupCmd(),
		a.newServerRemoveCmd(),
	)
	return cmd
}
