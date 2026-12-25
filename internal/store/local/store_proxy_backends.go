package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

// AddProxyBackend attaches a backend server to a proxy server.
func (s *Store) AddProxyBackend(ctx context.Context, pb *model.ProxyBackend) error {
	now := util.NowUTC().Format(time.RFC3339)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO proxy_backends (
			proxy_server_id, backend_server_id, enabled, priority, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?)
	`, pb.ProxyServerID, pb.BackendServerID, boolToInt(pb.Enabled), pb.Priority, now, now)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	pb.ID = id
	return nil
}

// UpsertProxyBackend inserts or updates a proxy-to-backend attachment.
func (s *Store) UpsertProxyBackend(ctx context.Context, pb *model.ProxyBackend) error {
	now := util.NowUTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO proxy_backends (
			proxy_server_id, backend_server_id, enabled, priority, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(proxy_server_id, backend_server_id) DO UPDATE SET
			enabled=excluded.enabled,
			priority=excluded.priority,
			updated_at=excluded.updated_at
	`, pb.ProxyServerID, pb.BackendServerID, boolToInt(pb.Enabled), pb.Priority, now, now)
	return err
}

// DeleteProxyBackend removes a proxy-to-backend attachment.
func (s *Store) DeleteProxyBackend(ctx context.Context, proxyServerID, backendServerID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM proxy_backends WHERE proxy_server_id=? AND backend_server_id=?`, proxyServerID, backendServerID)
	return err
}

// ListProxyBackends returns the backend attachments for a proxy server.
func (s *Store) ListProxyBackends(ctx context.Context, proxyServerID int64) ([]model.ProxyBackend, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id, proxy_server_id, backend_server_id, enabled, priority, created_at, updated_at
		FROM proxy_backends pb
		WHERE pb.proxy_server_id=?
		ORDER BY pb.priority ASC, pb.backend_server_id ASC
	`, proxyServerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.ProxyBackend
	for rows.Next() {
		var pb model.ProxyBackend
		var enabled int
		var created, updated string
		if err := rows.Scan(
			&pb.ID, &pb.ProxyServerID, &pb.BackendServerID, &enabled, &pb.Priority, &created, &updated,
		); err != nil {
			return nil, err
		}
		pb.Enabled = enabled == 1
		pb.CreatedAt, _ = time.Parse(time.RFC3339, created)
		pb.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
		out = append(out, pb)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		full, err := s.GetServerByID(ctx, out[i].BackendServerID)
		if err != nil {
			return nil, fmt.Errorf("load backend server %d: %w", out[i].BackendServerID, err)
		}
		out[i].BackendServer = full
	}
	return out, nil
}

// ListAttachedBackendServers returns the backend server records attached to a proxy server.
func (s *Store) ListAttachedBackendServers(ctx context.Context, proxyServerID int64) ([]model.Server, error) {
	mappings, err := s.ListProxyBackends(ctx, proxyServerID)
	if err != nil {
		return nil, err
	}
	out := make([]model.Server, 0, len(mappings))
	for _, pb := range mappings {
		if !pb.Enabled || pb.BackendServer == nil {
			continue
		}
		out = append(out, *pb.BackendServer)
	}
	return out, nil
}

// SetProxyRoutes records the backends that the entry's successful deploy routes to.
func (s *Store) SetProxyRoutes(ctx context.Context, proxyServerID int64, backendServerIDs []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM proxy_routes WHERE proxy_server_id=?`, proxyServerID); err != nil {
		return err
	}
	for _, id := range backendServerIDs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO proxy_routes (proxy_server_id, backend_server_id) VALUES (?, ?)`, proxyServerID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProxyRoutes lists the backends that the entry may route to.
func (s *Store) ProxyRoutes(ctx context.Context, proxyServerID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT backend_server_id FROM proxy_routes WHERE proxy_server_id=? ORDER BY backend_server_id`, proxyServerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AddProxyRoutes adds backends that the entry is about to route to. A deploy that
// fails after the entry went live then still counts them as routed.
func (s *Store) AddProxyRoutes(ctx context.Context, proxyServerID int64, backendServerIDs []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range backendServerIDs {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO proxy_routes (proxy_server_id, backend_server_id) VALUES (?, ?)`, proxyServerID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListDrainingBackendServers returns enabled backend servers that the entry still
// routes to although their link is detached or disabled. They must keep the pool
// service user until the entry is applied without them.
func (s *Store) ListDrainingBackendServers(ctx context.Context, proxyServerID int64) ([]model.Server, error) {
	exists, err := s.tableExists(ctx, "proxy_routes")
	if err != nil || !exists {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.backend_server_id FROM proxy_routes r
		LEFT JOIN proxy_backends pb ON pb.proxy_server_id = r.proxy_server_id AND pb.backend_server_id = r.backend_server_id
		WHERE r.proxy_server_id=? AND COALESCE(pb.enabled, 0) = 0
		ORDER BY r.backend_server_id ASC
	`, proxyServerID)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var out []model.Server
	for _, id := range ids {
		server, err := s.GetServerByID(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("load backend server %d: %w", id, err)
		}
		if server.Enabled && server.IsVPN() {
			out = append(out, *server)
		}
	}
	return out, nil
}

// BackendEntryServers returns the entries that need the backend's pool service user:
// those with an enabled link to it and those whose last deploy still routes to it.
func (s *Store) BackendEntryServers(ctx context.Context, backendServerID int64) ([]int64, error) {
	query := `SELECT proxy_server_id FROM proxy_backends WHERE backend_server_id=? AND enabled=1`
	args := []any{backendServerID}
	exists, err := s.tableExists(ctx, "proxy_routes")
	if err != nil {
		return nil, err
	}
	if exists {
		query += ` UNION SELECT proxy_server_id FROM proxy_routes WHERE backend_server_id=?`
		args = append(args, backendServerID)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY 1`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) tableExists(ctx context.Context, table string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n)
	return n > 0, err
}

// BackendHasAttachedProxy reports whether the backend participates in at least one enabled proxy mapping.
func (s *Store) BackendHasAttachedProxy(ctx context.Context, backendServerID int64) (bool, error) {
	var found int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1
		FROM proxy_backends
		WHERE backend_server_id=? AND enabled=1
		LIMIT 1
	`, backendServerID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return found == 1, nil
}
