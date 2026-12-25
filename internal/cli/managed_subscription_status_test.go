package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"xraykeeper/internal/subscription"
)

const gb = int64(1) << 30

func (l *subscriptionLab) setExpiry(expiry *time.Time) {
	l.t.Helper()
	for _, name := range []string{"main", "second"} {
		srv, err := l.app.store.GetServerByName(l.app.ctx, name)
		if err != nil {
			continue
		}
		user, err := l.app.store.GetUser(l.app.ctx, srv.ID, "alice")
		if err != nil {
			l.t.Fatal(err)
		}
		user.ExpiryDate = expiry
		if err := l.app.store.UpdateUser(l.app.ctx, user); err != nil {
			l.t.Fatal(err)
		}
	}
}

func (l *subscriptionLab) status() *subscription.Status {
	l.t.Helper()
	return l.bundle().Status
}

func (l *subscriptionLab) expectUsage(quota, used int64) {
	l.t.Helper()
	status := l.status()
	if status == nil || status.QuotaBytes == nil || status.UsedBytes == nil || status.UsageAt == nil ||
		*status.QuotaBytes != quota || *status.UsedBytes != used {
		l.t.Fatalf("published usage = %+v, want %d of %d", status, used, quota)
	}
}

func newStatusLab(t *testing.T) *subscriptionLab {
	t.Helper()
	lab := newSubscriptionLab(t)
	lab.configure("main", reality)
	lab.publish("main")
	lab.deploy("main")
	return lab
}

func TestManagedSubscriptionStatusForActiveUserWithQuota(t *testing.T) {
	lab := newStatusLab(t)
	expiry := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	lab.setExpiry(&expiry)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 62 * gb}
	lab.issue()
	status := lab.status()
	if status.State != subscription.StateActive || status.ExpiresAt == nil || !status.ExpiresAt.Equal(expiry) {
		t.Fatalf("status = %+v", status)
	}
	lab.expectUsage(100*gb, 62*gb)
	want := "upload=0; download=66571993088; total=107374182400; expire=" + strconv.FormatInt(expiry.Unix(), 10)
	if got := subscription.Userinfo(status); got != want {
		t.Fatalf("header = %q, want %q", got, want)
	}
}

func TestManagedSubscriptionStatusWithoutQuota(t *testing.T) {
	lab := newStatusLab(t)
	lab.issue()
	status := lab.status()
	if status == nil || status.State != subscription.StateActive || status.QuotaBytes != nil ||
		status.UsedBytes != nil || status.ExpiresAt != nil {
		t.Fatalf("status = %+v", status)
	}
	if got := subscription.Userinfo(status); got != "" {
		t.Fatalf("header without quota or expiry = %q", got)
	}
}

// age moves the publication time of every bundle into the past.
func (l *subscriptionLab) age(by time.Duration) {
	l.t.Helper()
	bundles, err := l.store.Managed()
	if err != nil {
		l.t.Fatal(err)
	}
	for _, bundle := range bundles {
		at := bundle.UpdatedAt.Add(-by)
		bundle.UpdatedAt = &at
		raw, err := json.Marshal(bundle)
		if err != nil {
			l.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(l.app.managedBundleDir(), bundle.ID+".json"), raw, 0o600); err != nil {
			l.t.Fatal(err)
		}
	}
}

// deliver enables a fake delivery host that counts copies.
func (l *subscriptionLab) deliver() *fakeDeliveryHost {
	l.t.Helper()
	main := l.server("main")
	if err := l.app.store.SetSubscriptionDelivery(l.app.ctx, main.ID, true); err != nil {
		l.t.Fatal(err)
	}
	host := &fakeDeliveryHost{}
	host.install(l.t, l.app, main.Host)
	return host
}

