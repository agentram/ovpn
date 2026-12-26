package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"xraykeeper/internal/model"
)

func (a *App) newServerProfileCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Manage server transport profiles",
	}
	cmd.AddCommand(
		a.newServerProfileListCmd(),
		a.newServerProfileEnableCmd(),
		a.newServerProfileDisableCmd(),
		a.newServerProfileSwitchCmd(),
	)
	return cmd
}

func (a *App) newServerProfileListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list <server>",
		Short: "List transport profiles for a server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			enabled := map[string]bool{}
			for _, p := range srv.NormalizedEnabledProfiles() {
				enabled[p] = true
			}
			if a.internal {
				payload := struct {
					Profiles []serverProfileRow `json:"profiles"`
				}{Profiles: serverProfileRows(*srv, enabled)}
				a.sharedData, err = json.Marshal(payload)
				if err != nil {
					return err
				}
			}
			fmt.Fprintln(a.output(), renderServerProfileTable(*srv, enabled))
			return nil
		},
	}
}

func (a *App) newServerProfileEnableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "enable <server> <profile>",
		Short: "Enable a transport profile on a server",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			profile := model.NormalizeTransportProfile(args[1])
			if profile == "" {
				return unsupportedTransportProfileError(args[1])
			}
			if profile == model.TransportProfileVLESSEncXHTTP {
				if err := a.ensureVLESSEncryptionForServer(srv); err != nil {
					return err
				}
			}
			if profileConflictsOn443(srv.NormalizedEnabledProfiles(), profile) {
				return fmt.Errorf("profile %s conflicts with an enabled 443/tcp profile on %s; use `xraykeeper server profile switch %s %s` to make it primary and replace the conflicting profile, then redeploy", profile, srv.Name, srv.Name, profile)
			}
			if err := needsTLSProfile(*srv, profile); err != nil {
				return err
			}
			before := *srv
			profiles := append(srv.NormalizedEnabledProfiles(), profile)
			srv.EnabledProfiles = model.EnabledProfilesCSV(srv.NormalizedPrimaryProfile(), strings.Join(profiles, ","))
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "enabled profile %s on %s\n", profile, srv.Name)
			a.printPlainXHTTPNote(*srv, profile)
			a.printCertificateNote(*srv, profile)
			a.printPortNotes(before, *srv)
			fmt.Fprintln(a.output(), "redeploy the server before using generated links for newly enabled profiles")
			a.printProfileDeliveryNote(before, *srv, profile)
			return nil
		},
	}
}

func (a *App) newServerProfileDisableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "disable <server> <profile>",
		Short: "Disable a non-primary transport profile on a server",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			profile := model.NormalizeTransportProfile(args[1])
			if profile == "" {
				return unsupportedTransportProfileError(args[1])
			}
			primary := srv.NormalizedPrimaryProfile()
			if profile == primary {
				return fmt.Errorf("cannot disable primary profile %s on %s; switch primary first with `xraykeeper server profile switch %s <other-profile>`, then redeploy", profile, srv.Name, srv.Name)
			}
			current := srv.NormalizedEnabledProfiles()
			next := make([]string, 0, len(current))
			removed := false
			for _, item := range current {
				if item == profile {
					removed = true
					continue
				}
				next = append(next, item)
			}
			if !removed {
				fmt.Fprintf(a.output(), "profile %s is already disabled on %s\n", profile, srv.Name)
				return nil
			}
			if err := a.validateAttachedBackendProfiles(*srv, next); err != nil {
				return err
			}
			if profile == model.TransportProfileTLSSelfSNIWeb && srv.IsTransportProfileEnabled(model.TransportProfileXHTTPTLS) {
				return fmt.Errorf("profile %s works only next to %s; run `xraykeeper server profile disable %s %s` first", model.TransportProfileXHTTPTLS, profile, srv.Name, model.TransportProfileXHTTPTLS)
			}
			before := *srv
			srv.EnabledProfiles = model.EnabledProfilesCSV(primary, strings.Join(next, ","))
			warning, _, err := a.deliveryWarning(before, *srv)
			if err != nil {
				return err
			}
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "disabled profile %s on %s\n", profile, srv.Name)
			fmt.Fprintln(a.output(), "redeploy the server before assuming old links for this profile have stopped working")
			if warning != "" {
				fmt.Fprintf(a.output(), "warning: %s\n", warning)
			}
			return nil
		},
	}
}

func (a *App) newServerProfileSwitchCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "switch <server> <profile>",
		Short: "Set the primary transport profile for generated links",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			profile := model.NormalizeTransportProfile(args[1])
			if profile == "" {
				return unsupportedTransportProfileError(args[1])
			}
			if profile == model.TransportProfileVLESSEncXHTTP {
				if err := a.ensureVLESSEncryptionForServer(srv); err != nil {
					return err
				}
			}
			if err := needsTLSProfile(*srv, profile); err != nil {
				return err
			}
			enabled := model.EnabledProfilesCSV(profile, strings.Join(removeConflicting443Profiles(srv.NormalizedEnabledProfiles(), profile), ","))
			if err := a.validateAttachedBackendProfiles(*srv, strings.Split(enabled, ",")); err != nil {
				return err
			}
			before := *srv
			srv.PrimaryProfile = profile
			srv.EnabledProfiles = enabled
			warning, _, err := a.deliveryWarning(before, *srv)
			if err != nil {
				return err
			}
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "primary profile for %s: %s\n", srv.Name, profile)
			a.printPlainXHTTPNote(*srv, profile)
			a.printCertificateNote(*srv, profile)
			if before.IsTransportProfileEnabled(model.TransportProfileXHTTPTLS) && !srv.IsTransportProfileEnabled(model.TransportProfileXHTTPTLS) {
				fmt.Fprintf(a.output(), "note: %s is off too, because it works only next to the TLS profile\n", model.TransportProfileXHTTPTLS)
			}
			a.printPortNotes(before, *srv)
			fmt.Fprintln(a.output(), "redeploy the server before using generated links if the profile was not already live")
			a.printProfileDeliveryNote(before, *srv, profile)
			if warning != "" {
				fmt.Fprintf(a.output(), "warning: %s\n", warning)
			}
			return nil
		},
	}
}

