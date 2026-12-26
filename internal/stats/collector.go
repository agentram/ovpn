package stats

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"xraykeeper/internal/store/remote"
	"xraykeeper/internal/xrayapi"
)

type Observer interface {
	OnCollectStart()
	OnCollectFinish(duration time.Duration, users int, err error)
	OnCounterReset()
	OnDBWriteError(operation string)
	OnXrayAPIReachable(reachable bool)
	OnUsersActive(count int)
	OnUserSpike(deltaBytes int64)
}

type xrayStatsClient interface {
	Close() error
	QueryStats(ctx context.Context, namePrefix string, reset bool) (map[string]int64, error)
}

var newXrayStatsClient = func(ctx context.Context, apiAddr string) (xrayStatsClient, error) {
	return xrayapi.New(ctx, apiAddr)
}

const DefaultUserSpikeDeltaBytes int64 = 1 * 1024 * 1024 * 1024

// Collector periodically reads cumulative counters from Xray and stores deltas in remote SQLite.
// It is intentionally single-flight (mu lock in CollectOnce) so manual and ticker-triggered runs
// cannot race and double-count traffic.
type Collector struct {
	Store      *remote.Store
	APIAddr    string
	Interval   time.Duration
	InboundTag string
	// SpikeDeltaBytes is the per-user total (uplink+downlink) delta threshold for one
	// collection cycle that marks unusual traffic burst activity.
	SpikeDeltaBytes int64
	Logger          *slog.Logger
	Observer        Observer
	Quota           *QuotaEnforcer
	Expiry          *ExpiryEnforcer

	mu sync.Mutex
}

// Run collects stats on a ticker until ctx is canceled, performing one collection immediately on start.
func (c *Collector) Run(ctx context.Context) error {
	if c.Interval <= 0 {
		c.Interval = 30 * time.Second
	}
	log := c.logger().With("component", "stats-collector", "api_addr", c.APIAddr, "interval", c.Interval.String())
	log.Info("collector started")
	ticker := time.NewTicker(c.Interval)
	defer ticker.Stop()
	if err := c.CollectOnce(ctx); err != nil {
		log.Warn("initial collection failed", "error", err)
	}
	for {
		select {
		case <-ctx.Done():
			log.Info("collector stopped", "reason", ctx.Err())
			return ctx.Err()
		case <-ticker.C:
			if err := c.CollectOnce(ctx); err != nil {
				log.Warn("collection tick failed", "error", err)
			}
		}
	}
}

// CollectOnce reads Xray counters, persists deltas, and runs quota and expiry enforcement under a single-flight lock.
func (c *Collector) CollectOnce(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Observer != nil {
		c.Observer.OnCollectStart()
	}
	start := time.Now()
	usersSeen := 0
	usersActive := 0
	var retErr error
	defer func() {
		if c.Observer != nil {
			c.Observer.OnCollectFinish(time.Since(start), usersSeen, retErr)
			c.Observer.OnUsersActive(usersActive)
		}
	}()

	api, err := newXrayStatsClient(ctx, c.APIAddr)
	if err != nil {
		if c.Observer != nil {
			c.Observer.OnXrayAPIReachable(false)
		}
		retErr = err
		return retErr
	}
	defer api.Close()

	statsMap, err := api.QueryStats(ctx, "user>>>", false)
	if err != nil {
		if c.Observer != nil {
			c.Observer.OnXrayAPIReachable(false)
		}
		retErr = err
		return retErr
	}
	if c.Observer != nil {
		c.Observer.OnXrayAPIReachable(true)
	}
	users := xrayapi.ParseUserCounters(statsMap)
	usersSeen = len(users)
	now := time.Now().UTC()
	c.logger().Debug("stats collected", "users", len(users), "timestamp", now.Format(time.RFC3339))

	for _, u := range users {
		upDelta, err := c.consumeCounter(ctx, "user>>>"+u.Email+">>>traffic>>>uplink", u.Email, u.Uplink, true, now)
		if err != nil {
			retErr = err
			return retErr
		}
		downDelta, err := c.consumeCounter(ctx, "user>>>"+u.Email+">>>traffic>>>downlink", u.Email, u.Downlink, false, now)
		if err != nil {
			retErr = err
			return retErr
		}
		totalDelta := upDelta + downDelta
		if totalDelta > 0 {
			usersActive++
		}
		if c.Observer != nil && totalDelta >= c.spikeThresholdBytes() {
			c.Observer.OnUserSpike(totalDelta)
		}
	}
	// Per-profile traffic is reported next to user traffic; it never blocks quota or expiry.
	if err := c.collectInbounds(ctx, api, now); err != nil {
		c.logger().Warn("inbound stats not collected", "error", err)
	}
	if err := c.Store.CleanupProfileConnections(ctx, now, 0); err != nil {
		c.logger().Warn("old per-profile connection data not removed", "error", err)
	}
	if err := c.Store.SetMeta(ctx, "last_collect_at", now.Format(time.RFC3339)); err != nil {
		if c.Observer != nil {
			c.Observer.OnDBWriteError("set_meta_last_collect_at")
		}
		retErr = err
		return retErr
	}
	if c.Quota != nil {
		if err := c.Quota.Enforce(ctx, now); err != nil {
			// Expired users must lose access also when a limit could not be applied.
			retErr = fmt.Errorf("enforce quota: %w", err)
		}
	}
	if c.Expiry != nil {
		if err := c.Expiry.Enforce(ctx, now); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("enforce expiry: %w", err))
			return retErr
		}
	}
	return retErr
}

