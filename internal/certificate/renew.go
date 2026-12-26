package certificate

import (
	"context"
	"log/slog"
	"time"
)

// RenewInterval is how often the renewal service looks at the certificate.
const RenewInterval = time.Hour

// Renew keeps the certificate valid until ctx ends. A failure never ends it: a restart would only
// ask the authority more often.
func (i *Issuer) Renew(ctx context.Context, logger *slog.Logger) {
	ticker := time.NewTicker(RenewInterval)
	defer ticker.Stop()
	for {
		i.renewOnce(ctx, logger)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// renewOnce renews the certificate if it is time for that, and saves why it could not.
func (i *Issuer) renewOnce(ctx context.Context, logger *slog.Logger) {
	settings, err := i.Settings()
	if err != nil {
		logger.Error("certificate settings cannot be read", "error", err)
		return
	}
	if settings == nil {
		logger.Info("the certificate is not managed here; nothing to renew")
		return
	}
	chain, err := i.readChain()
	if err != nil {
		logger.Error("certificate cannot be read", "error", err)
		return
	}
	if chain != nil && !settings.Manages(chain) {
		logger.Info("another tool replaced the certificate and has to renew it; nothing to renew")
		return
	}
	now := i.now()
	if !Due(chain, i.keyFits(chain), settings.Domain, now) || i.attempt.waits(now) {
		return
	}
	var status Status
	if err := readJSON(i.path(StatusFile), &status); err == nil && status.waits(now) {
		return
	}
	leaf, err := i.Issue(ctx, Request{Settings: *settings})
	if err == nil {
		logger.Info("certificate renewed", "valid_until", leaf.NotAfter.UTC().Format(time.RFC3339))
		return
	}
	if ctx.Err() != nil {
		return // The service stops; this says nothing about the certificate.
	}
	failure := classify(err, false)
	next := now.Add(min(max(fallbackRetryTime, failure.RetryAfter), maxRetryTime))
	status = Status{
		LastAttempt: now.UTC().Truncate(time.Second), NextAttempt: next.UTC().Truncate(time.Second),
		Code: failure.ErrorCode, Detail: failure.Detail,
	}
	logger.Error("certificate not renewed", "code", status.Code, "next_attempt", status.NextAttempt.Format(time.RFC3339))
	i.attempt = status
	if err := i.writeJSON(StatusFile, status); err != nil {
		logger.Error("renewal status cannot be saved", "error", err)
	}
}

// waits reports whether it is too early for another attempt. A clock that was wrong during the last
// one must not stop the renewal.
func (s Status) waits(now time.Time) bool {
	return !s.LastAttempt.After(now) && now.Before(s.NextAttempt) && now.Before(s.LastAttempt.Add(maxRetryTime))
}