func (a *App) printPlainXHTTPNote(srv model.Server, profile string) {
	if profile != model.TransportProfilePlainXHTTP {
		return
	}
	fmt.Fprintln(a.output(), model.PlainXHTTPOperatorNote)
	if !srv.IsTransportProfileEnabled(model.TransportProfileVLESSEncXHTTP) {
		fmt.Fprintln(a.output(), "note: "+model.PlainXHTTPReplacement(srv))
	}
}

// printPortNotes names the ports that a change of the profiles needs, and the links that it breaks.
func (a *App) printPortNotes(before, after model.Server) {
	for _, name := range after.NormalizedEnabledProfiles() {
		profile, _ := model.LookupTransportProfile(name)
		port, old := after.TransportProfilePort(name), before.TransportProfilePort(name)
		had := before.IsTransportProfileEnabled(name)
		if had && port == old {
			continue
		}
		if had {
			fmt.Fprintf(a.output(), "note: %s moves from %d/%s to %d/%s with the next deploy: links that people have for it stop working, subscriptions update themselves\n", name, old, profile.Network(), port, profile.Network())
		}
		if port != 443 || profile.Network() != "tcp" {
			a.printFirewallNote(after, profilePort{number: port, network: profile.Network()})
		}
	}
}

// printFirewallNote says whether a port is open, as far as the server knows it. The firewall in the
// panel of a provider cannot be seen from there.
func (a *App) printFirewallNote(srv model.Server, port profilePort) {
	public, ufw := fmt.Sprintf("%d/%s", port.number, port.network), ""
	if srv.LastDeployAt != nil && !a.dryRun && !a.offlineSSH {
		if state, err := a.portState(a.newReader(), sshFromServer(srv), port); err == nil {
			ufw = state["PORT_UFW"]
		}
	}
	switch ufw {
	case "allowed", "inactive", "unmanaged":
		fmt.Fprintf(a.output(), "port %s is open on the server; open it also in the panel of the provider if there is a firewall\n", public)
	case "blocked":
		fmt.Fprintf(a.output(), "port %s is closed on the server: run `ufw allow %s` there, or add it to xraykeeper_firewall_extra_%s_ports with Ansible. Open it also in the panel of the provider\n", public, public, port.network)
	default:
		fmt.Fprintf(a.output(), "open %s in the firewall of the server and of its provider; with the Ansible role add it to xraykeeper_firewall_extra_%s_ports\n", public, port.network)
	}
}

// printProfileDeliveryNote says how people get a profile that was turned on. Lists leave plain XHTTP
// out, and links with it work in few apps.
func (a *App) printProfileDeliveryNote(before, srv model.Server, profile string) {
	if before.IsTransportProfileEnabled(profile) || profile == model.TransportProfilePlainXHTTP {
		return
	}
	state, err := a.store.ServerDeployState(a.ctx, srv.ID)
	if err != nil {
		return
	}
	if state.Subscription != model.SubscriptionOff {
		fmt.Fprintln(a.output(), "people with a managed subscription get the profile with the next update after the deploy")
	} else {
		fmt.Fprintf(a.output(), "after the deploy send people a link: `xraykeeper user link --server %s --username <user> --profile %s`\n", srv.Name, profile)
	}
}

func unsupportedTransportProfileError(raw string) error {
	return fmt.Errorf("unsupported transport profile %q; supported profiles: %s", raw, model.SupportedTransportProfilesText())
}

// needsTLSProfile refuses XHTTP + TLS on a server where the TLS profile does not hold 443/tcp.
func needsTLSProfile(srv model.Server, profile string) error {
	if profile != model.TransportProfileXHTTPTLS || usesSelfSNIProfile(srv) {
		return nil
	}
	return fmt.Errorf("profile %s works only next to the TLS profile; run `xraykeeper server profile switch %s %s` first", profile, srv.Name, model.TransportProfileTLSSelfSNIWeb)
}

func profileConflictsOn443(enabled []string, profile string) bool {
	for _, item := range enabled {
		if isMutuallyExclusive443Profile(item) && isMutuallyExclusive443Profile(profile) && item != profile {
			return true
		}
	}
	return false
}

func removeConflicting443Profiles(enabled []string, profile string) []string {
	out := make([]string, 0, len(enabled))
	for _, item := range enabled {
		if isMutuallyExclusive443Profile(item) && isMutuallyExclusive443Profile(profile) && item != profile {
			continue
		}
		if item == model.TransportProfileXHTTPTLS && profile == model.TransportProfileRealityTCPVision {
			continue
		}
		out = append(out, item)
	}
	return out
}

func isMutuallyExclusive443Profile(profile string) bool {
	switch model.NormalizeTransportProfile(profile) {
	case model.TransportProfileRealityTCPVision, model.TransportProfileTLSSelfSNIWeb:
		return true
	default:
		return false
	}
}
