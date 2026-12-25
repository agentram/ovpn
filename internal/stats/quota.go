package stats

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/store/remote"
)

const DefaultQuotaWindow = 30 * 24 * time.Hour
const DefaultWindow30DQuotaBytes int64 = 300 * 1024 * 1024 * 1024

// RuntimeManager adds and removes users from the live Xray inbound.
type RuntimeManager interface {
	AddUser(ctx context.Context, inboundTag, email, uuid string) error
	RemoveUser(ctx context.Context, inboundTag, email string) error
}

// QuotaEnforcer applies hard rolling-window caps by removing users from the live Xray inbound when
// they exceed their quota, then adding them back automatically when usage drops below the cap.
// Both are applied again on every run, because after a restart Xray loads its config file: it still
// has a user who was blocked later, and lacks a user who was blocked when it was written.
type QuotaEnforcer struct {
	Store                     *remote.Store
	Runtime                   RuntimeManager
	DefaultWindow30DQuotaByte int64
	Window                    time.Duration
	Logger                    *slog.Logger
	OnEvent                   func(action, result string)
	OnBlockedUsers            func(blocked int)
	OnUsageBands              func(over80 int, over95 int)
	OnNotify                  func(event, message string)

	// mu keeps a run that read older policies from removing a user that a later run unblocked.
	mu sync.Mutex
	// kept are the users, with their UUIDs, that this process added after a block. One who leaves
	// the policies is removed again, and one with a new UUID is replaced: a run with older policies
	// can add a user right after the CLI removed them.
	kept map[runtimeIdentity]string
}

type runtimeIdentity struct{ inboundTag, email string }

// Enforce blocks users whose rolling-window usage meets their quota and unblocks those that have dropped back below it.
func (q *QuotaEnforcer) Enforce(ctx context.Context, now time.Time) error {
	if q == nil || q.Store == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	window := q.Window
	if window <= 0 {
		window = DefaultQuotaWindow
	}
	windowEnd := now.UTC()
	windowStart := windowEnd.Add(-window)

	defaultQuota := q.DefaultWindow30DQuotaByte
	if defaultQuota <= 0 {
		defaultQuota = DefaultWindow30DQuotaBytes
	}

	policies, err := q.Store.ListQuotaPolicies(ctx)
	if err != nil {
		return err
	}
	states, err := q.Store.ListQuotaStates(ctx)
	if err != nil {
		return err
	}
	usageByEmail, err := q.Store.ListUsageBetween(ctx, windowStart, windowEnd)
	if err != nil {
		return err
	}
	users, err := q.Store.ListUserPolicies(ctx)
	if err != nil {
		return err
	}
	active := map[string]bool{}
	for _, u := range users {
		active[u.Email] = model.IsEffectivelyEnabled(u.Enabled, u.ExpiryAt, windowEnd)
	}
	inactive := map[string]bool{}
	for _, p := range policies {
		// The CLI sends the users before the limits, so a removed user can still have a limit here.
		inactive[p.Email] = len(users) > 0 && !active[p.Email]
	}

	blockedEmails := map[string]bool{}
	over80Emails := map[string]bool{}
	over95Emails := map[string]bool{}
	firstErr := q.dropRemoved(ctx, policies, inactive)

	for _, p := range policies {
		quota := defaultQuota
		if p.MonthlyQuotaByte != nil && *p.MonthlyQuotaByte > 0 {
			quota = *p.MonthlyQuotaByte
		}

		state, hadBlock := states[p.Email]
		isBlocked := state.Blocked
		add := func() error {
			if inactive[p.Email] {
				return nil
			}
			return q.runtimeAdd(ctx, p.InboundTag, p.Email, p.UUID)
		}
		keep := func() {
			if hadBlock {
				if err := add(); err != nil {
					firstErr = combineFirst(firstErr, fmt.Errorf("keep access of %s after a block: %w", p.Email, err))
				}
			}
		}
		usage := usageByEmail[p.Email]

		if !p.QuotaEnabled {
			if !isBlocked {
				keep()
				continue
			}
			if err := add(); err != nil {
				firstErr = combineFirst(firstErr, fmt.Errorf("unblock %s after quota disabled: %w", p.Email, err))
				blockedEmails[p.Email] = true
				continue
			}
			if err := q.Store.SetQuotaBlocked(ctx, p.Email, false, nil); err != nil {
				firstErr = combineFirst(firstErr, fmt.Errorf("clear quota block for %s: %w", p.Email, err))
				blockedEmails[p.Email] = true
				continue
			}
			q.recordEvent("unblock", "success")
			q.notify("quota_unblock", fmt.Sprintf("quota unblock applied for %s because enforcement is disabled", p.Email))
			q.logger().Info("quota block cleared because enforcement disabled", "email", p.Email)
			continue
		}

		if quota <= 0 {
			continue
		}

		usageRatio := float64(usage) / float64(quota)
		if usageRatio >= 0.80 {
			over80Emails[p.Email] = true
		}
		if usageRatio >= 0.95 {
			over95Emails[p.Email] = true
		}

		if isBlocked {
			if usage >= quota {
				blockedEmails[p.Email] = true
				if err := q.runtimeRemove(ctx, p.InboundTag, p.Email); err != nil {
					firstErr = combineFirst(firstErr, fmt.Errorf("keep %s blocked: %w", p.Email, err))
				}
				continue
			}
			if err := add(); err != nil {
				firstErr = combineFirst(firstErr, fmt.Errorf("unblock %s: %w", p.Email, err))
				blockedEmails[p.Email] = true
				continue
			}
			if err := q.Store.SetQuotaBlocked(ctx, p.Email, false, nil); err != nil {
				firstErr = combineFirst(firstErr, fmt.Errorf("clear quota block for %s: %w", p.Email, err))
				blockedEmails[p.Email] = true
				continue
			}
			q.recordEvent("unblock", "success")
			q.notify("quota_unblock", fmt.Sprintf("quota unblock applied for %s when usage dropped below rolling 30d quota", p.Email))
			q.logger().Info("quota unblock applied in rolling window", "email", p.Email, "window_start", windowStart.Format(time.RFC3339), "window_end", windowEnd.Format(time.RFC3339), "window_usage_bytes", usage, "window_quota_bytes", quota)
			continue
		}

		if usage < quota {
			keep()
			continue
		}

		if err := q.runtimeRemove(ctx, p.InboundTag, p.Email); err != nil {
			firstErr = combineFirst(firstErr, fmt.Errorf("block %s: %w", p.Email, err))
			continue
		}
		blockedAt := now.UTC()
		if err := q.Store.SetQuotaBlocked(ctx, p.Email, true, &blockedAt); err != nil {
			firstErr = combineFirst(firstErr, fmt.Errorf("persist quota block for %s: %w", p.Email, err))
			continue
		}
		blockedEmails[p.Email] = true
		q.recordEvent("block", "success")
		q.notify("quota_block", fmt.Sprintf("quota block applied for %s in rolling 30d window", p.Email))
		q.logger().Warn("quota block applied", "email", p.Email, "window_start", windowStart.Format(time.RFC3339), "window_end", windowEnd.Format(time.RFC3339), "window_usage_bytes", usage, "window_quota_bytes", quota)
	}

	if q.OnBlockedUsers != nil {
		q.OnBlockedUsers(len(blockedEmails))
	}
	if q.OnUsageBands != nil {
		q.OnUsageBands(len(over80Emails), len(over95Emails))
	}
	return firstErr
}