// consumeCounter computes the delta against the stored counter, persisting both atomically, and returns the delta.
func (c *Collector) consumeCounter(ctx context.Context, counterKey, email string, current int64, uplink bool, now time.Time) (int64, error) {
	prev, ok, err := c.Store.GetCounter(ctx, counterKey)
	if err != nil {
		if c.Observer != nil {
			c.Observer.OnDBWriteError("get_counter")
		}
		return 0, err
	}
	// Counters are cumulative. When current < previous we treat it as a reset and use the new
	// value as delta to avoid dropping post-reset traffic.
	delta, reset := computeDelta(prev.Value, ok, current)
	if reset {
		c.logger().Warn("counter reset detected", "email", email, "counter", counterKey)
		if c.Observer != nil {
			c.Observer.OnCounterReset()
		}
		if err := c.Store.SetMeta(ctx, "last_reset_at", now.Format(time.RFC3339)); err != nil {
			if c.Observer != nil {
				c.Observer.OnDBWriteError("set_meta_last_reset_at")
			}
			return 0, err
		}
	}
	var upDelta, downDelta int64
	if uplink {
		upDelta = delta
	} else {
		downDelta = delta
	}
	// Persist the delta and advance the source counter atomically. Splitting these into two
	// writes risks double-counting: a failure (or crash) after the delta commit but before the
	// counter advance would replay the same delta on the next collection.
	if err := c.Store.AddDeltaAndAdvanceCounter(ctx, email, upDelta, downDelta, now, counterKey, current); err != nil {
		if c.Observer != nil {
			c.Observer.OnDBWriteError("add_delta")
		}
		return 0, fmt.Errorf("persist delta and counter for %s: %w", email, err)
	}
	if delta > 0 {
		direction := "downlink"
		if uplink {
			direction = "uplink"
		}
		c.logger().Debug("delta persisted", "email", email, "direction", direction, "delta_bytes", delta)
	}
	return delta, nil
}

// outerInbounds names the inbound on 443 that passes the traffic of another one on. Xray counts such
// traffic on both.
var outerInbounds = map[string]string{
	"vless-xhttp-reality": "vless-reality",
	"vless-xhttp-tls":     "vless-tcp-tls-selfsni-web",
}

// collectInbounds stores per-inbound traffic deltas, the source of per-profile usage.
func (c *Collector) collectInbounds(ctx context.Context, api xrayStatsClient, now time.Time) error {
	statsMap, err := api.QueryStats(ctx, "inbound>>>", false)
	if err != nil {
		return err
	}
	counters := xrayapi.ParseInboundCounters(statsMap)
	// The inner inbounds are read first, and their traffic is taken off the outer ones.
	tags := make([]string, 0, len(counters))
	for tag := range counters {
		if outerInbounds[tag] != "" {
			tags = append([]string{tag}, tags...)
		} else {
			tags = append(tags, tag)
		}
	}
	inner := map[string]int64{}
	for _, tag := range tags {
		in := counters[tag]
		for _, direction := range []struct {
			name    string
			current int64
		}{{"uplink", in.Uplink}, {"downlink", in.Downlink}} {
			key := "inbound>>>" + in.Tag + ">>>traffic>>>" + direction.name
			prev, ok, err := c.Store.GetCounter(ctx, key)
			if err != nil {
				return err
			}
			delta, _ := computeDelta(prev.Value, ok, direction.current)
			if outer := outerInbounds[tag]; outer != "" {
				inner[outer+direction.name] = delta
			} else {
				delta = max(0, delta-inner[tag+direction.name])
			}
			up, down := delta, int64(0)
			if direction.name == "downlink" {
				up, down = 0, delta
			}
			if err := c.Store.AddInboundDeltaAndAdvanceCounter(ctx, in.Tag, up, down, now, key, direction.current); err != nil {
				if c.Observer != nil {
					c.Observer.OnDBWriteError("add_inbound_delta")
				}
				return err
			}
		}
	}
	return nil
}

// spikeThresholdBytes returns the per-cycle per-user delta that marks a traffic spike.
func (c *Collector) spikeThresholdBytes() int64 {
	if c != nil && c.SpikeDeltaBytes > 0 {
		return c.SpikeDeltaBytes
	}
	return DefaultUserSpikeDeltaBytes
}

// logger returns the collector's logger, falling back to the default logger.
func (c *Collector) logger() *slog.Logger {
	if c != nil && c.Logger != nil {
		return c.Logger
	}
	return slog.Default()
}
