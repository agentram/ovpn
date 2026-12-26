package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

func normalizeServerForStorage(srv *model.Server) {
	srv.RealityMinClientVersion = strings.TrimSpace(srv.RealityMinClientVersion)
	srv.Country = model.NormalizeCountry(srv.Country)
	srv.Role = model.NormalizeServerRole(srv.Role)
	if srv.Role == "" {
		srv.Role = model.ServerRoleVPN
	}
	if srv.Role == model.ServerRoleProxy {
		srv.ProxyPreset = model.NormalizeProxyPreset(srv.ProxyPreset)
	}
	srv.PrimaryProfile = srv.NormalizedPrimaryProfile()
	srv.EnabledProfiles = srv.EnabledProfilesCSV()
}

// AddServer inserts a new server record and assigns its ID.
func (s *Store) AddServer(ctx context.Context, srv *model.Server) error {
	if err := s.markProfiles(ctx, srv); err != nil {
		return err
	}
	return addServer(ctx, s.db, srv)
}

func addServer(ctx context.Context, db execer, srv *model.Server) error {
	normalizeServerForStorage(srv)
	if err := srv.Validate(); err != nil {
		return err
	}
	realityPrivateKey, err := encryptSensitiveField(srv.RealityPrivateKey)
	if err != nil {
		return err
	}
	vlessClientEncryption, err := encryptSensitiveField(srv.VLESSClientEncryption)
	if err != nil {
		return err
	}
	vlessServerDecryption, err := encryptSensitiveField(srv.VLESSServerDecryption)
	if err != nil {
		return err
	}
	now := util.NowUTC().Format(time.RFC3339)
	res, err := db.ExecContext(ctx, `
		INSERT INTO servers (
			name, role, host, domain, ssh_user, ssh_port, ssh_identity_file, ssh_known_hosts_file,
			ssh_strict_host_key, xray_version, reality_private_key, reality_public_key,
			reality_short_ids, reality_server_name, reality_target, reality_min_client_version, vless_client_encryption,
			vless_server_decryption, primary_profile, enabled_profiles,
			proxy_preset, proxy_service_uuid, enabled, created_at, updated_at, country, country_manual
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, srv.Name, srv.Role, srv.Host, srv.Domain, srv.SSHUser, srv.SSHPort, srv.SSHIdentityFile, srv.SSHKnownHostsFile,
		boolToInt(srv.SSHStrictHostKey), srv.XrayVersion, realityPrivateKey, srv.RealityPublicKey,
		srv.RealityShortIDs, srv.RealityServerName, srv.RealityTarget, srv.RealityMinClientVersion, vlessClientEncryption,
		vlessServerDecryption, srv.PrimaryProfile, srv.EnabledProfiles,
		srv.ProxyPreset, srv.ProxyServiceUUID, boolToInt(srv.Enabled), now, now, srv.Country, boolToInt(srv.CountryManual))
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	srv.ID = id
	return nil
}

// UpdateServer persists changes to an existing server record.
// The country is saved only by its own setters, so a stale copy cannot undo it.
func (s *Store) UpdateServer(ctx context.Context, srv *model.Server) error {
	normalizeServerForStorage(srv)
	if err := srv.Validate(); err != nil {
		return err
	}
	realityPrivateKey, err := encryptSensitiveField(srv.RealityPrivateKey)
	if err != nil {
		return err
	}
	vlessClientEncryption, err := encryptSensitiveField(srv.VLESSClientEncryption)
	if err != nil {
		return err
	}
	vlessServerDecryption, err := encryptSensitiveField(srv.VLESSServerDecryption)
	if err != nil {
		return err
	}
	if err := s.markProfiles(ctx, srv); err != nil {
		return err
	}
	now := util.NowUTC().Format(time.RFC3339)
	_, err = s.db.ExecContext(ctx, `
		UPDATE servers SET
			role=?, host=?, domain=?, ssh_user=?, ssh_port=?, ssh_identity_file=?, ssh_known_hosts_file=?,
			ssh_strict_host_key=?, xray_version=?, reality_private_key=?, reality_public_key=?,
			reality_short_ids=?, reality_server_name=?, reality_target=?, reality_min_client_version=?, vless_client_encryption=?,
			vless_server_decryption=?, primary_profile=?, enabled_profiles=?,
			proxy_preset=?, proxy_service_uuid=?, enabled=?, updated_at=?
		WHERE id=?
	`, srv.Role, srv.Host, srv.Domain, srv.SSHUser, srv.SSHPort, srv.SSHIdentityFile, srv.SSHKnownHostsFile,
		boolToInt(srv.SSHStrictHostKey), srv.XrayVersion, realityPrivateKey, srv.RealityPublicKey,
		srv.RealityShortIDs, srv.RealityServerName, srv.RealityTarget, srv.RealityMinClientVersion, vlessClientEncryption,
		vlessServerDecryption, srv.PrimaryProfile, srv.EnabledProfiles,
		srv.ProxyPreset, srv.ProxyServiceUUID, boolToInt(srv.Enabled), now, srv.ID)
	if err != nil {
		return err
	}
	return s.encryptDeploySettings(ctx, srv.ID)
}

// SetServerLastDeploy stamps a server's last successful deploy time.
func (s *Store) SetServerLastDeploy(ctx context.Context, serverID int64) error {
	now := util.NowUTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET last_deploy_at=?, updated_at=? WHERE id=?`, now, now, serverID)
	return err
}

