package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"xraykeeper/internal/subscription"
)

// runDelivery serves prepared subscription bundles in a separate container. It reads only the
// bundle and invitation directories and has no access to the agent database or Xray API.
func runDelivery(args []string) error {
	opts, err := parseDeliveryFlags(args)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return subscription.Serve(ctx, opts)
}

func parseDeliveryFlags(args []string) (subscription.ServeOptions, error) {
	opts := subscription.ServeOptions{}
	fs := flag.NewFlagSet("delivery", flag.ContinueOnError)
	fs.StringVar(&opts.Listen, "listen", "127.0.0.1:8088", "loopback listen address")
	fs.StringVar(&opts.Dir, "bundle-dir", "/srv/delivery/bundles", "prepared bundle directory")
	fs.StringVar(&opts.InviteDir, "invite-dir", "/srv/delivery/invites", "writable invitation directory")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	// A wrong address must not stop the delivery: the page then asks to copy it from the browser.
	opts.PublicURL, _ = subscription.ParsePublicOrigin(os.Getenv(subscription.PublicOriginEnv))
	return opts, opts.Validate()
}
