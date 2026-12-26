package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
)

// Delivery hosts receive only published bundles, invitations and device claims.
// Lock directories, operation records and temporary files stay in the local workspace.
var (
	deliveryBundleName = regexp.MustCompile(`^[0-9a-f]{32}\.json$`)
	deliveryInviteName = regexp.MustCompile(`^[0-9a-f]{64}\.(invite|claim)$`)
	deliveryClaimName  = regexp.MustCompile(`^[0-9a-f]{64}\.claim$`)
	deliveryClaimValue = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const (
	deliveryPushTimeout = 2 * time.Minute
	// deliveryPendingName marks local delivery state that has not reached every delivery host yet.
	deliveryPendingName = "push-pending"
)

func (a *App) newServerDeliveryCmd() *cobra.Command {
	var enable, disable, offline bool
	cmd := &cobra.Command{Use: "delivery <server>", Short: "Serve subscriptions from this server's web origin", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if enable == disable {
				return errors.New("choose --enable or --disable")
			}
			if a.dryRun {
				return errors.New("server delivery does not support --dry-run")
			}
			srv, err := a.store.GetServerByName(a.ctx, args[0])
			if err != nil {
				return err
			}
			if disable {
				return a.disableDelivery(*srv, offline)
			}
			if err := validateDeliveryHost(*srv); err != nil {
				if !srv.IsProxy() {
					return fmt.Errorf("%w; `xraykeeper server certificate %s` gets the certificate and shows the next steps", err, srv.Name)
				}
				return err
			}
			others, err := a.store.SubscriptionDeliveryServers(a.ctx)
			if err != nil {
				return err
			}
			for _, other := range others {
				if other.ID != srv.ID {
					return fmt.Errorf("subscription delivery is already enabled on %s; disable it there first", other.Name)
				}
			}
			if err := a.store.SetSubscriptionDelivery(a.ctx, srv.ID, true); err != nil {
				return err
			}
			fmt.Fprintf(a.output(), "subscription delivery enabled for %s at https://%s\nnext: xraykeeper deploy %s\n", srv.Name, srv.Domain, srv.Name)
			return nil
		},
	}
	cmd.Flags().BoolVar(&enable, "enable", false, "Serve subscriptions after the next deploy")
	cmd.Flags().BoolVar(&disable, "disable", false, "Stop serving subscriptions now and remove them from the server")
	cmd.Flags().BoolVar(&offline, "offline", false, "With --disable: only update local state when the server is unreachable")
	return cmd
}

// disableDelivery saves device activations from the host, then removes delivery data there so
// it stops serving at once. The service itself goes away with the next deploy.
func (a *App) disableDelivery(srv model.Server, offline bool) error {
	other := false
	if !offline {
		// The subscriptions on a server of another workspace are not ours to remove.
		if err := a.refuseOtherInstall(srv); errtext.Code(err) == "SERVER_IN_USE" {
			other = true
		} else if err != nil {
			return fmt.Errorf("%w (use --offline if the server is gone)", err)
		}
	}
	if !offline && !other {
		lease, release, err := a.lockServer(srv)
		if err != nil {
			return fmt.Errorf("%w (use --offline if the server is gone)", err)
		}
		defer release()
		defer a.useContext(lease)()
		if err := a.refuseOutdated(srv); err != nil {
			return err
		}
		if err := a.markChange(srv); err != nil {
			return fmt.Errorf("%w (use --offline if the server is gone)", err)
		}
		if err := a.pullDeliveryClaims(srv); err != nil {
			return fmt.Errorf("save activations from %s (use --offline if the server is gone): %w", srv.Name, err)
		}
		if _, err := a.execRemote(a.newRunner("subscription.delivery"), sshFromServer(srv), deliveryPushTimeout, deliveryWipeScript()); err != nil {
			return fmt.Errorf("remove subscriptions from %s (use --offline if the server is gone): %w", srv.Name, err)
		}
	}
	if err := a.store.SetSubscriptionDelivery(a.ctx, srv.ID, false); err != nil {
		return err
	}
	fmt.Fprintf(a.output(), "subscription delivery disabled for %s\nnext: xraykeeper deploy %s\n", srv.Name, srv.Name)
	if offline {
		fmt.Fprintf(a.output(), "activations recorded on %s since the last sync are lost; remove %s there if it comes back\n", srv.Name, deploy.RemoteDeliveryDir)
	}
	return nil
}