// SetServerCountry saves only the country, so it cannot overwrite a concurrent change of
// other settings. A manual choice, also an empty one, is never replaced by detection.
func (s *Store) SetServerCountry(ctx context.Context, serverID int64, country string, manual bool) error {
	return s.saveCountry(ctx, country, manual, `id=?`, serverID)
}

// SetDetectedServerCountry saves a detected country unless the operator has chosen one.
func (s *Store) SetDetectedServerCountry(ctx context.Context, serverID int64, country string) error {
	return s.saveCountry(ctx, country, false, `id=? AND country_manual=0`, serverID)
}

func (s *Store) saveCountry(ctx context.Context, country string, manual bool, where string, serverID int64) error {
	country = model.NormalizeCountry(country)
	if err := model.ValidateCountry(country); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET country=?, country_manual=?, updated_at=? WHERE `+where,
		country, boolToInt(manual), util.NowUTC().Format(time.RFC3339), serverID)
	return err
}

// selectServers is the column list that scanServer reads.
func (s *Store) selectServers() string {
	return `SELECT id, name, role, host, domain, ssh_user, ssh_port, ssh_identity_file, ssh_known_hosts_file,
		ssh_strict_host_key, xray_version, reality_private_key, reality_public_key, reality_short_ids,
		reality_server_name, reality_target, reality_min_client_version, vless_client_encryption, vless_server_decryption,
		primary_profile, enabled_profiles,
		proxy_preset, proxy_service_uuid, enabled, created_at, updated_at, last_deploy_at, ` + s.countryColumns() + ` FROM servers`
}

// countryColumns read as unset in a read-only workspace that an older version created.
func (s *Store) countryColumns() string {
	if s.noCountry {
		return "'', 0"
	}
	return "country, country_manual"
}

// GetServerByName returns the server with the given name.
func (s *Store) GetServerByName(ctx context.Context, name string) (*model.Server, error) {
	srv, err := scanServer(s.db.QueryRowContext(ctx, s.selectServers()+` WHERE name=?`, name))
	return srv, named("server", name, err)
}

// GetServerByID returns the server with the given ID.
func (s *Store) GetServerByID(ctx context.Context, id int64) (*model.Server, error) {
	row := s.db.QueryRowContext(ctx, s.selectServers()+` WHERE id=?`, id)
	return scanServer(row)
}

// ListServers returns all server records.
func (s *Store) ListServers(ctx context.Context) ([]model.Server, error) {
	rows, err := s.db.QueryContext(ctx, s.selectServers()+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Server
	for rows.Next() {
		srv, err := scanServerRows(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *srv)
	}
	return out, rows.Err()
}

// SetVLESSEncryptionForServers stores one VLESS Encryption pair on all selected
// servers atomically, preventing a partially updated HA cluster.
func (s *Store) SetVLESSEncryptionForServers(ctx context.Context, serverIDs []int64, clientEncryption, serverDecryption string) error {
	if len(serverIDs) == 0 {
		return errors.New("at least one server is required")
	}
	encryptedClient, err := encryptSensitiveField(clientEncryption)
	if err != nil {
		return err
	}
	encryptedServer, err := encryptSensitiveField(serverDecryption)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := util.NowUTC().Format(time.RFC3339)
	for _, serverID := range serverIDs {
		result, err := tx.ExecContext(ctx, `
			UPDATE servers
			SET vless_client_encryption=?, vless_server_decryption=?, updated_at=?
			WHERE id=?
		`, encryptedClient, encryptedServer, now, serverID)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 1 {
			return named("server", fmt.Sprint(serverID), ErrNotFound)
		}
	}
	return tx.Commit()
}

// DeleteServerByName removes a server record and its dependent rows.
// Dependents are removed explicitly so the result does not depend on the foreign_keys pragma.
func (s *Store) DeleteServerByName(ctx context.Context, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback()
	}()

	var serverID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM servers WHERE name=?`, name).Scan(&serverID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return named("server", name, ErrNotFound)
		}
		return err
	}

	for _, stmt := range []string{
		`DELETE FROM user_tags WHERE user_id IN (SELECT id FROM users WHERE server_id=?)`,
		`DELETE FROM users WHERE server_id=?`,
		`DELETE FROM subscription_nodes WHERE server_id=?`,
		`DELETE FROM deploy_revisions WHERE server_id=?`,
		`DELETE FROM deploy_settings WHERE server_id=?`,
		`DELETE FROM stats_cache WHERE server_id=?`,
		`DELETE FROM proxy_backends WHERE proxy_server_id=?1 OR backend_server_id=?1`,
		`DELETE FROM proxy_routes WHERE proxy_server_id=?1 OR backend_server_id=?1`,
		`DELETE FROM delivery_hosts WHERE server_id=?`,
		`DELETE FROM backup_records WHERE server_id=?`,
		`DELETE FROM servers WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, serverID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_meta WHERE key IN (?, ?)`, adoptKey(serverID), placeholderKey(serverID)); err != nil {
		return err
	}
	return tx.Commit()
}

