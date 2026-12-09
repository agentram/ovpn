package cli

import (
	"strconv"
	"testing"
	"time"

	"ovpn/internal/subscription"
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

func TestManagedSubscriptionUsageRepublishIsBounded(t *testing.T) {
	lab := newStatusLab(t)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 10 * gb}
	lab.reportTime = time.Now().UTC().Format(time.RFC3339)
	lab.issue()
	first := lab.bundle()

	// Usage below 80 % within 30 minutes is not republished.
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 20 * gb}
	lab.sync()
	if lab.bundle().UpdatedAt.After(*first.UpdatedAt) {
		t.Fatal("usage-only change republished before the interval")
	}
	lab.expectUsage(100*gb, 10*gb)

	// Crossing 80 % is published at once.
	lab.reportTime = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 85 * gb}
	lab.sync()
	lab.expectUsage(100*gb, 85*gb)

	// Once the published usage is older than the interval, the latest usage is published.
	lab.reportTime = time.Now().UTC().Format(time.RFC3339)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 86 * gb}
	lab.sync()
	lab.expectUsage(100*gb, 86*gb)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 87 * gb}
	lab.sync()
	lab.expectUsage(100*gb, 86*gb)

	// A quota change is published at once.
	lab.quota["main"] = labQuota{quota: 200 * gb, used: 87 * gb}
	lab.sync()
	lab.expectUsage(200*gb, 87*gb)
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
	if got := subscription.EmptyState(bundle.Status, time.Now()); got != "quota" {
		t.Fatalf("empty state = %q", got)
	}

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
	if got := subscription.EmptyState(bundle.Status, time.Now()); got != "expired" {
		t.Fatalf("empty state = %q", got)
	}
}

func TestManagedSubscriptionReportsLeastRemainingServer(t *testing.T) {
	lab := newSubscriptionLab(t)
	lab.configure("main", reality)
	lab.addServer("second", plain)
	for _, name := range []string{"main", "second"} {
		lab.publish(name)
		lab.deploy(name)
	}
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 30 * gb}
	lab.quota["second"] = labQuota{quota: 50 * gb, used: 40 * gb}
	lab.issue()
	lab.expectUsage(50*gb, 40*gb)

	// An unreachable server keeps the published usage instead of partial evidence.
	lab.unreachable["second"] = true
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 95 * gb}
	if err := lab.app.syncManagedSubscriptions(); err == nil {
		t.Fatal("unreachable server not reported")
	}
	lab.expectUsage(50*gb, 40*gb)
}

func TestManagedSubscriptionUpgradePublishesStatusOnce(t *testing.T) {
	lab := newStatusLab(t)
	lab.quota["main"] = labQuota{quota: 100 * gb, used: 10 * gb}
	lab.issue()
	bundle := lab.bundle()
	// A bundle published by an earlier version has no status.
	if _, _, err := lab.store.PublishManaged(bundle.ID, bundle.Owner, bundle.ManagedKey, bundle.Entries, nil, false, false); err != nil {
		t.Fatal(err)
	}
	lab.sync()
	lab.expectUsage(100*gb, 10*gb)
	first := lab.bundle()
	lab.sync()
	if !lab.bundle().UpdatedAt.Equal(*first.UpdatedAt) {
		t.Fatal("unchanged status republished")
	}
}

func TestCompareStatusBands(t *testing.T) {
	i := func(v int64) *int64 { return &v }
	st := func(quota, used int64) *subscription.Status {
		return &subscription.Status{State: "active", QuotaBytes: i(quota), UsedBytes: i(used)}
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
		{"drop below 80", st(100, 85), st(100, 70), statusSignificant},
		{"quota", st(100, 10), st(200, 10), statusSignificant},
		{"new", nil, st(100, 10), statusSignificant},
		{"state", st(100, 10), &subscription.Status{State: "quota", QuotaBytes: i(100), UsedBytes: i(10)}, statusSignificant},
	} {
		if got := compareStatus(tc.prev, tc.next); got != tc.want {
			t.Errorf("%s: compareStatus = %d, want %d", tc.name, got, tc.want)
		}
	}
}