// validateDeliveryHost requires a server that terminates TLS for its own domain.
func validateDeliveryHost(srv model.Server) error {
	if srv.IsProxy() {
		return errors.New("subscription delivery needs a backend server, not an HA proxy")
	}
	if !usesSelfSNIProfile(srv) {
		return errors.New("subscription delivery needs the self-SNI TLS profile enabled on this server")
	}
	domain := strings.TrimSpace(srv.Domain)
	if domain == "" || net.ParseIP(domain) != nil {
		return errors.New("subscription delivery needs a server domain with a TLS certificate")
	}
	return nil
}

// errDeliveryHostActive is the stable code for a removal or cleanup of the delivery host.
var errDeliveryHostActive = errors.New("DELIVERY_HOST_ACTIVE")

// deliveryHostGuard refuses to remove or clean up the server that delivers subscriptions.
// Doing so would drop device activations recorded there since the last sync and leave
// issued links and setup codes pointing at a server that no longer serves them.
func (a *App) deliveryHostGuard(srv model.Server, action string) error {
	on, err := a.store.SubscriptionDelivery(a.ctx, srv.ID)
	if err != nil || !on {
		return err
	}
	fmt.Fprintf(a.output(), "- subscription delivery: https://%s (links and setup codes issued for it stop working)\n", strings.TrimSpace(srv.Domain))
	return deliveryHostError(srv.Name, action)
}

func deliveryHostError(server, action string) error {
	return fmt.Errorf("%w: server %s delivers subscriptions; before %s, save its device activations and stop delivery with `xraykeeper server delivery %s --disable` (add --offline if the server is gone)", errDeliveryHostActive, server, action, server)
}

// deliveryWarning describes what a change of the server record does to the subscription
// delivery the server hosts. It is empty when the server does not host delivery or the
// delivery URL stays the same.
// The second result reports that delivery can no longer be served after the change.
func (a *App) deliveryWarning(before, after model.Server) (string, bool, error) {
	on, err := a.store.SubscriptionDelivery(a.ctx, before.ID)
	if err != nil || !on {
		return "", false, err
	}
	warning, stops := deliveryChange(before, after)
	return warning, stops, nil
}

func deliveryChange(before, after model.Server) (string, bool) {
	current := "https://" + strings.TrimSpace(before.Domain)
	if err := validateDeliveryHost(after); err != nil {
		return fmt.Sprintf("subscription delivery at %s stops: %v; the next deploy of %s is refused until the self-SNI profile and a domain are restored, or delivery is disabled with `xraykeeper server delivery %s --disable`", current, err, after.Name, after.Name), true
	}
	next := "https://" + strings.TrimSpace(after.Domain)
	if strings.EqualFold(current, next) {
		return "", false
	}
	return fmt.Sprintf("subscription delivery moves from %s to %s after the next deploy; subscription URLs and setup codes issued for %s stop working, so users must import new ones (`xraykeeper user invite`)", current, next, current), false
}

func usesSelfSNIProfile(srv model.Server) bool {
	for _, profile := range srv.NormalizedEnabledProfiles() {
		if model.NormalizeTransportProfile(profile) == model.TransportProfileTLSSelfSNIWeb {
			return true
		}
	}
	return false
}

