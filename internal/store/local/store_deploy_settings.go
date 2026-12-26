package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"xraykeeper/internal/util"
)

// DeploySettings are the settings of a deploy that are not columns of the server record, by the
// name of their variable. Only values that differ from the defaults are kept.
type DeploySettings struct {
	Values map[string]string
	// Pending names the values that changed after the last deploy.
	Pending []string
}

// DeploySettings reads the saved settings of a server. The second result is false when nothing was
// recorded yet: a server from before 2.2.0, or one that was never deployed.
func (s *Store) DeploySettings(ctx context.Context, serverID int64) (DeploySettings, bool, error) {
	var out DeploySettings
	exists, err := s.tableExists(ctx, "deploy_settings")
	if err != nil || !exists {
		return out, false, err
	}
	var raw, pending string
	err = s.db.QueryRowContext(ctx, `SELECT settings, pending FROM deploy_settings WHERE server_id=?`, serverID).Scan(&raw, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	if raw, err = decryptSensitiveField(raw); err != nil {
		return out, false, fmt.Errorf("read the deploy settings: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &out.Values); err != nil {
		return out, false, errors.New("the saved deploy settings are damaged")
	}
	out.Pending = util.ParseCSV(pending)
	return out, true, nil
}

// SaveDeploySettings replaces the settings of a server. They can hold a bot token and a password,
// so all of them are encrypted together like the keys of the server.
func (s *Store) SaveDeploySettings(ctx context.Context, serverID int64, settings DeploySettings) error {
	return saveDeploySettings(ctx, s.db, serverID, settings)
}

func saveDeploySettings(ctx context.Context, db execer, serverID int64, settings DeploySettings) error {
	if settings.Values == nil {
		settings.Values = map[string]string{}
	}
	raw, err := json.Marshal(settings.Values)
	if err != nil {
		return err
	}
	sealed, err := encryptSensitiveField(string(raw))
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO deploy_settings (server_id, settings, pending, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(server_id) DO UPDATE SET settings=excluded.settings, pending=excluded.pending, updated_at=excluded.updated_at`,
		serverID, sealed, strings.Join(settings.Pending, ","), util.NowUTC().Format(time.RFC3339))
	return err
}

// encryptDeploySettings encrypts settings that were saved before the workspace had a secret key.
func (s *Store) encryptDeploySettings(ctx context.Context, serverID int64) error {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT settings FROM deploy_settings WHERE server_id=?`, serverID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && strings.HasPrefix(raw, encryptedFieldPrefix) {
		return nil
	}
	if err != nil {
		return err
	}
	sealed, err := encryptSensitiveField(raw)
	if err != nil || sealed == raw {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE deploy_settings SET settings=? WHERE server_id=? AND settings=?`, sealed, serverID, raw)
	return err
}
