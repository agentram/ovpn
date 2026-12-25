package stats

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/store/remote"
)

// fakeXray keeps the users of each inbound and their traffic counters in memory, like Xray does.
// A restart loads the users of the configuration file and starts the counters from zero.
type fakeXray struct {
	config   map[string][]string
	live     map[string]map[string]bool
	uuids    map[string]string
	adds     int
	counters map[string]int64
}

func newFakeXray(config map[string][]string) *fakeXray {
	x := &fakeXray{config: config}
	x.restart()
	return x
}

func (x *fakeXray) restart() {
	x.live, x.counters = map[string]map[string]bool{}, map[string]int64{}
	for tag, users := range x.config {
		x.live[tag] = map[string]bool{}
		for _, email := range users {
			x.live[tag][email] = true
		}
	}
}

func (x *fakeXray) AddUser(_ context.Context, tag, email, uuid string) error {
	if x.live[tag] == nil {
		return fmt.Errorf("rpc error: code = Unknown desc = app/proxyman/command: failed to get handler: %s > handler not found: %s", tag, tag)
	}
	if x.live[tag][email] {
		return fmt.Errorf("rpc error: code = Unknown desc = proxy/vless: User %s already exists.", email)
	}
	x.live[tag][email] = true
	if x.uuids == nil {
		x.uuids = map[string]string{}
	}
	x.uuids[email] = uuid
	x.adds++
	return nil
}

func (x *fakeXray) RemoveUser(_ context.Context, tag, email string) error {
	if !x.live[tag][email] {
		return fmt.Errorf("rpc error: code = Unknown desc = proxy/vless: User %s not found.", email)
	}
	delete(x.live[tag], email)
	return nil
}

func (x *fakeXray) QueryStats(_ context.Context, prefix string, _ bool) (map[string]int64, error) {
	out := map[string]int64{}
	for name, value := range x.counters {
		if strings.HasPrefix(name, prefix) {
			out[name] = value
		}
	}
	return out, nil
}

func (x *fakeXray) Close() error { return nil }

func (x *fakeXray) has(email string) bool {
	for _, users := range x.live {
		if users[email] {
			return true
		}
	}
	return false
}

