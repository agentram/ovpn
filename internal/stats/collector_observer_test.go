package stats

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/store/remote"
)

type fakeXrayStatsClient struct {
	stats map[string]int64
	err   error
}

func (f fakeXrayStatsClient) Close() error { return nil }

func (f fakeXrayStatsClient) QueryStats(context.Context, string, bool) (map[string]int64, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.stats, nil
}

type collectorObserver struct {
	starts      int
	finishes    int
	users       int
	active      int
	resets      int
	dbErrors    int
	reachable   []bool
	spikeDeltas []int64
}

func (o *collectorObserver) OnCollectStart() { o.starts++ }
func (o *collectorObserver) OnCollectFinish(_ time.Duration, users int, _ error) {
	o.finishes++
	o.users = users
}
func (o *collectorObserver) OnCounterReset()           { o.resets++ }
func (o *collectorObserver) OnDBWriteError(string)     { o.dbErrors++ }
func (o *collectorObserver) OnXrayAPIReachable(v bool) { o.reachable = append(o.reachable, v) }
func (o *collectorObserver) OnUsersActive(count int)   { o.active = count }
func (o *collectorObserver) OnUserSpike(deltaBytes int64) {
	o.spikeDeltas = append(o.spikeDeltas, deltaBytes)
}

func TestCollectorCollectOnceSuccessWithObserverAndSpike(t *testing.T) {
	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("open remote store: %v", err)
	}
	defer store.Close()

	restore := replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return fakeXrayStatsClient{stats: map[string]int64{
			"user>>>alice@test>>>traffic>>>uplink":   100,
			"user>>>alice@test>>>traffic>>>downlink": 50,
			"user>>>bob@test>>>traffic>>>uplink":     0,
			"user>>>bob@test>>>traffic>>>downlink":   0,
		}}, nil
	})
	defer restore()

	obs := &collectorObserver{}
	c := &Collector{Store: store, APIAddr: "fake", Observer: obs, SpikeDeltaBytes: 120}
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatalf("collect once: %v", err)
	}
	if obs.starts != 1 || obs.finishes != 1 || obs.users != 2 || obs.active != 1 {
		t.Fatalf("unexpected observer state: %+v", obs)
	}
	if len(obs.reachable) != 1 || !obs.reachable[0] {
		t.Fatalf("expected xray reachable observer, got %+v", obs.reachable)
	}
	if len(obs.spikeDeltas) != 1 || obs.spikeDeltas[0] != 150 {
		t.Fatalf("expected one spike delta 150, got %+v", obs.spikeDeltas)
	}
	if _, ok, err := store.GetMeta(ctx, "last_collect_at"); err != nil || !ok {
		t.Fatalf("expected last_collect_at meta, ok=%v err=%v", ok, err)
	}
	totals, err := store.ListTotals(ctx)
	if err != nil {
		t.Fatalf("list totals: %v", err)
	}
	if len(totals) != 1 || totals[0].Email != "alice@test" || totals[0].UplinkBytes != 100 || totals[0].DownlinkBytes != 50 {
		t.Fatalf("unexpected totals: %+v", totals)
	}
}

func TestCollectorCollectOnceClientAndQueryErrors(t *testing.T) {
	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("open remote store: %v", err)
	}
	defer store.Close()

	obs := &collectorObserver{}
	restore := replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return nil, errors.New("dial failed")
	})
	err = (&Collector{Store: store, APIAddr: "fake", Observer: obs}).CollectOnce(ctx)
	restore()
	if err == nil || !strings.Contains(err.Error(), "dial failed") {
		t.Fatalf("expected dial failure, got %v", err)
	}
	if len(obs.reachable) != 1 || obs.reachable[0] {
		t.Fatalf("expected unreachable observer, got %+v", obs.reachable)
	}

	obs = &collectorObserver{}
	restore = replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return fakeXrayStatsClient{err: errors.New("query failed")}, nil
	})
	err = (&Collector{Store: store, APIAddr: "fake", Observer: obs}).CollectOnce(ctx)
	restore()
	if err == nil || !strings.Contains(err.Error(), "query failed") {
		t.Fatalf("expected query failure, got %v", err)
	}
	if len(obs.reachable) != 1 || obs.reachable[0] {
		t.Fatalf("expected query unreachable observer, got %+v", obs.reachable)
	}
}

func TestCollectorRunStopsOnContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store, err := remote.Open(context.Background(), filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("open remote store: %v", err)
	}
	defer store.Close()

	restore := replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return fakeXrayStatsClient{stats: map[string]int64{}}, nil
	})
	defer restore()

	err = (&Collector{Store: store, APIAddr: "fake", Interval: time.Millisecond}).Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled, got %v", err)
	}
}

