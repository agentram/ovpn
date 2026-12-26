package local

import (
	"context"
	"strings"
)

// migrate brings the tables up to date. A new table or a new column with a default needs no new
// schemaVersion; see there.
func (s *Store) migrate(ctx context.Context) error {
	stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA foreign_keys=ON;`,
		`CREATE TABLE IF NOT EXISTS servers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			role TEXT NOT NULL DEFAULT 'vpn',
			host TEXT NOT NULL,
			domain TEXT NOT NULL,
			ssh_user TEXT NOT NULL,
			ssh_port INTEGER NOT NULL DEFAULT 22,
			ssh_identity_file TEXT NOT NULL DEFAULT '',
			ssh_known_hosts_file TEXT NOT NULL DEFAULT '',
			ssh_strict_host_key INTEGER NOT NULL DEFAULT 1,
			xray_version TEXT NOT NULL,
			reality_private_key TEXT NOT NULL,
			reality_public_key TEXT NOT NULL,
			reality_short_ids TEXT NOT NULL,
			reality_server_name TEXT NOT NULL,
			reality_target TEXT NOT NULL,
			reality_min_client_version TEXT NOT NULL DEFAULT '',
			vless_client_encryption TEXT NOT NULL DEFAULT '',
			vless_server_decryption TEXT NOT NULL DEFAULT '',
			primary_profile TEXT NOT NULL DEFAULT 'vless-reality-tcp-vision',
			enabled_profiles TEXT NOT NULL DEFAULT 'vless-reality-tcp-vision',
			proxy_preset TEXT NOT NULL DEFAULT '',
			proxy_service_uuid TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			last_deploy_at TEXT,
			deployed_settings TEXT NOT NULL DEFAULT '',
			country TEXT NOT NULL DEFAULT '',
			country_manual INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS subscription_nodes (
			server_id INTEGER PRIMARY KEY,
			applied_config BLOB,
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			username TEXT NOT NULL,
			uuid TEXT NOT NULL,
			email TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			expiry_date TEXT,
			traffic_limit_byte INTEGER,
			quota_enabled INTEGER NOT NULL DEFAULT 1,
			quota_blocked INTEGER NOT NULL DEFAULT 0,
			quota_blocked_at TEXT,
			notes TEXT NOT NULL DEFAULT '',
			tags_csv TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(server_id, username),
			UNIQUE(server_id, email),
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS user_tags (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			tag TEXT NOT NULL,
			UNIQUE(user_id, tag),
			FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS deploy_revisions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			revision TEXT NOT NULL,
			config_hash TEXT NOT NULL,
			applied_by TEXT NOT NULL,
			applied_at TEXT NOT NULL,
			status TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS backup_records (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER,
			type TEXT NOT NULL,
			path TEXT NOT NULL,
			sha256 TEXT NOT NULL,
			created_at TEXT NOT NULL,
			created_by TEXT NOT NULL,
			remote_path TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE IF NOT EXISTS stats_cache (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			email TEXT NOT NULL,
			window_type TEXT NOT NULL,
			window_start TEXT NOT NULL,
			uplink_bytes INTEGER NOT NULL,
			downlink_bytes INTEGER NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(server_id, email, window_type, window_start),
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS delivery_hosts (
			server_id INTEGER PRIMARY KEY,
			created_at TEXT NOT NULL,
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS pending_user_changes (
			server_id INTEGER NOT NULL,
			username TEXT NOT NULL,
			uuid TEXT NOT NULL,
			email TEXT NOT NULL,
			access INTEGER NOT NULL DEFAULT 1,
			quota INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			PRIMARY KEY(server_id, username, uuid, email),
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS deploy_settings (
			server_id INTEGER PRIMARY KEY,
			settings TEXT NOT NULL,
			pending TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL,
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`CREATE TABLE IF NOT EXISTS known_changes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			change_id TEXT NOT NULL UNIQUE,
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS proxy_backends (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			proxy_server_id INTEGER NOT NULL,
			backend_server_id INTEGER NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			priority INTEGER NOT NULL DEFAULT 100,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(proxy_server_id, backend_server_id),
			FOREIGN KEY(proxy_server_id) REFERENCES servers(id) ON DELETE CASCADE,
			FOREIGN KEY(backend_server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	optionalMigrations := []string{
		`ALTER TABLE servers ADD COLUMN reality_min_client_version TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE users ADD COLUMN quota_enabled INTEGER NOT NULL DEFAULT 1;`,
		`ALTER TABLE users ADD COLUMN quota_blocked INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE users ADD COLUMN quota_blocked_at TEXT;`,
		`ALTER TABLE servers ADD COLUMN role TEXT NOT NULL DEFAULT 'vpn';`,
		`ALTER TABLE servers ADD COLUMN proxy_preset TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE servers ADD COLUMN proxy_service_uuid TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE servers ADD COLUMN primary_profile TEXT NOT NULL DEFAULT 'vless-reality-tcp-vision';`,
		`ALTER TABLE servers ADD COLUMN enabled_profiles TEXT NOT NULL DEFAULT 'vless-reality-tcp-vision';`,
		`ALTER TABLE servers ADD COLUMN vless_client_encryption TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE servers ADD COLUMN vless_server_decryption TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE servers ADD COLUMN deployed_settings TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE servers ADD COLUMN country TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE servers ADD COLUMN country_manual INTEGER NOT NULL DEFAULT 0;`,
	}
	for _, stmt := range optionalMigrations {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return err
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE servers SET role='vpn' WHERE TRIM(COALESCE(role, ''))=''`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE servers SET proxy_preset='ru' WHERE role='proxy' AND TRIM(COALESCE(proxy_preset, ''))=''`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE servers SET primary_profile='vless-reality-tcp-vision' WHERE TRIM(COALESCE(primary_profile, ''))=''`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE servers SET enabled_profiles='vless-reality-tcp-vision' WHERE TRIM(COALESCE(enabled_profiles, ''))=''`); err != nil {
		return err
	}
	if err := s.migrateProxyRoutes(ctx); err != nil {
		return err
	}
	return s.stampSchema(ctx, schemaVersion, schemaRelease)
}

// migrateProxyRoutes creates proxy_routes, which lists the backends that an HA
// entry's last deploy routes to. Earlier versions did not record it, so the table
// is seeded with every link, enabled or not, of each deployed entry that is still
// enabled (cleanup disables an entry and removes its runtime) until the entry is
// applied again. Creation and seed commit together, so a failed seed is retried
// by the next open.
func (s *Store) migrateProxyRoutes(ctx context.Context) error {
	err := s.createProxyRoutes(ctx)
	if err == nil {
		return nil
	}
	// Another process may have created the table between our check and CREATE.
	if exists, e := s.tableExists(ctx, "proxy_routes"); e == nil && exists {
		return nil
	}
	return err
}

func (s *Store) createProxyRoutes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='proxy_routes'`).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE proxy_routes (
			proxy_server_id INTEGER NOT NULL,
			backend_server_id INTEGER NOT NULL,
			PRIMARY KEY(proxy_server_id, backend_server_id),
			FOREIGN KEY(proxy_server_id) REFERENCES servers(id) ON DELETE CASCADE,
			FOREIGN KEY(backend_server_id) REFERENCES servers(id) ON DELETE CASCADE
		);`,
		`INSERT OR IGNORE INTO proxy_routes (proxy_server_id, backend_server_id)
			SELECT pb.proxy_server_id, pb.backend_server_id FROM proxy_backends pb
			JOIN servers s ON s.id = pb.proxy_server_id
			WHERE s.role = 'proxy' AND s.enabled = 1 AND COALESCE(s.last_deploy_at, '') != ''`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}