// deliveryOrigin returns the explicit origin or the origin of the delivery host.
func (a *App) deliveryOrigin(origin string) (string, error) {
	if origin = strings.TrimSpace(origin); origin != "" {
		return origin, nil
	}
	hosts, err := a.store.SubscriptionDeliveryServers(a.ctx)
	if err != nil {
		return "", err
	}
	switch len(hosts) {
	case 0:
		return "", errors.New("--base-url is required when no server delivers subscriptions")
	case 1:
		return "https://" + strings.TrimSpace(hosts[0].Domain), nil
	default:
		return "", errors.New("more than one server delivers subscriptions; disable all but one or pass --base-url")
	}
}

func (a *App) deliveryPendingPath() string {
	return filepath.Join(a.dataDir, "delivery", deliveryPendingName)
}

func markDeliveryPending(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}

func (a *App) deliveryPending() bool {
	_, err := os.Stat(a.deliveryPendingPath())
	return err == nil
}

// errDeliveryHeld means that the workspace came from a copy and the operator did not confirm yet
// that its subscriptions may replace the ones on the server.
var errDeliveryHeld = &detailedError{code: "DELIVERY_HELD", detail: errors.New("this workspace was restored from a copy, and its subscriptions were not sent to the server yet")}

// deliveryLockTries and deliveryLockDelay bound the wait for another command on a delivery host. A
// copy that does not get its turn stays pending.
const (
	deliveryLockTries = 5
	deliveryLockDelay = 2 * time.Second
)

// lockServer keeps other commands away from a server between a check of its last change and the
// change that follows. A job holds the lock of its own server already.
func (a *App) lockServer(srv model.Server) (context.Context, func(), error) {
	cfg := sshFromServer(srv)
	if ssh.Locked(a.ctx, cfg) {
		return a.ctx, func() {}, nil
	}
	for attempt := 1; ; attempt++ {
		lease := a.ctx
		var release func()
		var err error
		if a.lockHook != nil {
			release, err = a.lockHook(cfg)
		} else {
			lease, release, err = a.newRunner("server.lock").Lock(a.ctx, cfg)
		}
		if err == nil {
			return lease, release, nil
		}
		if errtext.Code(err) != "" || a.ctx.Err() != nil || attempt == deliveryLockTries {
			return nil, nil, fmt.Errorf("lock %s: %w", srv.Name, err)
		}
		a.sleep(deliveryLockDelay)
	}
}

// useContext replaces the context of the commands until the result is called.
func (a *App) useContext(ctx context.Context) func() {
	previous := a.ctx
	a.ctx = ctx
	return func() { a.ctx = previous }
}

// pushSubscriptionDelivery copies the local delivery state to every delivery host.
// It first saves device activations recorded on the hosts. Bundles mirror the workspace;
// invitations and claims are only added. Until every host is updated, a marker makes the
// next sync retry.
func (a *App) pushSubscriptionDelivery() error {
	if a.dryRun {
		return nil
	}
	held, err := a.store.DeliveryHeld(a.ctx)
	if err != nil {
		return err
	}
	if held {
		return errDeliveryHeld
	}
	return a.pushConfirmedDelivery()
}

