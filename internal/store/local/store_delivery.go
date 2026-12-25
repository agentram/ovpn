package local

import (
	"context"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

// SetSubscriptionDelivery marks or unmarks a server as a subscription delivery host.
func (s *Store) SetSubscriptionDelivery(ctx context.Context, serverID int64, enabled bool) error {
	if !enabled {
		_, err := s.db.ExecContext(ctx, `DELETE FROM delivery_hosts WHERE server_id=?`, serverID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO delivery_hosts (server_id, created_at) VALUES (?, ?) ON CONFLICT DO NOTHING`,
		serverID, util.NowUTC().Format(time.RFC3339))
	return err
}

// SubscriptionDelivery reports whether the server hosts subscription delivery.
func (s *Store) SubscriptionDelivery(ctx context.Context, serverID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_hosts WHERE server_id=?`, serverID).Scan(&n)
	return n > 0, err
}

// SubscriptionDeliveryServers lists servers that host subscription delivery, including disabled
// ones: a disabled server may still serve until delivery is turned off there.
func (s *Store) SubscriptionDeliveryServers(ctx context.Context) ([]model.Server, error) {
	servers, err := s.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	var out []model.Server
	for _, srv := range servers {
		ok, err := s.SubscriptionDelivery(ctx, srv.ID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, srv)
		}
	}
	return out, nil
}
