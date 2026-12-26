package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"xraykeeper/internal/backup"
	"xraykeeper/internal/defaults"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/subscription"
)

const (
	createSubscription  = "user.subscription.create"
	disableSubscription = "user.subscription.disable"
)

func subscriptionUserAction(action string) string {
	switch action {
	case createSubscription:
		return "user.add"
	case disableSubscription:
		return "user.disable"
	}
	return action
}

func hasSubscriptionUser(users []model.User, id int64, username string) bool {
	for _, user := range users {
		if user.ServerID == id && user.Username == username {
			return true
		}
	}
	return false
}

func (a *App) refreshManagedAfterOperation() {
	if err := a.syncManagedSubscriptions(); err != nil {
		a.log().Warn("managed subscription refresh will be retried", "code", "SUBSCRIPTION_SYNC_PENDING")
	}
}

func (d *deskControl) watchManagedSubscriptions(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := os.Stat(filepath.Join(d.dataDir, "delivery", "bundles")); err != nil {
				continue
			}
			if err := operations.WithWriter(d.dataDir, func() error {
				a, err := d.instance(ctx, operations.Target{ID: "workspace"}, "subscription.sync")
				if err != nil {
					return err
				}
				defer a.store.Close()
				return a.syncManagedSubscriptions()
			}); err != nil && ctx.Err() == nil && !errors.Is(err, operations.ErrBusy) {
				d.template.log().Warn("managed subscription refresh is pending", "code", "SUBSCRIPTION_SYNC_PENDING")
			}
		}
	}
}

func (a *App) managedBundleDir() string { return filepath.Join(a.dataDir, "delivery", "bundles") }
func (a *App) managedInviteDir() string { return filepath.Join(a.dataDir, "delivery", "invites") }

func subscriptionIdentity(uuid string) string {
	key := sha256.Sum256([]byte(uuid))
	return hex.EncodeToString(key[:])
}

type subscriptionNode struct {
	server model.Server
	users  map[string]bool
	// access holds each reported user's runtime expiry and quota state.
	access map[string]model.UserAccessStatus
	known  bool
	// noHysteria2 is set while a delivery server would refuse a list with that link.
	noHysteria2 bool
}

// oldDeliveryServer names a server that delivers subscriptions with a program that does not know
// Hysteria2 links yet. Such a program answers "not found" for a whole subscription with one.
func (a *App) oldDeliveryServer() (string, error) {
	hosts, err := a.store.SubscriptionDeliveryServers(a.ctx)
	if err != nil {
		return "", err
	}
	for _, host := range hosts {
		core, err := a.deployedCore(host.ID)
		if err != nil {
			return "", err
		}
		if order, ok := defaults.CompareVersions(core, model.NewProfilesRelease); core == "" || ok && order < 0 {
			return host.Name, nil
		}
	}
	return "", nil
}

