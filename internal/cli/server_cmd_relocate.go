package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"xraykeeper/internal/backup"
	"xraykeeper/internal/model"
	"xraykeeper/internal/store/local"
)

// newServerSetHostCmd moves a server record to a new address and keeps its identity:
// REALITY keys, VLESS encryption, profiles, domain and users stay unchanged.
func (a *App) newServerSetHostCmd() *cobra.Command {
	var host, fingerprint string
	var moveDomain, oldHostGone bool
	var port int
	cmd := &cobra.Command{
		Use:   "set-host <server>",
		Short: "Move a server to a new address and keep its users and keys",
		Args:  cobra.ExactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		srv, err := a.store.GetServerByName(a.ctx, args[0])
		if err != nil {
			return err
		}
		host = strings.TrimSpace(host)
		if host == "" {
			return fmt.Errorf("new address is required")
		}
		if strings.EqualFold(host, srv.Host) {
			return fmt.Errorf("server %s already uses %s", srv.Name, host)
		}
		servers, err := a.store.ListServers(a.ctx)
		if err != nil {
			return err
		}
		for _, other := range servers {
			if other.ID != srv.ID && strings.EqualFold(other.Host, host) {
				return fmt.Errorf("server %s already uses %s", other.Name, host)
			}
		}
		// Client links use the domain. When the domain is the old address itself, links must change too.
		domainIsHost := strings.EqualFold(strings.TrimSpace(srv.Domain), strings.TrimSpace(srv.Host))
		if domainIsHost && !moveDomain {
			return fmt.Errorf("client links of %s use the address %s; pass --move-domain to point them at %s (every user must refresh the subscription or import a new link)", srv.Name, srv.Host, host)
		}
		deps, err := a.store.ServerDependents(a.ctx, srv.ID)
		if err != nil {
			return err
		}
		candidate := *srv
		candidate.Host = host
		if domainIsHost {
			candidate.Domain = host
		}
		deliveryWarning, deliveryStops, err := a.deliveryWarning(*srv, candidate)
		if err != nil {
			return err
		}
		delivers, err := a.store.SubscriptionDelivery(a.ctx, srv.ID)
		if err != nil {
			return err
		}

		out := a.output()
		fmt.Fprintf(out, "address change for server %s\n", srv.Name)
		fmt.Fprintf(out, "- address: %s -> %s\n", srv.Host, host)
		if domainIsHost {
			fmt.Fprintf(out, "- client links: change (domain %s -> %s); users must refresh the subscription or import a new link\n", srv.Domain, host)
		} else {
			fmt.Fprintf(out, "- client links: unchanged (domain %s); point its DNS record at %s\n", srv.Domain, host)
		}
		fmt.Fprintf(out, "- kept: REALITY keys, VLESS encryption, profiles, %d users\n", deps.Users)
		if delivers {
			if oldHostGone {
				fmt.Fprintf(out, "- device activations: activations recorded on %s since the last sync are lost (--old-host-gone)\n", srv.Host)
			} else {
				fmt.Fprintf(out, "- device activations: copied from %s before the switch\n", srv.Host)
			}
		}
		if deliveryWarning != "" {
			fmt.Fprintf(out, "- warning: %s\n", deliveryWarning)
		}
		printSetHostNextSteps(out, *srv, deps, domainIsHost, deliveryStops, delivers)
		if a.dryRun {
			fmt.Fprintln(out, "dry-run: server address unchanged")
			return nil
		}
		if strings.TrimSpace(fingerprint) == "" {
			return fmt.Errorf("--trust-fingerprint is required; get it with `xraykeeper server inspect --host %s`", host)
		}

		if cmd.Flags().Changed("ssh-port") {
			if port < 1 || port > 65535 {
				return fmt.Errorf("invalid SSH port")
			}
			candidate.SSHPort = port
		}
		archive, _, err := backup.LocalBackup(a.dataDir, filepath.Join(a.dataDir, "backups"), backup.ReasonServer)
		if err != nil {
			return fmt.Errorf("local backup before address change: %w", err)
		}
		fmt.Fprintf(out, "local backup: %s\n", archive)
		if delivers && !oldHostGone {
			// Device activations live on the delivery host until the next sync. Once the record
			// points at the new address, nothing reads the old host again, so save them now.
			if err := a.pullDeliveryClaims(*srv); err != nil {
				return fmt.Errorf("save device activations from %s (pass --old-host-gone if it is unreachable; activations recorded there since the last sync are then lost): %w", srv.Host, err)
			}
			fmt.Fprintf(out, "device activations saved from %s\n", srv.Host)
		}
		candidate.SSHKnownHostsFile, err = a.trustServerHost(cmd, host, candidate.SSHPort, strings.TrimSpace(fingerprint))
		if err != nil {
			return err
		}
		candidate.SSHStrictHostKey = true
		if err := a.verifySSHAccess(candidate); err != nil {
			return err
		}
		if err := a.requireOwnServer(candidate); err != nil {
			return err
		}
		if err := a.store.UpdateServer(a.ctx, &candidate); err != nil {
			return err
		}
		fmt.Fprintf(out, "server %s now uses %s; SSH access verified\n", srv.Name, host)
		if deliveryWarning != "" {
			fmt.Fprintf(out, "warning: %s\n", deliveryWarning)
		}
		return nil
	}
	cmd.Flags().StringVar(&host, "host", "", "New server address")
	cmd.Flags().StringVar(&fingerprint, "trust-fingerprint", "", "Reviewed SHA256 host fingerprint of the new address")
	cmd.Flags().IntVar(&port, "ssh-port", 0, "SSH port of the new address, if it differs")
	cmd.Flags().BoolVar(&moveDomain, "move-domain", false, "Also move client links when the domain is the old address")
	cmd.Flags().BoolVar(&oldHostGone, "old-host-gone", false, "The old address is unreachable: do not save device activations recorded there")
	_ = cmd.MarkFlagRequired("host")
	return cmd
}