// runtimeAdd re-adds a user to the live inbound, validating that the runtime identity is complete.
// An inbound that Xray does not have yet has nothing to add to: the deploy that brings it has the user.
func (q *QuotaEnforcer) runtimeAdd(ctx context.Context, inboundTag, email, uuid string) error {
	if q.Runtime == nil {
		return fmt.Errorf("runtime manager is not configured")
	}
	if strings.TrimSpace(inboundTag) == "" || strings.TrimSpace(email) == "" || strings.TrimSpace(uuid) == "" {
		return fmt.Errorf("runtime identity is incomplete")
	}
	if err := q.Runtime.AddUser(ctx, inboundTag, email, uuid); err != nil {
		if isRuntimeMissingError(err) {
			return nil
		}
		if !isRuntimeAlreadyPresentError(err) {
			q.recordEvent("unblock", "error")
			return err
		}
	}
	if q.kept == nil {
		q.kept = map[runtimeIdentity]string{}
	}
	q.kept[runtimeIdentity{inboundTag, email}] = uuid
	return nil
}

// dropRemoved removes users that this process added and that have no access any more, and
// replaces those whose email now belongs to another UUID.
func (q *QuotaEnforcer) dropRemoved(ctx context.Context, policies []model.QuotaUserPolicy, inactive map[string]bool) error {
	wanted := map[runtimeIdentity]string{}
	for _, p := range policies {
		wanted[runtimeIdentity{p.InboundTag, p.Email}] = p.UUID
	}
	var firstErr error
	for id, uuid := range q.kept {
		now := wanted[id]
		if now == uuid && !inactive[id.email] {
			continue
		}
		if err := q.runtimeRemove(ctx, id.inboundTag, id.email); err != nil {
			firstErr = combineFirst(firstErr, fmt.Errorf("remove %s, who has no access any more: %w", id.email, err))
			continue
		}
		if now != "" && !inactive[id.email] {
			// Records the new UUID.
			if err := q.runtimeAdd(ctx, id.inboundTag, id.email, now); err != nil {
				q.kept[id] = uuid // for the next run
				firstErr = combineFirst(firstErr, fmt.Errorf("replace %s: %w", id.email, err))
			}
		}
	}
	return firstErr
}

// runtimeRemove removes a user from the live inbound, validating that the runtime identity is complete.
// A user who is not there is already removed.
func (q *QuotaEnforcer) runtimeRemove(ctx context.Context, inboundTag, email string) error {
	if q.Runtime == nil {
		return fmt.Errorf("runtime manager is not configured")
	}
	if strings.TrimSpace(inboundTag) == "" || strings.TrimSpace(email) == "" {
		return fmt.Errorf("runtime identity is incomplete")
	}
	if err := q.Runtime.RemoveUser(ctx, inboundTag, email); err != nil && !isRuntimeMissingError(err) {
		q.recordEvent("block", "error")
		return err
	}
	delete(q.kept, runtimeIdentity{inboundTag, email})
	return nil
}

// logger returns the enforcer's logger, falling back to the default logger.
func (q *QuotaEnforcer) logger() *slog.Logger {
	if q != nil && q.Logger != nil {
		return q.Logger
	}
	return slog.Default()
}

// recordEvent reports a quota action and result to the optional observer.
func (q *QuotaEnforcer) recordEvent(action, result string) {
	if q != nil && q.OnEvent != nil {
		q.OnEvent(action, result)
	}
}

// notify forwards a quota event to the optional notification callback.
func (q *QuotaEnforcer) notify(event, message string) {
	if q != nil && q.OnNotify != nil {
		q.OnNotify(event, message)
	}
}

// combineFirst keeps the first non-nil error, used to surface the earliest failure in a batch.
func combineFirst(current error, next error) error {
	if current != nil {
		return current
	}
	return next
}

func isRuntimeAlreadyPresentError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(text, "already exists") ||
		strings.Contains(text, "already exist")
}
