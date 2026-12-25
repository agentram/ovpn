package cli

import (
	"fmt"
	"slices"

	"xraykeeper/internal/ha"
	"xraykeeper/internal/model"

	"github.com/spf13/cobra"
)

// The operation coordinator expands this command into backend-first checkpoints.
func (a *App) newServerHAApplyCmd() *cobra.Command {
	return &cobra.Command{Use: "ha-apply <server>", Short: "Apply HA backends, then the proxy, then removed backends, stopping on a failed dependency", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if a.operationTarget == 0 {
			if !a.dryRun {
				return fmt.Errorf("HA application requires a reviewed operation plan")
			}
			proxy, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			backends, err := a.attachedBackendServers(*proxy)
			if err != nil {
				return err
			}
			draining, err := a.store.ListDrainingBackendServers(a.ctx, proxy.ID)
			if err != nil {
				return err
			}
			nodes, err := ha.Plan(*proxy, backends, draining)
			if err != nil {
				return err
			}
			for i, node := range nodes {
				switch {
				case node.ID == proxy.ID && len(backends) == 0:
					fmt.Fprintf(a.output(), "%d. apply %s with no backends: it stops routing\n", i+1, node.Name)
				case slices.ContainsFunc(draining, func(s model.Server) bool { return s.ID == node.ID }):
					fmt.Fprintf(a.output(), "%d. apply %s: removes the pool service user\n", i+1, node.Name)
				default:
					fmt.Fprintf(a.output(), "%d. apply %s\n", i+1, node.Name)
				}
			}
			return nil
		}
		server, err := a.store.GetServerByID(a.ctx, a.operationTarget)
		if err != nil {
			return err
		}
		a.haApply = true
		defer func() { a.haApply = false }()
		return a.initOrDeployServer(*server, server.LastDeployAt == nil)
	}}
}
