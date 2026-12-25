package cli

import (
	"errors"
	"fmt"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/progress"
	"xraykeeper/internal/store/local"
)

func userAfterExpiryUpdate(u model.User, expiry *time.Time, now time.Time) (model.User, bool) {
	previousEffective := model.IsEffectivelyEnabled(u.Enabled, u.ExpiryDate, now)
	u.ExpiryDate = cloneTimePtr(expiry)
	if expiry == nil || expiry.UTC().After(now.UTC()) {
		u.Enabled = true
	}
	currentEffective := model.IsEffectivelyEnabled(u.Enabled, u.ExpiryDate, now)
	return u, previousEffective != currentEffective
}

// resetUserQuotaOnServer clears quota block for one user on one server.
func (a *App) resetUserQuotaOnServer(srv model.Server, username string) error {
	u, err := a.store.GetUser(a.ctx, srv.ID, username)
	if err != nil {
		return err
	}
	if a.dryRun {
		fmt.Fprintf(a.output(), "dry-run: would clear the quota block of user %s on %s (blocked in local state: %t)\n", u.Username, srv.Name, u.QuotaBlocked)
		return nil
	}
	if err := a.refuseOtherInstall(srv); err != nil {
		return err
	}
	if err := progress.Step(a.ctx, srv.Name, "quota.reset", func() error {
		_, err := a.fetchRemoteAgent(srv, "POST", a.agentURL("/quota/reset"), map[string]string{"email": u.Email})
		return err
	}); err != nil {
		return err
	}
	u.QuotaBlocked = false
	u.QuotaBlockedAt = nil
	if err := a.store.UpdateUser(a.ctx, u); err != nil {
		return err
	}
	return nil
}

// expiryPreview formats an expiry date for dry-run output.
func expiryPreview(expiry *time.Time) string {
	if expiry == nil {
		return "none"
	}
	return model.ExpiryDateString(expiry)
}

// quotaPreview formats a user's quota policy for dry-run output.
func quotaPreview(u model.User) string {
	limit := "default"
	if u.TrafficLimitByte != nil {
		limit = fmt.Sprintf("%d bytes", *u.TrafficLimitByte)
	}
	if !u.QuotaEnabled {
		return limit + " (not enforced)"
	}
	return limit
}

// dryRunSummary closes the output of a user mutation preview.
func (a *App) dryRunSummary() {
	fmt.Fprintln(a.output(), "dry-run: local state and servers unchanged")
}

// isNotFoundErr reports that the workspace has no such record.
func isNotFoundErr(err error) bool { return errors.Is(err, local.ErrNotFound) }