func TestQuotaBlockSurvivesXrayRestart(t *testing.T) {
	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const alice, bob = "alice@example.com", "bob@example.com"
	quota := int64(100)
	tags := []string{"vless-reality", "vless-xhttp-plain"}
	setQuota := func(limit int64) {
		t.Helper()
		var policies []model.QuotaUserPolicy
		for _, email := range []string{alice, bob} {
			for _, tag := range tags {
				policies = append(policies, model.QuotaUserPolicy{Email: email, UUID: "uuid-" + email, InboundTag: tag, QuotaEnabled: true, MonthlyQuotaByte: &limit})
			}
		}
		if err := store.ReplaceQuotaPolicies(ctx, policies); err != nil {
			t.Fatal(err)
		}
	}
	setQuota(quota)

	xray := newFakeXray(map[string][]string{tags[0]: {alice, bob}, tags[1]: {alice, bob}})
	previous := newXrayStatsClient
	newXrayStatsClient = func(context.Context, string) (xrayStatsClient, error) { return xray, nil }
	defer func() { newXrayStatsClient = previous }()

	var logs bytes.Buffer
	var events, notifications []string
	blocked := 0
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	collector := &Collector{Store: store, Logger: logger, Quota: &QuotaEnforcer{
		Store: store, Runtime: xray, Logger: logger,
		OnEvent:        func(action, result string) { events = append(events, action+":"+result) },
		OnNotify:       func(event, _ string) { notifications = append(notifications, event) },
		OnBlockedUsers: func(n int) { blocked = n },
	}}
	collect := func() {
		t.Helper()
		if err := collector.CollectOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	usage := func() int64 {
		t.Helper()
		now := time.Now().UTC()
		used, err := store.ListUsageBetween(ctx, now.Add(-DefaultQuotaWindow), now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return used[alice]
	}

	xray.counters["user>>>"+alice+">>>traffic>>>uplink"] = 40
	xray.counters["user>>>"+alice+">>>traffic>>>downlink"] = 80
	collect()
	if xray.has(alice) || !xray.has(bob) || blocked != 1 {
		t.Fatalf("after the limit: alice=%v bob=%v blocked=%d", xray.has(alice), xray.has(bob), blocked)
	}
	eventsAtBlock, notificationsAtBlock := slices.Clone(events), slices.Clone(notifications)

	// The user is already absent in later cycles: nothing is reported again.
	logs.Reset()
	collect()
	collect()

	xray.restart()
	if !xray.has(alice) {
		t.Fatal("the fake Xray must load alice from its configuration file")
	}
	// Alice connects before the next cycle.
	xray.counters["user>>>"+alice+">>>traffic>>>downlink"] = 5
	collect()
	if xray.has(alice) || !xray.has(bob) || blocked != 1 {
		t.Fatalf("after the restart: alice=%v bob=%v blocked=%d", xray.has(alice), xray.has(bob), blocked)
	}
	if got := usage(); got != 125 {
		t.Fatalf("usage after the restart = %d, want 120 before it and 5 after it", got)
	}
	if !slices.Equal(events, eventsAtBlock) || !slices.Equal(notifications, notificationsAtBlock) || strings.Contains(logs.String(), "quota block applied") {
		t.Fatalf("a repeated block was reported: events %v, notifications %v\n%s", events, notifications, logs.String())
	}

	// A higher limit brings the user back in every inbound, and the next cycles leave them there.
	setQuota(1000)
	collect()
	collect()
	for _, tag := range tags {
		if !xray.live[tag][alice] {
			t.Fatalf("alice did not come back to %s", tag)
		}
	}
	if blocked != 0 {
		t.Fatalf("blocked = %d after the unblock", blocked)
	}
}

func TestQuotaBlockIsRetriedForAnInboundThatFailed(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	quota := int64(100)
	if err := store.ReplaceQuotaPolicies(ctx, []model.QuotaUserPolicy{{Email: "alice@example.com", UUID: "uuid", InboundTag: "vless-reality", QuotaEnabled: true, MonthlyQuotaByte: &quota}}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 4, 2, 1, 0, 0, 0, time.UTC)
	if err := store.AddDelta(ctx, "alice@example.com", 100, 0, now); err != nil {
		t.Fatal(err)
	}
	if err := store.SetQuotaBlocked(ctx, "alice@example.com", true, &now); err != nil {
		t.Fatal(err)
	}
	rt := &fakeRuntimeManager{removeErr: fmt.Errorf("connection refused")}
	blocked := 0
	enforcer := &QuotaEnforcer{Store: store, Runtime: rt, OnBlockedUsers: func(n int) { blocked = n }}
	if err := enforcer.Enforce(ctx, now); err == nil || !strings.Contains(err.Error(), "keep alice@example.com blocked") {
		t.Fatalf("a failed removal of a blocked user was not reported: %v", err)
	}
	if blocked != 1 {
		t.Fatalf("blocked = %d, want the user still counted as blocked", blocked)
	}
	rt.removeErr = nil
	if err := enforcer.Enforce(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(rt.removes) != 2 {
		t.Fatalf("removes = %v, want one in each run", rt.removes)
	}
}

// The configuration was saved while alice was over the limit, so a restart loads Xray without her.
func TestUnblockedUserComesBackAfterXrayRestart(t *testing.T) {
	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const alice, bob, tag = "alice@example.com", "bob@example.com", "vless-reality"
	now := time.Date(2026, 4, 2, 1, 0, 0, 0, time.UTC)
	quota := int64(100)
	policies := []model.QuotaUserPolicy{
		{Email: alice, UUID: "uuid-a", InboundTag: tag, QuotaEnabled: true, MonthlyQuotaByte: &quota},
		{Email: bob, UUID: "uuid-b", InboundTag: tag, QuotaEnabled: true, MonthlyQuotaByte: &quota},
	}
	setUsers := func(expiry *time.Time, enabled bool) {
		t.Helper()
		if err := store.ReplaceUserPolicies(ctx, []model.UserPolicy{{Username: "alice", Email: alice, UUID: "uuid-a", InboundTag: tag, Enabled: enabled, ExpiryAt: expiry}}); err != nil {
			t.Fatal(err)
		}
	}
	setUsers(nil, true)
	if err := store.ReplaceQuotaPolicies(ctx, policies); err != nil {
		t.Fatal(err)
	}
	if err := store.AddDelta(ctx, alice, 100, 0, now); err != nil {
		t.Fatal(err)
	}
	xray := newFakeXray(map[string][]string{tag: {bob}})
	enforcer := &QuotaEnforcer{Store: store, Runtime: xray}
	enforce := func(at time.Time) {
		t.Helper()
		if err := enforcer.Enforce(ctx, at); err != nil {
			t.Fatal(err)
		}
	}

	enforce(now)
	xray.restart()
	enforce(now.Add(time.Minute))
	if xray.has(alice) {
		t.Fatal("a user over the limit has access after a restart")
	}

	later := now.Add(DefaultQuotaWindow + 24*time.Hour)
	enforce(later)
	if !xray.has(alice) {
		t.Fatal("the window moved on, but the user is still blocked")
	}
	xray.restart()
	enforcer = &QuotaEnforcer{Store: store, Runtime: xray} // the agent restarts with the server
	enforce(later)
	if !xray.has(alice) {
		t.Fatal("a restart took the access away again")
	}

	// Access that ended for another reason does not come back.
	past := later.Add(-time.Hour)
	for _, end := range []func(){func() { setUsers(&past, true) }, func() { setUsers(nil, false) }} {
		end()
		xray.restart()
		enforce(later)
		if xray.has(alice) {
			t.Fatal("an expired or disabled user came back")
		}
	}
	setUsers(nil, true)
	enforce(later)

	// The CLI removes the user while a run still works with the older policies and adds them.
	if err := xray.RemoveUser(ctx, tag, alice); err != nil {
		t.Fatal(err)
	}
	enforce(later)
	if !xray.has(alice) {
		t.Fatal("the test needs the late addition")
	}

	// The email got a new identity before the policies arrived.
	renewed := slices.Clone(policies)
	renewed[0].UUID = "uuid-new"
	if err := store.ReplaceQuotaPolicies(ctx, renewed); err != nil {
		t.Fatal(err)
	}
	enforce(later)
	if !xray.has(alice) || xray.uuids[alice] != "uuid-new" {
		t.Fatalf("the old identity is still active: %v", xray.uuids)
	}

	// The users arrive before the limits: a removed user still has a limit then.
	if err := store.ReplaceUserPolicies(ctx, []model.UserPolicy{{Username: "bob", Email: bob, UUID: "uuid-b", InboundTag: tag, Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	enforce(later)
	if xray.has(alice) {
		t.Fatal("a removed user that a late run added is still connected")
	}
	enforce(later)
	if xray.has(alice) {
		t.Fatal("a removed user came back before the limits arrived")
	}
	setUsers(nil, true)
	enforce(later)

	// Over the limit again, and then a new identity: it must stay blocked.
	if err := store.AddDelta(ctx, alice, 100, 0, later); err != nil {
		t.Fatal(err)
	}
	enforce(later.Add(time.Hour))
	if err := store.ReplaceQuotaPolicies(ctx, policies); err != nil {
		t.Fatal(err)
	}
	adds := xray.adds
	enforce(later.Add(time.Hour))
	if xray.has(alice) || xray.adds != adds {
		t.Fatal("a user over the limit was added with a new identity")
	}

	if err := store.ReplaceQuotaPolicies(ctx, policies[1:]); err != nil {
		t.Fatal(err)
	}
	enforce(later)
	if xray.has(alice) || !xray.has(bob) {
		t.Fatalf("after the removal: alice=%v bob=%v", xray.has(alice), xray.has(bob))
	}
}

// A profile can be enabled in the workspace before the deploy that brings its inbound.
func TestMissingInboundDoesNotStopTheEnforcement(t *testing.T) {
	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const alice, bob, tag = "alice@example.com", "bob@example.com", "vless-reality"
	quota := int64(100)
	if err := store.ReplaceQuotaPolicies(ctx, []model.QuotaUserPolicy{
		{Email: alice, UUID: "uuid-a", InboundTag: "not-deployed", QuotaEnabled: true, MonthlyQuotaByte: &quota},
		{Email: alice, UUID: "uuid-a", InboundTag: tag, QuotaEnabled: true, MonthlyQuotaByte: &quota},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetQuotaBlocked(ctx, alice, false, nil); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := store.ReplaceUserPolicies(ctx, []model.UserPolicy{
		{Username: "alice", Email: alice, UUID: "uuid-a", InboundTag: tag, Enabled: true},
		{Username: "bob", Email: bob, UUID: "uuid-b", InboundTag: tag, Enabled: true, ExpiryAt: &past},
	}); err != nil {
		t.Fatal(err)
	}
	xray := newFakeXray(map[string][]string{tag: {bob}})
	previous := newXrayStatsClient
	newXrayStatsClient = func(context.Context, string) (xrayStatsClient, error) { return xray, nil }
	defer func() { newXrayStatsClient = previous }()
	quotas := &QuotaEnforcer{Store: store, Runtime: xray}
	if err := quotas.Enforce(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !xray.has(alice) {
		t.Fatal("the deployed inbound lacks the user")
	}

	// Even a failed limit does not keep an expired user.
	quotas.Runtime = &fakeRuntimeManager{addErr: fmt.Errorf("connection refused")}
	xray.live[tag][bob] = true
	collector := &Collector{Store: store, Quota: quotas, Expiry: &ExpiryEnforcer{Store: store, Runtime: xray}}
	if err := collector.CollectOnce(ctx); err == nil || !strings.Contains(err.Error(), "enforce quota") {
		t.Fatalf("the failed limit was not reported: %v", err)
	}
	if xray.has(bob) {
		t.Fatal("an expired user kept access")
	}
}