func printSetHostNextSteps(out io.Writer, srv model.Server, deps local.ServerDependents, linksChange, deliveryStops, delivers bool) {
	fmt.Fprintln(out, "next steps:")
	if deliveryStops {
		fmt.Fprintf(out, "- the install is refused while delivery is enabled; disable it first: `xraykeeper server delivery %s --disable`\n", srv.Name)
	}
	fmt.Fprintf(out, "- install the runtime on the new address with the stored keys and users: `xraykeeper server init %s`\n", srv.Name)
	if delivers && !deliveryStops && !linksChange {
		fmt.Fprintf(out, "- point the DNS record of %s at the new address right after the install: activations made on the old address after this change are not copied\n", srv.Domain)
	}
	for _, proxy := range deps.Proxies {
		fmt.Fprintf(out, "- HA proxy %s still points at the old address: `xraykeeper server ha-apply %s`\n", proxy, proxy)
	}
	if deps.SubscriptionNode && linksChange {
		fmt.Fprintf(out, "- republish the server in subscriptions after the deploy: `xraykeeper server subscription %s`\n", srv.Name)
	}
}

// newServerRemoveCmd removes a server from local state only. It never contacts the server,
// so it also works when the server is gone or SSH is unreachable.
func (a *App) newServerRemoveCmd() *cobra.Command {
	var confirm string
	var detachHA bool
	cmd := &cobra.Command{
		Use:   "remove <server>",
		Short: "Remove a server from local state without contacting it",
		Args:  cobra.ExactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		srv, err := a.store.GetServerByName(a.ctx, args[0])
		if err != nil {
			return err
		}
		deps, err := a.store.ServerDependents(a.ctx, srv.ID)
		if err != nil {
			return err
		}
		onlyHere, err := a.usersOnlyOnServer(*srv)
		if err != nil {
			return err
		}

		out := a.output()
		fmt.Fprintf(out, "removal plan for server %s (%s)\n", srv.Name, srv.Host)
		fmt.Fprintln(out, "- the server is not contacted; its runtime keeps running if it is still up")
		fmt.Fprintf(out, "- users on this server: %d (accounts on other servers are kept)\n", deps.Users)
		if len(onlyHere) > 0 {
			fmt.Fprintf(out, "- users that exist only here and will be deleted: %s\n", strings.Join(onlyHere, ", "))
			fmt.Fprintln(out, "  to keep them, add and deploy the replacement server first; deploy copies every user with the same credentials")
		}
		fmt.Fprintf(out, "- published in subscriptions: %v\n", deps.SubscriptionNode)
		if len(deps.Proxies) > 0 {
			fmt.Fprintf(out, "- backend of HA proxies: %s\n", strings.Join(deps.Proxies, ", "))
		}
		if len(deps.Backends) > 0 {
			fmt.Fprintf(out, "- HA proxy for backends: %s (the backends are kept)\n", strings.Join(deps.Backends, ", "))
		}
		fmt.Fprintf(out, "- local history removed: %d deploy revisions, %d backup records (backup files stay on disk)\n", deps.DeployRevisions, deps.BackupRecords)
		if err := a.deliveryHostGuard(*srv, "removal"); err != nil {
			return err
		}
		if len(deps.OnlyBackendOf) > 0 && !detachHA {
			return fmt.Errorf("server %s is the only backend of HA proxy %s; attach another backend first or pass --detach-ha", srv.Name, strings.Join(deps.OnlyBackendOf, ", "))
		}
		if a.dryRun {
			fmt.Fprintln(out, "dry-run: nothing removed")
			return nil
		}
		if confirm != srv.Name {
			return fmt.Errorf("type the server name to confirm: --confirm %s", srv.Name)
		}
		archive, _, err := backup.LocalBackup(a.dataDir, filepath.Join(a.dataDir, "backups"), backup.ReasonServer)
		if err != nil {
			return fmt.Errorf("local backup before removal: %w", err)
		}
		fmt.Fprintf(out, "local backup: %s\n", archive)
		if err := a.store.DeleteServerByName(a.ctx, srv.Name); err != nil {
			return fmt.Errorf("remove server %s: %w", srv.Name, err)
		}
		fmt.Fprintf(out, "server %s removed from local state\n", srv.Name)
		fmt.Fprintln(out, "next steps:")
		for _, proxy := range deps.Proxies {
			fmt.Fprintf(out, "- update HA proxy %s: `xraykeeper server ha-apply %s`\n", proxy, proxy)
		}
		if deps.SubscriptionNode {
			fmt.Fprintln(out, "- refresh subscriptions: `xraykeeper subscription sync`")
		}
		fmt.Fprintln(out, "- if the old host is still reachable, stop its runtime there; `xraykeeper server cleanup` needs the server record, so run it before removal")
		return nil
	}
	cmd.Flags().StringVar(&confirm, "confirm", "", "Server name, typed to confirm the removal")
	cmd.Flags().BoolVar(&detachHA, "detach-ha", false, "Allow removing the only backend of an HA proxy")
	return cmd
}

// usersOnlyOnServer lists usernames on srv whose identity no other server has.
func (a *App) usersOnlyOnServer(srv model.Server) ([]string, error) {
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	servers, err := a.store.ListServers(a.ctx)
	if err != nil {
		return nil, err
	}
	// A user is kept only when another server has the same identity, not just the same name.
	elsewhere := map[string]bool{}
	for _, other := range servers {
		if other.ID == srv.ID {
			continue
		}
		list, err := a.store.ListUsers(a.ctx, other.ID)
		if err != nil {
			return nil, err
		}
		for _, u := range list {
			elsewhere[u.Username+"\x00"+u.UUID] = true
		}
	}
	var out []string
	for _, u := range users {
		if !elsewhere[u.Username+"\x00"+u.UUID] {
			out = append(out, u.Username)
		}
	}
	sort.Strings(out)
	return out, nil
}