// pushConfirmedDelivery is pushSubscriptionDelivery for a deploy and for `subscription sync`: with
// them the operator decides that this workspace is the present one.
func (a *App) pushConfirmedDelivery() error {
	if a.dryRun {
		return nil
	}
	hosts, err := a.store.SubscriptionDeliveryServers(a.ctx)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		_ = os.Remove(a.deliveryPendingPath())
		return nil
	}
	if info, err := os.Stat(a.managedBundleDir()); err != nil || !info.IsDir() {
		return fmt.Errorf("local subscription bundles are missing in %s; refusing to replace the delivery server's copy", a.managedBundleDir())
	}
	if err := markDeliveryPending(a.deliveryPendingPath()); err != nil {
		return err
	}
	var failures error
	type lockedHost struct {
		model.Server
		lease context.Context
	}
	var reachable []lockedHost
	check := func(srv model.Server, lease context.Context) error {
		defer a.useContext(lease)()
		// An older workspace would remove subscriptions that it does not know.
		if err := a.refuseOutdated(srv); err != nil {
			return err
		}
		if err := a.pullDeliveryClaims(srv); err != nil {
			return fmt.Errorf("read activations from %s: %w", srv.Name, err)
		}
		return nil
	}
	for _, srv := range hosts {
		if err := a.refuseOtherInstall(srv); err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		// Another workspace must not change the server between the check and the copy.
		lease, release, err := a.lockServer(srv)
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		defer release()
		if err := check(srv, lease); err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		reachable = append(reachable, lockedHost{srv, lease})
	}
	tmp, err := os.MkdirTemp("", "xraykeeper-delivery-")
	if err != nil {
		return errors.Join(failures, err)
	}
	defer os.RemoveAll(tmp)
	archive := filepath.Join(tmp, "delivery.tar.gz")
	if err := writeDeliveryArchive(archive, a.managedBundleDir(), a.managedInviteDir()); err != nil {
		return errors.Join(failures, err)
	}
	push := func(host lockedHost) error {
		defer a.useContext(host.lease)()
		if err := a.markChange(host.Server); err != nil {
			return err
		}
		if err := a.pushDeliveryArchive(host.Server, archive); err != nil {
			return fmt.Errorf("copy subscriptions to %s: %w", host.Name, err)
		}
		return nil
	}
	for _, host := range reachable {
		failures = errors.Join(failures, push(host))
	}
	if failures != nil {
		a.log().Warn("subscription delivery update is pending", "code", "DELIVERY_PUSH_FAILED")
		return failures
	}
	if err := a.store.ReleaseDelivery(a.ctx); err != nil {
		return err
	}
	return os.Remove(a.deliveryPendingPath())
}

// requireDeliveredSubscriptions stops an install after a failed copy when the host has no
// subscriptions yet but the workspace does: users would lose theirs as soon as DNS points
// at the host. A host that already has a copy keeps serving it until the next sync.
func (a *App) requireDeliveredSubscriptions(srv model.Server, cause error) error {
	local, err := filepath.Glob(filepath.Join(a.managedBundleDir(), "*.json"))
	if err != nil {
		return err
	}
	if len(local) == 0 {
		return nil
	}
	res, err := a.execRemote(a.newRunner("subscription.delivery"), sshFromServer(srv), deliveryPushTimeout, deliveryPresentScript())
	if err == nil && strings.TrimSpace(res.Stdout) == "present" {
		return nil
	}
	return fmt.Errorf("subscriptions were not copied to %s, which has none yet: %w; the runtime was not installed, run `xraykeeper server init %s` again, or add --allow-empty-delivery to install without them and run `xraykeeper subscription sync` later", srv.Name, cause, srv.Name)
}

// deliveryPresentScript prints "present" when the host has a published subscription.
func deliveryPresentScript() string {
	return fmt.Sprintf(`set -e
if sudo find %s/bundles -mindepth 1 -maxdepth 1 -type f -name '*.json' 2>/dev/null | grep -q .; then echo present; else echo absent; fi`, deploy.RemoteDeliveryDir)
}