func (a *App) loadSubscriptionNodes() ([]subscriptionNode, error) {
	servers, err := a.store.SubscriptionNodes(a.ctx)
	if err != nil {
		return nil, err
	}
	oldDelivery, err := a.oldDeliveryServer()
	if err != nil {
		return nil, err
	}
	var nodes []subscriptionNode
	for _, applied := range servers {
		node := subscriptionNode{server: applied, noHysteria2: oldDelivery != ""}
		if node.noHysteria2 && applied.IsTransportProfileEnabled(model.TransportProfileHysteria2) {
			a.log().Warn("subscriptions leave Hysteria2 out until the delivery server is deployed again", "server", applied.Name, "delivery", oldDelivery)
		}
		live, err := a.store.GetServerByID(a.ctx, applied.ID)
		if err != nil {
			return nil, err
		}
		// The country names profiles and changes nothing on the server, so it needs no deploy.
		node.server.Country = live.Country
		raw, err := a.fetchRemoteAgent(*live, "GET", a.agentURL("/users/status"), nil)
		var report model.UserStatusResponse
		if err == nil && json.Unmarshal(raw, &report) == nil && (report.Time != "" || report.Users != nil) {
			node.known = true
			node.users = make(map[string]bool, len(report.Users))
			node.access = make(map[string]model.UserAccessStatus, len(report.Users))
			for _, user := range report.Users {
				key := user.Username + "\x00" + subscriptionIdentity(user.UUID)
				node.access[key] = user
				// A quota-blocked identity is removed from the runtime until its usage drops.
				if user.EffectiveEnabled && user.HasRuntimeIdentity && !user.BlockedByQuota {
					node.users[key] = true
				}
			}
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func (a *App) managedEntries(bundle subscription.Bundle, nodes []subscriptionNode, labels subscriptionLabels) ([]subscription.Entry, error) {
	var entries []subscription.Entry
	for _, node := range nodes {
		srv := node.server
		user, err := a.store.GetUser(a.ctx, srv.ID, bundle.Owner)
		if isNotFoundErr(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if subscriptionIdentity(user.UUID) != bundle.ManagedKey || !effectiveUserEnabled(*user) {
			continue
		}
		if !node.known {
			// A transient management failure must not remove any last published route
			// for an otherwise eligible user. Never add a route without runtime evidence.
			for _, entry := range bundle.Entries {
				if entry.NodeID == srv.ID {
					entries = append(entries, entry)
				}
			}
			continue
		}
		if !node.users[bundle.Owner+"\x00"+bundle.ManagedKey] {
			continue
		}
		if validateClientCheckUser(srv, *user) != nil {
			continue
		}
		for _, profile := range deployableEnabledProfiles(srv) {
			if node.noHysteria2 && profile == model.TransportProfileHysteria2 {
				continue
			}
			link, err := buildUserProfileLink(srv, *user, profile)
			if err != nil {
				return nil, err
			}
			parsed, err := url.Parse(link)
			if err != nil {
				return nil, err
			}
			parsed.Fragment = labels.fragment(srv, profile)
			entries = append(entries, subscription.Entry{Link: parsed.String(), ExpiresAt: user.ExpiryDate, NodeID: srv.ID})
		}
	}
	return entries, nil
}

// managedStatus reports the owner's expiry and, with several servers, the quota of the
// published one with the least remaining traffic. Withdrawn servers count only when no
// profile is left. An unreachable server keeps its previously published usage.
func (a *App) managedStatus(bundle subscription.Bundle, nodes []subscriptionNode, entries []subscription.Entry, now time.Time) (*subscription.Status, error) {
	published := map[int64]bool{}
	for _, entry := range entries {
		published[entry.NodeID] = true
	}
	status := &subscription.Status{}
	report := func(nodeID, quota, used int64, at time.Time) {
		if len(entries) > 0 && !published[nodeID] ||
			status.QuotaBytes != nil && quota-used >= *status.QuotaBytes-*status.UsedBytes {
			return
		}
		status.NodeID, status.QuotaBytes, status.UsedBytes, status.UsageAt = nodeID, &quota, &used, &at
	}
	var expiry *time.Time
	assigned, unlimited, blocked := false, false, false
	for _, node := range nodes {
		user, err := a.store.GetUser(a.ctx, node.server.ID, bundle.Owner)
		if isNotFoundErr(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if subscriptionIdentity(user.UUID) != bundle.ManagedKey || !user.Enabled {
			continue
		}
		assigned = true
		if user.ExpiryDate == nil {
			unlimited = true
		} else if expiry == nil || user.ExpiryDate.After(*expiry) {
			at := user.ExpiryDate.UTC()
			expiry = &at
		}
		if !node.known {
			last := bundle.Status
			blocked = blocked || user.QuotaBlocked || last != nil && last.State == subscription.StateQuota
			if last != nil && last.NodeID == node.server.ID &&
				last.QuotaBytes != nil && last.UsedBytes != nil && last.UsageAt != nil {
				report(node.server.ID, *last.QuotaBytes, *last.UsedBytes, *last.UsageAt)
			}
			continue
		}
		row, ok := node.access[bundle.Owner+"\x00"+bundle.ManagedKey]
		if !ok {
			continue
		}
		blocked = blocked || row.BlockedByQuota
		if row.QuotaPolicyKnown && row.QuotaEnabled && row.Window30DQuotaByte > 0 {
			report(node.server.ID, row.Window30DQuotaByte, max(row.Window30DUsageByte, 0), now.UTC().Truncate(time.Second))
		}
	}
	if !assigned {
		return nil, nil
	}
	if !unlimited {
		status.ExpiresAt = expiry
	}
	switch {
	case len(entries) > 0:
		status.State = subscription.StateActive
	case model.IsExpiredAt(status.ExpiresAt, now):
		status.State = subscription.StateExpired
	case blocked:
		status.State = subscription.StateQuota
	}
	return status, nil
}

// usageRepublishInterval bounds how often usage alone causes a copy to the delivery hosts.
const usageRepublishInterval = 30 * time.Minute

type statusChange int

const (
	statusSame statusChange = iota
	statusUsage
	statusSignificant
)

// compareStatus tells whether a new status must be published at once: a changed state,
// expiry or quota, or usage reaching 80 % or 100 % of the quota. Falling usage and a
// switch to another server's quota wait for the usage interval, so a value that hovers
// around a limit does not cause a copy on every sync.
func compareStatus(previous, next *subscription.Status) statusChange {
	if previous == nil || next == nil {
		if previous == next {
			return statusSame
		}
		return statusSignificant
	}
	sameQuota := sameInt(previous.QuotaBytes, next.QuotaBytes)
	switched := previous.NodeID != 0 && next.NodeID != 0 && previous.NodeID != next.NodeID
	if previous.State != next.State || !sameTime(previous.ExpiresAt, next.ExpiresAt) ||
		!sameQuota && !switched || usageBand(next) > usageBand(previous) {
		return statusSignificant
	}
	if !sameQuota || switched || !sameInt(previous.UsedBytes, next.UsedBytes) {
		return statusUsage
	}
	return statusSame
}

func usageBand(status *subscription.Status) int {
	if status.QuotaBytes == nil || status.UsedBytes == nil || *status.QuotaBytes <= 0 {
		return -1
	}
	used, quota := *status.UsedBytes, *status.QuotaBytes
	switch {
	case used >= quota:
		return 2
	case used*5 >= quota*4:
		return 1
	}
	return 0
}

// usageDue reports whether no bundle was published within the usage interval, by the
// local clock. Issuing or disabling one subscription also restarts the interval.
func usageDue(bundles []subscription.Bundle, now time.Time) bool {
	for _, bundle := range bundles {
		if bundle.UpdatedAt == nil || bundle.UpdatedAt.After(now) {
			continue
		}
		if now.Sub(*bundle.UpdatedAt) < usageRepublishInterval {
			return false
		}
	}
	return true
}

func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func sameInt(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func (a *App) syncManagedSubscriptions() error { return a.syncManagedSubscriptionsAndPush(false) }

// refreshDelivery copies local state to delivery hosts when it changed or an earlier copy
// failed; otherwise it only saves new device activations from the hosts. Unless the operator
// confirmed it, nothing is copied after an import; doctor tells that.
func (a *App) refreshDelivery(changed, confirmed bool) error {
	if confirmed {
		return a.pushConfirmedDelivery()
	}
	held, err := a.store.DeliveryHeld(a.ctx)
	if err != nil {
		return err
	}
	if !held && (changed || a.deliveryPending()) {
		return a.pushSubscriptionDelivery()
	}
	hosts, err := a.store.SubscriptionDeliveryServers(a.ctx)
	if err != nil {
		return err
	}
	var failures error
	for _, srv := range hosts {
		failures = errors.Join(failures, a.pullDeliveryClaims(srv))
	}
	return failures
}

// syncManagedSubscriptionsAndPush refreshes managed bundles and copies them to delivery hosts
// when a bundle changed, or always when force is set.
func (a *App) syncManagedSubscriptionsAndPush(force bool) error {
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
	if len(bundles) == 0 {
		return a.refreshDelivery(false, force)
	}
	labels, err := a.readSubscriptionLabels()
	if err != nil {
		return err
	}
	nodes, err := a.loadSubscriptionNodes()
	if err != nil {
		return err
	}
	// The contact and the announcement do not depend on the servers. An older publisher that
	// shares this workspace drops them from the bundles; this puts them back.
	changed, failures := a.publishSubscriptionInfo(store, bundles)
	type update struct {
		bundle  subscription.Bundle
		entries []subscription.Entry
		status  *subscription.Status
		change  statusChange
		urgent  bool
	}
	now := time.Now().UTC()
	var updates []update
	refreshUsage := changed || usageDue(bundles, now)
	for _, bundle := range bundles {
		if bundle.Disabled {
			continue
		}
		entries, err := a.managedEntries(bundle, nodes, labels)
		var status *subscription.Status
		if err == nil {
			status, err = a.managedStatus(bundle, nodes, entries, now)
		}
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		u := update{bundle: bundle, entries: entries, status: status, change: compareStatus(bundle.Status, status)}
		u.urgent = !reflect.DeepEqual(entries, bundle.Entries) || u.change == statusSignificant
		// A copy that happens anyway carries every bundle's latest usage.
		refreshUsage = refreshUsage || u.urgent
		updates = append(updates, u)
	}
	for _, u := range updates {
		if !u.urgent && (u.change != statusUsage || !refreshUsage) {
			continue
		}
		_, _, err := store.PublishManaged(u.bundle.ID, u.bundle.Owner, u.bundle.ManagedKey, u.entries, u.status, false, false)
		changed = changed || err == nil
		failures = errors.Join(failures, err)
	}
	failures = errors.Join(failures, a.refreshDelivery(changed, force))
	for _, node := range nodes {
		if !node.known {
			failures = errors.Join(failures, errors.New("SUBSCRIPTION_NODE_UNAVAILABLE"))
		}
	}
	return failures
}

func (a *App) newSubscriptionSyncCmd() *cobra.Command {
	return &cobra.Command{Use: "sync", Short: "Refresh managed subscriptions from verified server state", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if a.dryRun {
				return errors.New("subscription sync does not support --dry-run")
			}
			return a.syncManagedSubscriptionsAndPush(true)
		},
	}
}

func (a *App) newServerSubscriptionCmd() *cobra.Command {
	var publish bool
	cmd := &cobra.Command{Use: "subscription <server>", Short: "Include a server in subscriptions after a verified deploy", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if a.dryRun {
				return errors.New("server subscription does not support --dry-run")
			}
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			if err = a.store.SetSubscriptionNode(a.ctx, srv.ID, publish); err != nil {
				return err
			}
			if publish {
				fmt.Fprintln(a.output(), "server will publish after a verified deploy")
			}
			return a.syncManagedSubscriptions()
		},
	}
	cmd.Flags().BoolVar(&publish, "publish", true, "Show this server as a public connection option")
	return cmd
}

func (a *App) newManagedSubscriptionCmd(create bool) *cobra.Command {
	var username, origin, format, expiry, uuid string
	var share subscriptionShareOptions
	var quota int64
	var plain bool
	name, title := "issue", "Issue subscription access to an existing VPN user"
	if create {
		name, title = "create", "Create subscription"
	}
	cmd := &cobra.Command{Use: name, Short: title, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.dryRun {
				return errors.New("issuing a subscription does not support --dry-run")
			}
			if a.operationTarget != 0 || !a.internal {
				return errors.New("managed subscriptions require the operation coordinator")
			}
			var offerPlain *bool
			if cmd.Flags().Changed("plain-xhttp") {
				offerPlain = &plain
			}
			if err := a.issueManagedSubscription(strings.TrimSpace(username), uuid, origin, format, create, offerPlain); err != nil {
				return err
			}
			return a.printSubscriptionAccess(format, share)
		},
	}
	cmd.Flags().StringVar(&username, "username", "", "Username")
	cmd.Flags().StringVar(&origin, "base-url", "", "HTTPS address of the subscription service (default: the delivery server)")
	cmd.Flags().StringVar(&format, "format", "code", "Delivery method: code or link")
	cmd.Flags().BoolVar(&share.qr, "qr", true, "Print a terminal QR code; use --qr=false for text only")
	cmd.Flags().StringVar(&share.qrFile, "qr-file", "", "Save a PNG QR code to this path")
	cmd.Flags().BoolVar(&plain, "plain-xhttp", false, "List vless-xhttp-plain in the HTTPS link for apps other than XrayKeeper Tunnel; an existing subscription keeps its setting")
	_ = cmd.MarkFlagRequired("username")
	if create {
		cmd.Flags().StringVar(&uuid, "uuid", "", "Operation identity")
		_ = cmd.Flags().MarkHidden("uuid")
		cmd.Flags().StringVar(&expiry, "expiry", "", "Expiry date YYYY-MM-DD")
		cmd.Flags().Int64Var(&quota, "quota-bytes", 0, "Rolling 30-day traffic quota per server in bytes")
	}
	return cmd
}

// BeforeApply checks what a new subscription needs, refuses an outdated workspace, and saves a user
// change for all servers, so that the wanted state does not depend on which of them answer.
func (d *deskControl) BeforeApply(ctx context.Context, plan operations.Plan) error {
	d.userArchive = nil
	if plan.Action == createSubscription {
		if err := d.checkSubscriptionCreate(ctx, plan); err != nil {
			return err
		}
	}
	if !savedUserChange(plan.Action) && !sendsState(plan.Action) {
		return nil
	}
	request := nodeStepRequest(plan.Request)
	a, err := d.instance(ctx, operations.Target{ID: "workspace"}, request.Action)
	if err != nil {
		return err
	}
	defer a.store.Close()
	for _, target := range plan.Targets {
		if raw, ok := strings.CutPrefix(target.ID, "node-"); ok {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return operations.ErrInvalid
			}
			a.changeTargets = append(a.changeTargets, id)
		}
	}
	// Refuse before the first of several servers changes. Each one is checked again under its lock.
	if savedUserChange(plan.Action) || len(a.changeTargets) > 1 {
		if err := a.refuseOutdatedServers(a.changeTargets); err != nil {
			return err
		}
	}
	if !savedUserChange(plan.Action) {
		return nil
	}
	a.savingUserChange = true
	if a.resumingChange = d.resumedPlan == plan.ID; a.resumingChange {
		revision, err := d.Revision(ctx)
		if err != nil {
			return err
		}
		a.changedSincePlan = revision != plan.Revision
	}
	a.skipMissingUsers = plan.Action == disableSubscription
	a.beforeUserSave = func() error {
		path, sha, err := backup.LocalBackup(d.dataDir, filepath.Join(d.dataDir, "backups"), backupReason(plan.Action))
		if err == nil {
			d.userArchive = &workspaceArchive{path: path, sha: sha}
		}
		return err
	}
	cmd, err := prepareInvocation(a, request)
	if err != nil {
		return err
	}
	return cmd.RunE(cmd, request.Arguments)
}

func (d *deskControl) checkSubscriptionCreate(ctx context.Context, plan operations.Plan) error {
	a, err := d.instance(ctx, operations.Target{ID: "workspace"}, plan.Action)
	if err != nil {
		return err
	}
	defer a.store.Close()
	if _, err := a.readSubscriptionLabels(); err != nil {
		return err
	}
	origin, err := a.deliveryOrigin(plan.Request.Values["base-url"])
	if err != nil {
		return err
	}
	if err := a.verifyManagedDelivery(ctx, origin, plan.Request.Values["format"]); err != nil {
		return err
	}
	nodes, err := a.loadSubscriptionNodes()
	if err != nil {
		return err
	}
	for _, node := range nodes {
		if node.known && len(deployableEnabledProfiles(node.server)) > 0 {
			return nil
		}
	}
	return errors.New("SUBSCRIPTION_NO_READY_PROFILES")
}

func (a *App) verifyManagedDelivery(ctx context.Context, origin, format string) error {
	if held, err := a.store.DeliveryHeld(ctx); err != nil {
		return err
	} else if held {
		return errDeliveryHeld
	}
	if a.deliveryCheckHook != nil {
		return a.deliveryCheckHook(origin, "")
	}
	switch format {
	case "", "code":
		return subscription.VerifyActivation(ctx, origin)
	case "link":
		return subscription.VerifySubscriptionRoute(ctx, origin)
	default:
		return errors.New("DELIVERY_UNAVAILABLE")
	}
}

// publishedSubscription saves the wanted settings and reads back what the link delivers.
// Without info the subscription keeps the contact and the announcement that it has.
func publishedSubscription(store *subscription.Store, id string, offerPlain *bool, info *subscription.Info) (subscription.Bundle, error) {
	if info != nil {
		if _, err := store.SetInfo(id, *info); err != nil {
			return subscription.Bundle{}, err
		}
	}
	if offerPlain != nil {
		if err := store.OfferPlainXHTTP(id, *offerPlain); err != nil {
			return subscription.Bundle{}, err
		}
	}
	return store.Read(id)
}

// deliverNewLink copies the subscription to its servers and checks that the link works.
func (a *App) deliverNewLink(origin, link string, published subscription.Bundle, encoded []byte) error {
	listed, err := subscription.Encode(published.LinkEntries(), time.Now(), "base64")
	if err != nil {
		return err
	}
	if err := a.pushSubscriptionDelivery(); err != nil {
		return err
	}
	if a.deliveryCheckHook != nil {
		return a.deliveryCheckHook(origin, link)
	}
	return subscription.VerifyDelivery(a.ctx, origin, link, listed, encoded)
}

// issueManagedSubscription gives access to one subscription of a user. offerPlain changes whether
// its HTTPS link lists vless-xhttp-plain; nil keeps the setting.
func (a *App) issueManagedSubscription(username, uuid, origin, format string, create bool, offerPlain *bool) error {
	labels, err := a.readSubscriptionLabels()
	if err != nil {
		return err
	}
	info := a.infoForNewAccess()
	if origin, err = a.deliveryOrigin(origin); err != nil {
		return err
	}
	if err := a.verifyManagedDelivery(a.ctx, origin, format); err != nil {
		return err
	}
	if !create {
		var err error
		uuid, err = a.subscriptionUserIdentity(username)
		if err != nil {
			return err
		}
	}
	for _, dir := range []string{a.managedBundleDir(), a.managedInviteDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	store, err := subscription.Open(a.managedBundleDir())
	if err != nil {
		return err
	}
	defer store.Close()
	bundles, err := store.Managed()
	if err != nil {
		return err
	}
	bundle := subscription.Bundle{Owner: username, ManagedKey: subscriptionIdentity(uuid)}
	for _, existing := range bundles {
		if existing.Owner == username && !existing.Disabled && existing.ManagedKey == bundle.ManagedKey {
			bundle = existing
			break
		}
	}
	nodes, err := a.loadSubscriptionNodes()
	if err != nil {
		return err
	}
	entries, err := a.managedEntries(bundle, nodes, labels)
	if err != nil {
		return err
	}
	encoded, err := subscription.Encode(entries, time.Now(), "base64")
	if err != nil {
		return errors.New("SUBSCRIPTION_NO_READY_PROFILES")
	}
	status, err := a.managedStatus(bundle, nodes, entries, time.Now().UTC())
	if err != nil {
		return err
	}
	id, token, err := store.PublishManaged(bundle.ID, username, bundle.ManagedKey, entries, status, format == "link", false)
	if err != nil {
		return err
	}

	published, err := publishedSubscription(store, id, offerPlain, info)
	if err != nil && token == "" {
		return err
	}

	if token != "" {
		link := ""
		if err == nil {
			link, err = subscription.URL(origin, id, token)
		}
		if err == nil {
			err = a.deliverNewLink(origin, link, published, encoded)
		}
		if err != nil {
			if bundle.ID == "" {
				err = errors.Join(err, store.Revoke(id))
			} else if rollback := store.RestoreManagedRotation(bundle, token); rollback != nil {
				return errors.Join(err, rollback)
			}
			// Keep delivery hosts in step with the restored local state; a failed copy is retried
			// by the next `xraykeeper subscription sync`.
			return errors.Join(err, a.pushSubscriptionDelivery())
		}
		if format == "link" {
			a.sharedContent = link
		}
	}
	if format == "code" {
		invites, err := subscription.OpenInvites(a.managedInviteDir())
		if err != nil {
			return err
		}
		defer invites.Close()
		a.sharedContent, err = invites.Issue(published, origin, time.Now(), 30*time.Minute)
		if err != nil {
			return err
		}
		if err := a.pushSubscriptionDelivery(); err != nil {
			a.sharedContent = ""
			return err
		}
	}
	a.sharedData, _ = json.Marshal(map[string]string{"subscriptionId": id})
	fmt.Fprintf(a.output(), "subscription id: %s\nprofiles: %d\n", id, len(entries))
	if format == "link" && published.OmitsPlainXHTTP() {
		fmt.Fprintln(a.output(), "note: the link leaves out vless-xhttp-plain, which newer apps refuse; XrayKeeper Tunnel gets it with a setup code. Pass --plain-xhttp to list it.")
	}
	return nil
}

func (a *App) subscriptionUserIdentity(username string) (string, error) {
	servers, err := a.listEnabledServers()
	if err != nil {
		return "", err
	}
	var identity *model.User
	for _, server := range servers {
		user, err := a.store.GetUser(a.ctx, server.ID, username)
		if isNotFoundErr(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if identity != nil && (user.UUID != identity.UUID || user.Email != identity.Email) {
			return "", errors.New("IDENTITY_CONFLICT")
		}
		identity = user
	}
	if identity == nil {
		return "", errors.New("SUBSCRIPTION_USER_NOT_FOUND")
	}
	return identity.UUID, nil
}

func (a *App) newManagedSubscriptionDisableCmd() *cobra.Command {
	var username string
	cmd := &cobra.Command{Use: "disable", Short: "Disable subscription delivery and VPN access", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if a.dryRun || !a.internal {
				return errors.New("disable subscription requires the operation coordinator")
			}
			store, err := subscription.Open(a.managedBundleDir())
			if err != nil {
				return err
			}
			defer store.Close()
			bundles, err := store.Managed()
			if err != nil {
				return err
			}
			for _, bundle := range bundles {
				if bundle.Owner == username && !bundle.Disabled {
					if _, _, err := store.PublishManaged(bundle.ID, bundle.Owner, bundle.ManagedKey, nil, nil, false, true); err != nil {
						return err
					}
				}
			}
			if err := a.pushSubscriptionDelivery(); err != nil {
				return fmt.Errorf("subscription disabled locally; delivery server still serves it until `xraykeeper subscription sync` succeeds: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&username, "username", "", "Username")
	_ = cmd.MarkFlagRequired("username")
	return cmd
}

func (a *App) newSubscriptionListCmd() *cobra.Command {
	var username string
	cmd := &cobra.Command{Use: "list", Short: "Show managed subscriptions and their support IDs", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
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
			for _, bundle := range bundles {
				if username != "" && bundle.Owner != username {
					continue
				}
				state := "active"
				if bundle.Disabled {
					state = "disabled"
				} else if len(bundle.Entries) == 0 {
					state = "no available profiles"
				}
				revision := "—"
				if profiles, err := subscription.Encode(bundle.Entries, time.Now(), "base64"); err == nil {
					revision = subscription.ProfileRevision(string(profiles))
				}
				updated := "—"
				if bundle.UpdatedAt != nil {
					updated = bundle.UpdatedAt.Format(time.RFC3339)
				}
				fmt.Fprintf(a.output(), "%s  %s  %s  %d profiles  %s  %s\n", bundle.Owner, bundle.ID, state, len(bundle.Entries), revision, updated)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&username, "username", "", "Filter by username")
	return cmd
}
