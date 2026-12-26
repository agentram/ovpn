package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"xraykeeper/internal/subscription"
)

const subscriptionInfoFile = "subscription-info.json"

var errSubscriptionInfo = errors.New("SUBSCRIPTION_INFO_INVALID")

func (a *App) subscriptionInfoPath() string {
	return filepath.Join(a.dataDir, "delivery", subscriptionInfoFile)
}

// readSubscriptionInfo returns the contact and the announcement for all managed subscriptions.
func (a *App) readSubscriptionInfo() (subscription.Info, error) {
	file, err := os.Open(a.subscriptionInfoPath())
	if errors.Is(err, os.ErrNotExist) {
		return subscription.Info{}, nil
	}
	if err != nil {
		return subscription.Info{}, errSubscriptionInfo
	}
	defer file.Close()
	var info subscription.Info
	raw, err := io.ReadAll(io.LimitReader(file, 16<<10))
	if err != nil || json.Unmarshal(raw, &info) != nil || info.Validate() != nil {
		return subscription.Info{}, errSubscriptionInfo
	}
	return info, nil
}

// infoForNewAccess returns nil for a damaged file: a contact is no reason to refuse access.
func (a *App) infoForNewAccess() *subscription.Info {
	info, err := a.readSubscriptionInfo()
	if err != nil {
		a.log().Warn("the support contact and the announcement are damaged; access is issued without them", "code", "SUBSCRIPTION_INFO_INVALID")
		fmt.Fprintln(a.output(), "warning: the saved support contact and announcement cannot be read; save them again with `xraykeeper subscription set-info`")
		return nil
	}
	return &info
}

func (a *App) writeSubscriptionInfo(info subscription.Info) error {
	path := a.subscriptionInfoPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateClientConfig(path, append(raw, '\n'))
}

// publishSubscriptionInfo puts the saved contact and announcement into the bundles that differ.
func (a *App) publishSubscriptionInfo(store *subscription.Store, bundles []subscription.Bundle) (bool, error) {
	info, err := a.readSubscriptionInfo()
	if err != nil {
		return false, err
	}
	changed, failures := false, error(nil)
	// The page of a disabled subscription shows the contact too.
	for _, bundle := range bundles {
		updated, err := store.SetInfo(bundle.ID, info)
		changed = changed || updated
		failures = errors.Join(failures, err)
	}
	return changed, failures
}

// deliverSubscriptionInfo publishes the saved values without asking the VPN servers for anything.
func (a *App) deliverSubscriptionInfo() error {
	store, err := subscription.Open(a.managedBundleDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer store.Close()
	bundles, err := store.Managed()
	if err != nil {
		return err
	}
	changed, err := a.publishSubscriptionInfo(store, bundles)
	if held, heldErr := a.store.DeliveryHeld(a.ctx); heldErr != nil || held {
		if heldErr == nil {
			heldErr = errDeliveryHeld
		}
		return errors.Join(err, heldErr)
	}
	// Also without a change: an earlier copy to the server may have failed.
	return errors.Join(err, a.refreshDelivery(changed, false))
}

func (a *App) printSubscriptionInfo(info subscription.Info) {
	a.sharedData, _ = json.Marshal(info)
	for _, row := range []struct{ name, value string }{
		{"support contact", info.SupportURL}, {"web page", info.PageURL}, {"announcement", info.Announce},
	} {
		if row.value == "" {
			row.value = "—"
		}
		fmt.Fprintf(a.output(), "%s: %s\n", row.name, row.value)
	}
}

func (a *App) newSubscriptionInfoCmd() *cobra.Command {
	return &cobra.Command{Use: "info", Short: "Show the support contact and the announcement of managed subscriptions", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			info, err := a.readSubscriptionInfo()
			if err != nil {
				return err
			}
			a.printSubscriptionInfo(info)
			return nil
		},
	}
}

func (a *App) newSubscriptionSetInfoCmd() *cobra.Command {
	var wanted subscription.Info
	cmd := &cobra.Command{Use: "set-info", Short: "Tell users of managed subscriptions whom to ask and what is planned", Args: cobra.NoArgs,
		Long: "Apps show the support contact, the web page and the announcement next to the profiles, and the\nsubscription page shows them too. A value that is not given stays; an empty value (\"\") removes it.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.dryRun {
				return errors.New("subscription set-info does not support --dry-run")
			}
			info, err := a.readSubscriptionInfo()
			if err != nil {
				// Saving again is the way out of a damaged file.
				info = subscription.Info{}
			}
			given := false
			for _, field := range []struct {
				flag     string
				from, to *string
				validate func(string) error
			}{
				{"support-url", &wanted.SupportURL, &info.SupportURL, subscription.ValidateInfoURL},
				{"web-page-url", &wanted.PageURL, &info.PageURL, subscription.ValidateInfoURL},
				{"announce", &wanted.Announce, &info.Announce, subscription.ValidateAnnounce},
			} {
				if !cmd.Flags().Changed(field.flag) {
					continue
				}
				given = true
				value := strings.TrimSpace(*field.from)
				if value != "" {
					if err := field.validate(value); err != nil {
						return &codedError{code: "INVALID_PARAMS", detail: fmt.Errorf("--%s: %w", field.flag, err)}
					}
				}
				*field.to = value
			}
			if !given {
				return &codedError{code: "INVALID_PARAMS", detail: errors.New("give at least one of --support-url, --web-page-url and --announce")}
			}
			if err := a.writeSubscriptionInfo(info); err != nil {
				return err
			}
			if err := a.deliverSubscriptionInfo(); err != nil {
				return fmt.Errorf("saved, but users do not see it yet; run `xraykeeper subscription sync` later: %w", err)
			}
			a.printSubscriptionInfo(info)
			fmt.Fprintln(a.output(), "Apps show it after they refresh the subscription.")
			return nil
		},
	}
	cmd.Flags().StringVar(&wanted.SupportURL, "support-url", "", "HTTPS address where users get help, such as https://t.me/example")
	cmd.Flags().StringVar(&wanted.PageURL, "web-page-url", "", "HTTPS address of your web page for users")
	cmd.Flags().StringVar(&wanted.Announce, "announce", "", "One line of news for users, at most 200 characters")
	return cmd
}