// ServerDependents describes local rows that belong to a server.
type ServerDependents struct {
	Users            int
	SubscriptionNode bool
	DeployRevisions  int
	BackupRecords    int
	// Backends are servers this server proxies to; Proxies are servers that proxy to it.
	Backends []string
	Proxies  []string
	// OnlyBackendOf lists enabled proxies for which this server is the only enabled backend.
	OnlyBackendOf []string
}

// ServerDependents reports what DeleteServerByName would remove for the server.
func (s *Store) ServerDependents(ctx context.Context, serverID int64) (ServerDependents, error) {
	var d ServerDependents
	var node int
	for _, q := range []struct {
		query string
		dest  *int
	}{
		{`SELECT COUNT(*) FROM users WHERE server_id=?`, &d.Users},
		{`SELECT COUNT(*) FROM subscription_nodes WHERE server_id=?`, &node},
		{`SELECT COUNT(*) FROM deploy_revisions WHERE server_id=?`, &d.DeployRevisions},
		{`SELECT COUNT(*) FROM backup_records WHERE server_id=?`, &d.BackupRecords},
	} {
		if err := s.db.QueryRowContext(ctx, q.query, serverID).Scan(q.dest); err != nil {
			return d, err
		}
	}
	d.SubscriptionNode = node > 0
	var err error
	if d.Backends, err = s.serverNames(ctx, `SELECT s.name FROM proxy_backends pb JOIN servers s ON s.id=pb.backend_server_id WHERE pb.proxy_server_id=? ORDER BY s.name`, serverID); err != nil {
		return d, err
	}
	if d.Proxies, err = s.serverNames(ctx, `SELECT s.name FROM proxy_backends pb JOIN servers s ON s.id=pb.proxy_server_id WHERE pb.backend_server_id=? ORDER BY s.name`, serverID); err != nil {
		return d, err
	}
	d.OnlyBackendOf, err = s.serverNames(ctx, `SELECT s.name FROM proxy_backends pb JOIN servers s ON s.id=pb.proxy_server_id
		WHERE pb.backend_server_id=?1 AND pb.enabled=1 AND s.enabled=1
		AND NOT EXISTS (SELECT 1 FROM proxy_backends o WHERE o.proxy_server_id=pb.proxy_server_id AND o.backend_server_id<>?1 AND o.enabled=1)
		ORDER BY s.name`, serverID)
	return d, err
}

func (s *Store) serverNames(ctx context.Context, query string, serverID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}
