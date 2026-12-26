package cli

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"xraykeeper/internal/model"
)

var domainName = regexp.MustCompile(`^(?i:[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+(?i:[a-z][a-z0-9-]{0,61}[a-z0-9])$`)

// lookupHostFn is replaced in tests.
var lookupHostFn = net.DefaultResolver.LookupHost

// newServerSetDomainCmd gives a server that was added with its address a domain, or another one.
func (a *App) newServerSetDomainCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set-domain <server> <domain>",
		Short: "Set the domain that new client links use",
		Args:  cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			domain := strings.ToLower(strings.TrimSpace(args[1]))
			if !domainName.MatchString(domain) {
				return fmt.Errorf("%q is not a domain name; write it like vpn.example.com", args[1])
			}
			srv, err := a.store.GetServerByName(a.ctx, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			previous := srv.Domain
			if previous == domain {
				fmt.Fprintf(a.output(), "%s uses the domain %s already\n", srv.Name, domain)
				return nil
			}
			if usesSelfSNIProfile(*srv) {
				// Links carry the domain as the name in the certificate.
				if on, err := a.store.SubscriptionDelivery(a.ctx, srv.ID); err != nil {
					return err
				} else if on {
					return fmt.Errorf("%s delivers subscriptions at its domain; turn that off first with `xraykeeper server delivery %s --disable`", srv.Name, srv.Name)
				}
				return fmt.Errorf("%s uses its domain for the TLS profile and its certificate; run `xraykeeper server profile switch %s vless-reality-tcp-vision` and deploy before you change the domain", srv.Name, srv.Name)
			}
			if srv.IsTransportProfileEnabled(model.TransportProfileHysteria2) {
				return fmt.Errorf("%s uses its domain for Hysteria2 and its certificate; run `xraykeeper server profile disable %s hysteria2` and deploy before you change the domain", srv.Name, srv.Name)
			}
			before := *srv
			srv.Domain = domain
			warning, _, err := a.deliveryWarning(before, *srv)
			if err != nil {
				return err
			}
			if err := a.store.UpdateServer(a.ctx, srv); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "domain of %s: %s -> %s\n", srv.Name, previous, domain)
			if warning != "" {
				fmt.Fprintf(a.output(), "warning: %s\n", warning)
			}
			if !a.pointsTo(domain, srv.Host) {
				fmt.Fprintf(a.output(), "warning: %s does not point to %s yet; add this DNS record before you send new links\n", domain, srv.Host)
			}
			fmt.Fprintf(a.output(), "Run `xraykeeper deploy %s`. New links use the domain; links that people have keep working as long as %s leads to the server.\n", srv.Name, previous)
			return nil
		},
	}
}

// pointsTo reports whether the domain leads to an address of host.
func (a *App) pointsTo(domain, host string) bool {
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()
	want := []string{host}
	if net.ParseIP(host) == nil {
		want, _ = lookupHostFn(ctx, host)
	}
	got, _ := lookupHostFn(ctx, domain)
	return slices.ContainsFunc(got, func(address string) bool { return slices.Contains(want, address) })
}