func replaceXrayStatsClient(fn func(context.Context, string) (xrayStatsClient, error)) func() {
	previous := newXrayStatsClient
	newXrayStatsClient = fn
	return func() { newXrayStatsClient = previous }
}

func TestCollectorStoresInboundTrafficPerProfile(t *testing.T) {
	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	counters := map[string]int64{
		"user>>>alice@global>>>traffic>>>uplink":         40,
		"user>>>alice@global>>>traffic>>>downlink":       60,
		"inbound>>>vless-reality>>>traffic>>>uplink":     40,
		"inbound>>>vless-reality>>>traffic>>>downlink":   60,
		"inbound>>>vless-xhttp-plain>>>traffic>>>uplink": 7,
		"inbound>>>api>>>traffic>>>uplink":               1000,
	}
	restore := replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return fakeXrayStatsClient{stats: counters}, nil
	})
	defer restore()
	// Connection data written while diagnostics were on, before they were turned off.
	old := time.Now().UTC().Add(-10 * 24 * time.Hour)
	if err := store.RecordConnectionEvents(ctx, []model.ConnectionEvent{{Timestamp: old, Email: "alice@global", Result: "accepted", InboundTag: "vless-reality"}}, 0, 0, old); err != nil {
		t.Fatal(err)
	}
	c := &Collector{Store: store, APIAddr: "fake"}
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	usage, err := store.ListProfileUsage(ctx, old, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range usage {
		if *u.AcceptedConnections != 0 || *u.ActiveUsers != 0 {
			t.Fatalf("old per-profile connection data kept: %s %d/%d", u.InboundTag, *u.AcceptedConnections, *u.ActiveUsers)
		}
	}
	counters["inbound>>>vless-reality>>>traffic>>>uplink"] = 45
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	usage, err = store.ListProfileUsage(ctx, time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(usage) != 2 || usage[0].InboundTag != "vless-reality" || usage[0].UplinkBytes != 45 || usage[0].DownlinkBytes != 60 || usage[1].TotalUplinkBytes != 7 {
		t.Fatalf("profile usage = %+v", usage)
	}
	totals, err := store.ListTotals(ctx)
	if err != nil || len(totals) != 1 || totals[0].UplinkBytes != 40 || totals[0].DownlinkBytes != 60 {
		t.Fatalf("user totals changed: %+v %v", totals, err)
	}
}

func inboundTotals(t *testing.T, store *remote.Store, tag string) (int64, int64) {
	t.Helper()
	usage, err := store.ListProfileUsage(context.Background(), time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range usage {
		if u.InboundTag == tag {
			return u.TotalUplinkBytes, u.TotalDownlinkBytes
		}
	}
	t.Fatalf("no profile usage for %s: %+v", tag, usage)
	return 0, 0
}

func TestCollectorInboundCounterResetAddsOnlyNewValue(t *testing.T) {
	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	counters := map[string]int64{
		"inbound>>>vless-reality>>>traffic>>>uplink":   100,
		"inbound>>>vless-reality>>>traffic>>>downlink": 200,
	}
	restore := replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return fakeXrayStatsClient{stats: counters}, nil
	})
	defer restore()
	c := &Collector{Store: store, APIAddr: "fake"}
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Xray restarted: counters start again from zero and are lower than before.
	counters["inbound>>>vless-reality>>>traffic>>>uplink"] = 30
	counters["inbound>>>vless-reality>>>traffic>>>downlink"] = 5
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if up, down := inboundTotals(t, store, "vless-reality"); up != 130 || down != 205 {
		t.Fatalf("totals after reset = %d/%d, want 130/205", up, down)
	}
	// Further growth after the restart counts only the difference.
	counters["inbound>>>vless-reality>>>traffic>>>uplink"] = 50
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if up, down := inboundTotals(t, store, "vless-reality"); up != 150 || down != 205 {
		t.Fatalf("totals after growth = %d/%d, want 150/205", up, down)
	}
}

func TestCollectorInboundUnchangedCounterAddsNothingAfterReopen(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	counters := map[string]int64{
		"inbound>>>vless-reality>>>traffic>>>uplink":   40,
		"inbound>>>vless-reality>>>traffic>>>downlink": 60,
	}
	restore := replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return fakeXrayStatsClient{stats: counters}, nil
	})
	defer restore()

	store, err := remote.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Collector{Store: store, APIAddr: "fake"}).CollectOnce(ctx); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = remote.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := (&Collector{Store: store, APIAddr: "fake"}).CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if up, down := inboundTotals(t, store, "vless-reality"); up != 40 || down != 60 {
		t.Fatalf("totals after reopen = %d/%d, want 40/60", up, down)
	}
}

