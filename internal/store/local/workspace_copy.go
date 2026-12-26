package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"xraykeeper/internal/model"
)

// Records of workspace_meta about the encrypted copies of the workspace. An older program does not
// know them and leaves them alone.
const (
	metaLastCopy = "last_copy_at"
	metaCopyID   = "copy_id"
	// metaHoldDelivery stops the automatic copies of subscriptions to the servers after an import.
	metaHoldDelivery = "delivery_held_since"
)

// SecretKey returns the configured secret key as it is written in the variable or the file.
func SecretKey() (string, bool, error) { return readRawSecretKey() }

// SharedDirectory reports a folder that serves more than a workspace, such as the home folder.
func SharedDirectory(info fs.FileInfo) bool { return sharedDirectory(info) }

// SSHAccess returns the servers with what is needed to reach them, without reading their keys.
func (s *Store) SSHAccess(ctx context.Context) ([]model.Server, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,role,host,ssh_user,ssh_port,ssh_identity_file,ssh_known_hosts_file,ssh_strict_host_key FROM servers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var servers []model.Server
	for rows.Next() {
		var srv model.Server
		var strict int
		if err := rows.Scan(&srv.ID, &srv.Name, &srv.Role, &srv.Host, &srv.SSHUser, &srv.SSHPort, &srv.SSHIdentityFile, &srv.SSHKnownHostsFile, &strict); err != nil {
			return nil, err
		}
		srv.SSHStrictHostKey = strict == 1
		servers = append(servers, srv)
	}
	return servers, rows.Err()
}

// SetSSHFiles changes where the SSH key and the host keys of a server are, and nothing else.
func (s *Store) SetSSHFiles(ctx context.Context, serverID int64, identity, knownHosts string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET ssh_identity_file=?, ssh_known_hosts_file=? WHERE id=?`, identity, knownHosts, serverID)
	return err
}

// CheckSecrets reports whether the secret key opens every encrypted value. An empty key stands for
// no key.
func (s *Store) CheckSecrets(ctx context.Context, secretKey string) error {
	rows, err := s.db.QueryContext(ctx, `SELECT name,reality_private_key,vless_client_encryption,vless_server_decryption FROM servers`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var values [3]string
		if err := rows.Scan(&name, &values[0], &values[1], &values[2]); err != nil {
			return err
		}
		for _, value := range values {
			if !strings.HasPrefix(value, encryptedFieldPrefix) {
				continue
			}
			if secretKey == "" {
				return fmt.Errorf("the keys of %s are encrypted, and there is no secret key", name)
			}
			key, err := parseSecretKey(secretKey)
			if err != nil {
				return err
			}
			if _, err := openField(key, value); err != nil {
				return fmt.Errorf("the secret key does not open the keys of %s", name)
			}
		}
	}
	return rows.Err()
}

// CheckIntegrity reads the whole database and reports damage.
func (s *Store) CheckIntegrity(ctx context.Context) error {
	var result string
	if err := s.db.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New("the database is damaged: " + result)
	}
	return nil
}

// LastCopy returns when the last encrypted copy of the workspace was made, or the zero time.
func (s *Store) LastCopy(ctx context.Context) (time.Time, error) {
	value, err := s.meta(ctx, metaLastCopy)
	if err != nil || value == "" {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, value)
}

// SetLastCopy records when the last encrypted copy was made.
func (s *Store) SetLastCopy(ctx context.Context, at time.Time) error {
	return s.setMeta(ctx, metaLastCopy, at.UTC().Format(time.RFC3339))
}

// CopyID returns the short name of this workspace in the names of its copies. It keeps fresh when
// there is none yet.
func (s *Store) CopyID(ctx context.Context, fresh string) (string, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO workspace_meta (key, value) VALUES (?, ?)`, metaCopyID, fresh); err != nil {
		return "", err
	}
	return s.meta(ctx, metaCopyID)
}

// ForgetCopyID lets the next copy choose a new name.
func (s *Store) ForgetCopyID(ctx context.Context) error { return s.deleteMeta(ctx, metaCopyID) }

// HoldDelivery stops the automatic copies of subscriptions to the servers until ReleaseDelivery.
func (s *Store) HoldDelivery(ctx context.Context) error {
	return s.setMeta(ctx, metaHoldDelivery, time.Now().UTC().Format(time.RFC3339))
}

// DeliveryHeld reports whether the automatic copies are stopped.
func (s *Store) DeliveryHeld(ctx context.Context) (bool, error) {
	value, err := s.meta(ctx, metaHoldDelivery)
	return value != "", err
}

// ReleaseDelivery allows the automatic copies again.
func (s *Store) ReleaseDelivery(ctx context.Context) error {
	return s.deleteMeta(ctx, metaHoldDelivery)
}

func (s *Store) deleteMeta(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM workspace_meta WHERE key=?`, key)
	return err
}

func (s *Store) meta(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM workspace_meta WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *Store) setMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO workspace_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}
