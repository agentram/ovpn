package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

// profileUserSaltKey names the random salt that turns a user into an opaque per-profile key.
// Only counts of these keys leave the store.
const profileUserSaltKey = "profile_user_salt"

// AddInboundDeltaAndAdvanceCounter persists a traffic delta of one inbound and advances its
// source counter in one transaction, like AddDeltaAndAdvanceCounter does for users.
func (s *Store) AddInboundDeltaAndAdvanceCounter(ctx context.Context, inboundTag string, upDelta, downDelta int64, ts time.Time, counterName string, counterValue int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if upDelta > 0 || downDelta > 0 {
		day := dayStart(ts).Format(time.RFC3339)
		now := util.NowUTC().Format(time.RFC3339)
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO inbound_traffic_daily (inbound_tag, window_start, uplink_bytes, downlink_bytes)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(inbound_tag, window_start)
			DO UPDATE SET
				uplink_bytes=inbound_traffic_daily.uplink_bytes + excluded.uplink_bytes,
				downlink_bytes=inbound_traffic_daily.downlink_bytes + excluded.downlink_bytes
		`, inboundTag, day, upDelta, downDelta); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO inbound_traffic_total (inbound_tag, uplink_bytes, downlink_bytes, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(inbound_tag)
			DO UPDATE SET
				uplink_bytes=inbound_traffic_total.uplink_bytes + excluded.uplink_bytes,
				downlink_bytes=inbound_traffic_total.downlink_bytes + excluded.downlink_bytes,
				updated_at=excluded.updated_at
		`, inboundTag, upDelta, downDelta, now); err != nil {
			return err
		}
	}
	if err := upsertCounterTx(ctx, tx, counterName, counterValue, util.NowUTC().Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

// recordProfileConnectionsTx adds access-log events to the daily per-profile connection
// counts and to the set of opaque keys that counts distinct active users.
func recordProfileConnectionsTx(ctx context.Context, tx *sql.Tx, events []model.ConnectionEvent, now time.Time, nowText string) error {
	salt := ""
	for _, ev := range events {
		tag := strings.TrimSpace(ev.InboundTag)
		email := strings.TrimSpace(ev.Email)
		if tag == "" || email == "" {
			continue
		}
		if salt == "" {
			var err error
			if salt, err = profileUserSalt(ctx, tx); err != nil {
				return err
			}
		}
		ts := ev.Timestamp.UTC()
		if ts.IsZero() {
			ts = now
		}
		day := dayStart(ts).Format(time.RFC3339)
		accepted, blocked := 1, 0
		if ev.Blocked {
			accepted, blocked = 0, 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO profile_connection_daily (inbound_tag, window_start, accepted_count, blocked_count, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(inbound_tag, window_start)
			DO UPDATE SET
				accepted_count=profile_connection_daily.accepted_count + excluded.accepted_count,
				blocked_count=profile_connection_daily.blocked_count + excluded.blocked_count,
				updated_at=excluded.updated_at
		`, tag, day, accepted, blocked, nowText); err != nil {
			return err
		}
		if ev.Blocked {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO profile_user_daily (inbound_tag, window_start, user_key) VALUES (?, ?, ?)
		`, tag, day, profileUserKey(salt, email)); err != nil {
			return err
		}
	}
	return nil
}

func profileUserSalt(ctx context.Context, tx *sql.Tx) (string, error) {
	var salt string
	err := tx.QueryRowContext(ctx, `SELECT v FROM collector_meta WHERE k=?`, profileUserSaltKey).Scan(&salt)
	if err == nil && salt != "" {
		return salt, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	salt = hex.EncodeToString(raw)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO collector_meta (k, v, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v, updated_at=excluded.updated_at
	`, profileUserSaltKey, salt, util.NowUTC().Format(time.RFC3339))
	return salt, err
}

func profileUserKey(salt, email string) string {
	sum := sha256.Sum256([]byte(salt + "\x00" + email))
	return hex.EncodeToString(sum[:16])
}

// ListProfileUsage returns per-profile traffic of the UTC day and totals. With connections
// set, it also returns the day's connection counts and distinct active users per profile.
func (s *Store) ListProfileUsage(ctx context.Context, day time.Time, connections bool) ([]model.ProfileUsage, error) {
	start := dayStart(day).Format(time.RFC3339)
	rows := map[string]*model.ProfileUsage{}
	row := func(tag string) *model.ProfileUsage {
		if rows[tag] == nil {
			rows[tag] = &model.ProfileUsage{InboundTag: tag}
		}
		return rows[tag]
	}
	scan := func(query string, args []any, apply func(*sql.Rows) error) error {
		result, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer result.Close()
		for result.Next() {
			if err := apply(result); err != nil {
				return err
			}
		}
		return result.Err()
	}
	if err := scan(`SELECT inbound_tag, uplink_bytes, downlink_bytes FROM inbound_traffic_total`, nil, func(r *sql.Rows) error {
		var tag string
		var up, down int64
		if err := r.Scan(&tag, &up, &down); err != nil {
			return err
		}
		u := row(tag)
		u.TotalUplinkBytes, u.TotalDownlinkBytes = up, down
		return nil
	}); err != nil {
		return nil, err
	}
	if err := scan(`SELECT inbound_tag, uplink_bytes, downlink_bytes FROM inbound_traffic_daily WHERE window_start=?`, []any{start}, func(r *sql.Rows) error {
		var tag string
		var up, down int64
		if err := r.Scan(&tag, &up, &down); err != nil {
			return err
		}
		u := row(tag)
		u.UplinkBytes, u.DownlinkBytes = up, down
		return nil
	}); err != nil {
		return nil, err
	}
	if connections {
		if err := scan(`SELECT inbound_tag, accepted_count, blocked_count FROM profile_connection_daily WHERE window_start=?`, []any{start}, func(r *sql.Rows) error {
			var tag string
			var accepted, blocked int64
			if err := r.Scan(&tag, &accepted, &blocked); err != nil {
				return err
			}
			u := row(tag)
			u.AcceptedConnections, u.BlockedConnections = &accepted, &blocked
			return nil
		}); err != nil {
			return nil, err
		}
		if err := scan(`SELECT inbound_tag, COUNT(*) FROM profile_user_daily WHERE window_start=? GROUP BY inbound_tag`, []any{start}, func(r *sql.Rows) error {
			var tag string
			var users int64
			if err := r.Scan(&tag, &users); err != nil {
				return err
			}
			row(tag).ActiveUsers = &users
			return nil
		}); err != nil {
			return nil, err
		}
	}
	out := make([]model.ProfileUsage, 0, len(rows))
	for tag, u := range rows {
		if profile, ok := model.TransportProfileByInboundTag(tag); ok {
			u.Profile = profile.Name
		}
		if connections {
			zero := func(v **int64) {
				if *v == nil {
					n := int64(0)
					*v = &n
				}
			}
			zero(&u.AcceptedConnections)
			zero(&u.BlockedConnections)
			zero(&u.ActiveUsers)
		}
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InboundTag < out[j].InboundTag })
	return out, nil
}

// CleanupProfileConnections removes per-profile connection counts and active-user keys older
// than the retention. The collector runs it, so it also runs when connection diagnostics
// are off and the tailer that writes these rows is stopped.
func (s *Store) CleanupProfileConnections(ctx context.Context, now time.Time, retention time.Duration) error {
	if retention <= 0 {
		retention = DefaultConnectionRetention
	}
	cutoff := now.UTC().Add(-retention).Format(time.RFC3339)
	for _, table := range []string{"profile_connection_daily", "profile_user_daily"} {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE window_start < ?`, cutoff); err != nil {
			return err
		}
	}
	return nil
}

func dayStart(ts time.Time) time.Time {
	ts = ts.UTC()
	return time.Date(ts.Year(), ts.Month(), ts.Day(), 0, 0, 0, 0, time.UTC)
}
