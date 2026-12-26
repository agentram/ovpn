package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"xraykeeper/internal/defaults"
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
				facts, err := a.store.ProfileFacts(a.ctx, srv.ID)
				if err != nil {
					return err
				}
				payload := struct {
					Profiles []serverProfileRow    `json:"profiles"`
					Options  []model.ProfileOption `json:"options"`
				}{serverProfileRows(*srv, enabled), srv.ProfileOptions(facts)}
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
			if err := a.checkProfileChange(*srv, model.ProfileEnable, profile); err != nil {
				return err
			}
			if profile == model.TransportProfileVLESSEncXHTTP {
				if err := a.ensureVLESSEncryptionForServer(srv); err != nil {
					return err
				}
			}
			before := *srv
			*srv = srv.WithProfileChange(model.ProfileEnable, profile)
			if err := a.warnOlderPrograms(*srv); err != nil {
				return err
			}
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "enabled profile %s on %s\n", profile, srv.Name)
			a.printPlainXHTTPNote(*srv, profile)
			a.printCertificateNote(*srv, profile)
			a.printOlderCoreNote(*srv, profile)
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
			if !srv.IsTransportProfileEnabled(profile) {
				fmt.Fprintf(a.output(), "profile %s is already disabled on %s\n", profile, srv.Name)
				return nil
			}
			if err := a.checkProfileChange(*srv, model.ProfileDisable, profile); err != nil {
				return err
			}
			before := *srv
			*srv = srv.WithProfileChange(model.ProfileDisable, profile)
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
			if err := a.checkProfileChange(*srv, model.ProfileMakeDefault, profile); err != nil {
				return err
			}
			if profile == model.TransportProfileVLESSEncXHTTP {
				if err := a.ensureVLESSEncryptionForServer(srv); err != nil {
					return err
				}
			}
			before := *srv
			*srv = srv.WithProfileChange(model.ProfileMakeDefault, profile)
			warning, _, err := a.deliveryWarning(before, *srv)
			if err != nil {
				return err
			}
			if err := a.warnOlderPrograms(*srv); err != nil {
				return err
			}
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "primary profile for %s: %s\n", srv.Name, profile)
			a.printPlainXHTTPNote(*srv, profile)
			a.printCertificateNote(*srv, profile)
			a.printOlderCoreNote(*srv, profile)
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

// warnOlderPrograms says before a new profile is saved that there is no way back to an older release. It
// refuses a server that cannot be saved first, so the warning never comes for nothing.
func (a *App) warnOlderPrograms(srv model.Server) error {
	if err := srv.Validate(); err != nil {
		return err
	}
	closes, err := a.store.ClosesToOlder(a.ctx, srv)
	if err != nil || !closes {
		return err
	}
	a.say(srv.Name, "from now on this workspace opens only in XrayKeeper %[1]s or later, also after the profile is turned off. The command line and XrayKeeper Desk before %[1]s refuse it, so update them on every computer that uses it", model.NewProfilesRelease)
	return nil
}

// printOlderCoreNote asks for a deploy when the agent on the server does not know the new profile.
func (a *App) printOlderCoreNote(srv model.Server, profile string) {
	meta, _ := model.LookupTransportProfile(profile)
	if meta.NeedsRelease == "" || srv.LastDeployAt == nil {
		return
	}
	core, err := a.deployedCore(srv.ID)
	if err != nil {
		return
	}
	if order, ok := defaults.CompareVersions(core, meta.NeedsRelease); core == "" || ok && order < 0 {
		fmt.Fprintf(a.output(), "note: %s runs an XrayKeeper before %s: deploy it now, because changes of users and limits can fail there until then\n", srv.Name, meta.NeedsRelease)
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

func (a *App) checkProfileChange(srv model.Server, change model.ProfileChange, profile string) error {
	facts, err := a.store.ProfileFacts(a.ctx, srv.ID)
	if err != nil {
		return err
	}
	return srv.CheckProfileChange(change, profile, facts)
}