// pullDeliveryClaims copies device claims recorded on a delivery host into the workspace,
// so activated devices keep working when delivery moves to another host.
func (a *App) pullDeliveryClaims(srv model.Server) error {
	res, err := a.execRemote(a.newRunner("subscription.delivery"), sshFromServer(srv), deliveryPushTimeout, deliveryClaimsScript())
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.managedInviteDir(), 0o700); err != nil {
		return err
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		name, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !deliveryClaimName.MatchString(name) || !deliveryClaimValue.MatchString(value) {
			continue
		}
		f, err := os.OpenFile(filepath.Join(a.managedInviteDir(), name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		_, werr := f.WriteString(value)
		if err := errors.Join(werr, f.Close()); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) pushDeliveryArchive(srv model.Server, archive string) error {
	cfg := sshFromServer(srv)
	if a.remoteFileHook != nil {
		return a.remoteFileHook(cfg, archive, deliveryApplyScript())
	}
	ctx, cancel := ssh.TimeoutCtx(a.ctx, 2*deliveryPushTimeout)
	defer cancel()
	_, err := a.newRunner("subscription.delivery").ExecFile(ctx, cfg, archive, deliveryApplyScript())
	return err
}

// deliveryClaimsScript prints "<name> <value>" for each claim recorded on the host.
func deliveryClaimsScript() string {
	return fmt.Sprintf(`set -e
d=%s/invites
sudo test -d "$d" || exit 0
sudo find "$d" -mindepth 1 -maxdepth 1 -type f -name '*.claim' -size -513c -exec sh -c 'for f; do printf "%%s %%s\n" "$(basename "$f")" "$(head -c 128 "$f")"; done' sh {} +`, deploy.RemoteDeliveryDir)
}

// deliveryWipeScript removes served files but keeps the directories the service holds open.
func deliveryWipeScript() string {
	return fmt.Sprintf(`set -e
d=%s
sudo test -d "$d" || exit 0
sudo find "$d/bundles" "$d/invites" -mindepth 1 -maxdepth 1 -type f -delete 2>/dev/null || true
sudo find "$d/bundles" "$d/invites" -mindepth 1 -maxdepth 1 -type f | grep -q . && exit 1
exit 0`, deploy.RemoteDeliveryDir)
}

// deliveryApplyScript updates files inside the existing directories: the delivery service keeps
// handles to them, so the directories themselves are never replaced.
func deliveryApplyScript() string {
	return fmt.Sprintf(`set -e
d=%[2]s
w=$(mktemp -d)
trap 'rm -rf "$w"' EXIT
trap 'exit 1' HUP INT TERM
tar --no-same-owner -xzf "$%[1]s" -C "$w"
sudo install -d -m 700 "$d/bundles" "$d/invites"
for f in "$w"/bundles/*.json; do
  [ -f "$f" ] || continue
  n=$(basename "$f")
  sudo install -m 600 "$f" "$d/bundles/.push-$n"
  sudo mv -f "$d/bundles/.push-$n" "$d/bundles/$n"
done
for f in $(sudo find "$d/bundles" -mindepth 1 -maxdepth 1 -type f -name '*.json'); do
  [ -f "$w/bundles/$(basename "$f")" ] || sudo rm -f "$f"
done
for f in "$w"/invites/*.invite "$w"/invites/*.claim; do
  [ -f "$f" ] || continue
  n=$(basename "$f")
  sudo test -e "$d/invites/$n" && continue
  sudo install -m 600 "$f" "$d/invites/.push-$n"
  sudo ln "$d/invites/.push-$n" "$d/invites/$n" 2>/dev/null || sudo test -e "$d/invites/$n"
  sudo rm -f "$d/invites/.push-$n"
done`, ssh.UploadVar, deploy.RemoteDeliveryDir)
}

func writeDeliveryArchive(path, bundleDir, inviteDir string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	err = errors.Join(
		addDeliveryFiles(tw, bundleDir, "bundles", deliveryBundleName),
		addDeliveryFiles(tw, inviteDir, "invites", deliveryInviteName),
	)
	return errors.Join(err, tw.Close(), gz.Close(), f.Close())
}

func addDeliveryFiles(tw *tar.Writer, dir, prefix string, names *regexp.Regexp) error {
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: prefix + "/", Mode: 0o700}); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !names.MatchString(entry.Name()) {
			continue
		}
		if err := addDeliveryFile(tw, filepath.Join(dir, entry.Name()), prefix+"/"+entry.Name()); err != nil {
			return err
		}
	}
	return nil
}

func addDeliveryFile(tw *tar.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: info.Size(), ModTime: info.ModTime()}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}