func TestManagedSubscriptionUsageRepublishIsBounded(t *testing.T) {
	lab := newStatusLab(t)
	set := func(user string, quota, used int64) {
		key := "main"
		if user != "alice" {
			key += "/" + user
		}
		lab.quota[key] = labQuota{quota: quota * gb, used: used * gb}
	}
	set("alice", 100, 10)
	set("bob", 100, 10)
	lab.issue()
	alice := lab.id
	bob, err := lab.app.store.GetUser(lab.app.ctx, lab.server("main").ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob.ID, bob.Username, bob.Email, bob.UUID = 0, "bob", "bob@example.test", "33333333-3333-3333-3333-333333333333"
	if err := lab.app.store.AddUser(lab.app.ctx, bob); err != nil {
		t.Fatal(err)
	}
	link := lab.bundle().Entries[0].Link
	second, _, err := lab.store.PublishManaged("", "bob", subscriptionIdentity(bob.UUID), []subscription.Entry{{Link: link}}, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	lab.sync()
	host := lab.deliver()
	step := func(name string, copies int, aliceUsed, bobUsed int64) {
		t.Helper()
		before := len(host.copies)
		lab.sync()
		if got := len(host.copies) - before; got != copies {
			t.Fatalf("%s: %d copies, want %d", name, got, copies)
		}
		for id, want := range map[string]int64{alice: aliceUsed, second: bobUsed} {
			bundle, err := lab.store.Read(id)
			if err != nil {
				t.Fatal(err)
			}
			if got := *bundle.Status.UsedBytes / gb; got != want {
				t.Fatalf("%s: %s used %d, want %d", name, bundle.Owner, got, want)
			}
		}
	}

	set("alice", 100, 20)
	step("usage within the interval", 0, 10, 10)
	lab.age(time.Hour)
	step("usage after the interval", 1, 20, 10)
	// Bob was idle for an hour; his first traffic still waits for the shared interval.
	set("bob", 100, 11)
	step("another user's usage within the interval", 0, 20, 10)
	set("alice", 100, 85)
	step("reaching 80 % carries all usage", 1, 85, 11)
	set("alice", 100, 79)
	step("hovering below 80 % waits", 0, 85, 11)
	lab.age(time.Hour)
	step("falling usage after the interval", 1, 79, 11)
	set("alice", 200, 79)
	step("quota change", 1, 79, 11)
	lab.age(time.Hour)
	step("no change", 0, 79, 11)
}

func TestManagedSubscriptionStatusWhenQuotaBlocked(t *testing.T) {
	lab := newStatusLab(t)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 90 * gb}
	lab.issue()
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 101 * gb, blocked: true}
	lab.sync()
	bundle := lab.bundle()
	if len(bundle.Entries) != 0 || bundle.Status.State != subscription.StateQuota {
		t.Fatalf("quota-blocked user still published: %d entries, %+v", len(bundle.Entries), bundle.Status)
	}
	lab.expectUsage(100*gb, 101*gb)
	if got := subscription.EmptyReason(bundle.Status, time.Now()); got != "quota" {
		t.Fatalf("empty reason = %q", got)
	}

	// A short outage of the server does not lose the reason.
	lab.unreachable["main"] = true
	if err := lab.app.syncManagedSubscriptions(); err == nil {
		t.Fatal("unreachable server not reported")
	}
	if after := lab.bundle(); !reflect.DeepEqual(after, bundle) {
		t.Fatalf("outage changed the published status to %+v", after.Status)
	}
	lab.unreachable["main"] = false

	// The rolling window frees traffic and access returns.
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 50 * gb}
	lab.sync()
	if bundle := lab.bundle(); len(bundle.Entries) == 0 || bundle.Status.State != subscription.StateActive {
		t.Fatalf("unblocked user not restored: %+v", bundle.Status)
	}
}

func TestManagedSubscriptionStatusWhenExpired(t *testing.T) {
	lab := newStatusLab(t)
	future := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	lab.setExpiry(&future)
	lab.issue()
	past := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	lab.setExpiry(&past)
	lab.sync()
	bundle := lab.bundle()
	if len(bundle.Entries) != 0 || bundle.Status.State != subscription.StateExpired || !bundle.Status.ExpiresAt.Equal(past) {
		t.Fatalf("expired user status = %+v with %d entries", bundle.Status, len(bundle.Entries))
	}
	if got := subscription.EmptyReason(bundle.Status, time.Now()); got != "expired" {
		t.Fatalf("empty reason = %q", got)
	}
}

func newTwoServerLab(t *testing.T) *subscriptionLab {
	t.Helper()
	lab := newSubscriptionLab(t)
	lab.configure("main", reality)
	lab.addServer("second", plain)
	for _, name := range []string{"main", "second"} {
		lab.publish(name)
		lab.deploy(name)
	}
	return lab
}

