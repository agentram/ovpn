package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"ovpn/internal/doctor"
	"ovpn/internal/model"
)

// newServerDisableCmd builds `server disable`, which takes a server out of use locally.
func (a *App) newServerDisableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "disable <server>",
		Short: "Take a server out of use without contacting it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			if err := a.deliveryHostGuard(*srv, "taking it out of use"); err != nil {
				return err
			}
			deps, err := a.store.ServerDependents(a.ctx, srv.ID)
			if err != nil {
				return err
			}
			if len(deps.Proxies) > 0 {
				return fmt.Errorf("server %s is a backend of HA proxy %s; detach it first with `ovpn server backend detach`", srv.Name, strings.Join(deps.Proxies, ", "))
			}
			if a.dryRun {
				fmt.Fprintf(a.output(), "dry-run: would take server %s out of use\n", srv.Name)
				a.dryRunSummary()
				return nil
			}
			srv.Enabled = false
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "server %s is out of use: user changes and subscriptions skip it\n", srv.Name)
			fmt.Fprintf(a.output(), "warning: the server was not contacted; while it runs, it keeps serving the users it has, also those you remove later. Stop it with `ovpn server cleanup %s`\n", srv.Name)
			return nil
		},
	}
}

// newServerEnableCmd builds `server enable`, which takes a server back into use.
func (a *App) newServerEnableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "enable <server>",
		Short: "Take a server back into use with the current users",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			if srv.Enabled {
				fmt.Fprintf(a.output(), "server %s is already in use\n", srv.Name)
				return nil
			}
			removed, err := a.takeServerIntoUse(*srv)
			if err != nil {
				return err
			}
			if a.dryRun {
				fmt.Fprintf(a.output(), "dry-run: would take server %s into use\n", srv.Name)
			} else {
				fmt.Fprintf(a.output(), "server %s is in use again\n", srv.Name)
			}
			if len(removed) > 0 {
				fmt.Fprintf(a.output(), "users that no other server in use has are removed from it: %s\n", strings.Join(removed, ", "))
			}
			if a.dryRun {
				a.dryRunSummary()
				return nil
			}
			next := "ovpn deploy "
			if srv.LastDeployAt == nil {
				next = "ovpn server init "
			}
			fmt.Fprintf(a.output(), "run `%s%s` to give the server the current users\n", next, srv.Name)
			return nil
		},
	}
}

// checkWaitingUsers warns when the server has not applied every saved user change.
func (a *App) checkWaitingUsers(srv model.Server) (doctor.Check, bool) {
	pending, err := a.store.ListPendingUserChanges(a.ctx, srv.ID)
	if err != nil || len(pending) == 0 {
		return doctor.Check{}, false
	}
	seen := map[string]bool{}
	var names []string
	for _, p := range pending {
		if !seen[p.Username] {
			seen[p.Username] = true
			names = append(names, p.Username)
		}
	}
	return doctor.Check{
		Name:    "User changes",
		Status:  doctor.StatusWarn,
		Message: "saved user changes wait for this server",
		Details: []string{"users: " + strings.Join(names, ", ")},
		Hint:    fmt.Sprintf("Run `ovpn deploy %s` to apply them.", srv.Name),
	}, true
}