// inboundFailingStatsClient fails only the inbound counters query.
type inboundFailingStatsClient struct {
	stats map[string]int64
}

func (inboundFailingStatsClient) Close() error { return nil }

func (f inboundFailingStatsClient) QueryStats(_ context.Context, prefix string, _ bool) (map[string]int64, error) {
	if strings.HasPrefix(prefix, "inbound>>>") {
		return nil, errors.New("inbound query failed")
	}
	return f.stats, nil
}

func TestCollectorInboundQueryFailureKeepsUserTotalsQuotaAndExpiry(t *testing.T) {
	ctx := context.Background()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	quota := int64(100)
	if err := store.ReplaceQuotaPolicies(ctx, []model.QuotaUserPolicy{{
		Email:            "alice@global",
		UUID:             "uuid-alice",
		InboundTag:       "vless-reality",
		QuotaEnabled:     true,
		MonthlyQuotaByte: &quota,
	}}); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().UTC().Add(-time.Hour)
	if err := store.ReplaceUserPolicies(ctx, []model.UserPolicy{{
		Username:   "bob",
		Email:      "bob@global",
		UUID:       "uuid-bob",
		Enabled:    true,
		ExpiryAt:   &expired,
		InboundTag: "vless-reality",
	}}); err != nil {
		t.Fatal(err)
	}

	restore := replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return inboundFailingStatsClient{stats: map[string]int64{
			"user>>>alice@global>>>traffic>>>uplink":   90,
			"user>>>alice@global>>>traffic>>>downlink": 60,
		}}, nil
	})
	defer restore()

	rt := &fakeRuntimeManager{}
	c := &Collector{
		Store:   store,
		APIAddr: "fake",
		Quota:   &QuotaEnforcer{Store: store, Runtime: rt},
		Expiry:  &ExpiryEnforcer{Store: store, Runtime: rt},
	}
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatalf("collect once: %v", err)
	}
	totals, err := store.ListTotals(ctx)
	if err != nil || len(totals) != 1 || totals[0].UplinkBytes != 90 || totals[0].DownlinkBytes != 60 {
		t.Fatalf("user totals = %+v %v", totals, err)
	}
	removed := map[string]bool{}
	for _, email := range rt.removes {
		removed[email] = true
	}
	if !removed["alice@global"] {
		t.Fatalf("quota check did not run, removes = %v", rt.removes)
	}
	if !removed["bob@global"] {
		t.Fatalf("expiry check did not run, removes = %v", rt.removes)
	}
}

func TestCollectorCountsXHTTPBehindRealityOnce(t *testing.T) {
	ctx := t.Context()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	counters := map[string]int64{
		"inbound>>>vless-reality>>>traffic>>>uplink":         100,
		"inbound>>>vless-reality>>>traffic>>>downlink":       200,
		"inbound>>>vless-xhttp-reality>>>traffic>>>uplink":   30,
		"inbound>>>vless-xhttp-reality>>>traffic>>>downlink": 210,
	}
	defer replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return fakeXrayStatsClient{stats: counters}, nil
	})()
	c := &Collector{Store: store, APIAddr: "fake"}
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if up, down := inboundTotals(t, store, "vless-reality"); up != 70 || down != 0 {
		t.Fatalf("REALITY = %d/%d, want 70/0", up, down)
	}
	if up, down := inboundTotals(t, store, "vless-xhttp-reality"); up != 30 || down != 210 {
		t.Fatalf("XHTTP = %d/%d, want 30/210", up, down)
	}
	counters["inbound>>>vless-reality>>>traffic>>>uplink"] = 150
	if err := c.CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if up, _ := inboundTotals(t, store, "vless-reality"); up != 120 {
		t.Fatalf("REALITY uplink = %d, want 120", up)
	}
}

func TestCollectorCountsXHTTPBehindTLSOnce(t *testing.T) {
	ctx := t.Context()
	store, err := remote.Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	defer replaceXrayStatsClient(func(context.Context, string) (xrayStatsClient, error) {
		return fakeXrayStatsClient{stats: map[string]int64{
			"inbound>>>vless-tcp-tls-selfsni-web>>>traffic>>>uplink": 100,
			"inbound>>>vless-xhttp-tls>>>traffic>>>uplink":           60,
			"inbound>>>hysteria2>>>traffic>>>uplink":                 5,
		}}, nil
	})()
	if err := (&Collector{Store: store, APIAddr: "fake"}).CollectOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for tag, want := range map[string]int64{"vless-tcp-tls-selfsni-web": 40, "vless-xhttp-tls": 60, "hysteria2": 5} {
		if up, _ := inboundTotals(t, store, tag); up != want {
			t.Errorf("%s = %d, want %d", tag, up, want)
		}
	}
}