func TestManagedSubscriptionReportsLeastRemainingServer(t *testing.T) {
	lab := newTwoServerLab(t)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 30 * gb}
	lab.quota["second"] = labQuota{quota: 50 * gb, used: 40 * gb}
	lab.issue()
	lab.expectUsage(50*gb, 40*gb)

	syncPartial := func() {
		t.Helper()
		if err := lab.app.syncManagedSubscriptions(); err == nil {
			t.Fatal("unreachable server not reported")
		}
	}
	// An unreachable server keeps its published usage while it has the least left.
	lab.unreachable["second"] = true
	syncPartial()
	lab.expectUsage(50*gb, 40*gb)
	// It does not hide a reachable server that gets closer to its limit.
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 95 * gb}
	lab.age(time.Hour)
	syncPartial()
	lab.expectUsage(100*gb, 95*gb)
}

func TestManagedSubscriptionIgnoresQuotaOfWithdrawnServer(t *testing.T) {
	lab := newTwoServerLab(t)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 101 * gb, blocked: true}
	lab.quota["second"] = labQuota{quota: 100 * gb, used: 10 * gb}
	lab.issue()
	lab.expectNames("second · Plain XHTTP")
	lab.expectUsage(100*gb, 10*gb)
	if state := lab.status().State; state != subscription.StateActive {
		t.Fatalf("state = %q", state)
	}

	// Once every server blocks the user, the exhausted quota explains the empty list.
	lab.quota["second"] = labQuota{quota: 100 * gb, used: 100 * gb, blocked: true}
	lab.sync()
	lab.expectNames()
	lab.expectUsage(100*gb, 101*gb)
	if state := lab.status().State; state != subscription.StateQuota {
		t.Fatalf("state = %q", state)
	}
}

// A workspace upgraded from a version without status copies its bundles once.
func TestManagedSubscriptionUpgradePublishesStatusOnce(t *testing.T) {
	lab := newStatusLab(t)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 10 * gb}
	lab.issue()
	before := lab.bundle()
	if _, _, err := lab.store.PublishManaged(before.ID, before.Owner, before.ManagedKey, before.Entries, nil, false, false); err != nil {
		t.Fatal(err)
	}
	host := lab.deliver()
	lab.sync()
	lab.expectUsage(100*gb, 10*gb)
	lab.sync()
	after := lab.bundle()
	if len(host.copies) != 1 {
		t.Fatalf("upgrade caused %d copies, want 1", len(host.copies))
	}
	if !reflect.DeepEqual(after.Entries, before.Entries) || after.TokenHash != before.TokenHash {
		t.Fatal("upgrade changed profiles or the subscription link")
	}
}

func TestCompareStatusBands(t *testing.T) {
	i := func(v int64) *int64 { return &v }
	st := func(quota, used int64) *subscription.Status {
		return &subscription.Status{State: "active", QuotaBytes: i(quota), UsedBytes: i(used)}
	}
	on := func(node, quota, used int64) *subscription.Status {
		status := st(quota, used)
		status.NodeID = node
		return status
	}
	for _, tc := range []struct {
		name       string
		prev, next *subscription.Status
		want       statusChange
	}{
		{"same", st(100, 10), st(100, 10), statusSame},
		{"usage", st(100, 10), st(100, 20), statusUsage},
		{"cross 80", st(100, 79), st(100, 80), statusSignificant},
		{"cross 100", st(100, 99), st(100, 100), statusSignificant},
		{"drop below 80", st(100, 85), st(100, 70), statusUsage},
		{"other server", on(1, 100, 10), on(2, 150, 61), statusUsage},
		{"other server above 80", on(1, 100, 10), on(2, 100, 85), statusSignificant},
		{"same server quota", on(1, 100, 10), on(1, 150, 10), statusSignificant},
		{"quota", st(100, 10), st(200, 10), statusSignificant},
		{"new", nil, st(100, 10), statusSignificant},
		{"state", st(100, 10), &subscription.Status{State: "quota", QuotaBytes: i(100), UsedBytes: i(10)}, statusSignificant},
	} {
		if got := compareStatus(tc.prev, tc.next); got != tc.want {
			t.Errorf("%s: compareStatus = %d, want %d", tc.name, got, tc.want)
		}
	}
}
