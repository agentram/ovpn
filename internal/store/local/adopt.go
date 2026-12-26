package local

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
)

// Adopted is a server that was read from its own installation.
type Adopted struct {
	Server *model.Server
	Users  []*model.User
	// Differences are what a deploy would change on the server. With any, the server is saved out of
	// use and without a deploy, until the operator accepts them.
	Differences []string
	// Change is the ID of the last change of the server, which this workspace knows from now on. It is
	// empty when the server has none.
	Change string
	// Settings are the deploy settings that the server uses.
	Settings map[string]string
	// PlaceholderReality is set when the REALITY key was made up. RealityFor are servers with such a key
	// that get the real one of this server.
	PlaceholderReality bool
	RealityFor         []int64
	// Files writes what belongs to the server outside the database, and returns how to undo it.
	Files func() (undo func(), err error)
}

func adoptKey(serverID int64) string { return "adopted:" + strconv.FormatInt(serverID, 10) }

func placeholderKey(serverID int64) string {
	return "adopted-reality:" + strconv.FormatInt(serverID, 10)
}

// SaveAdopted saves the server, its users and its files together, or nothing.
func (s *Store) SaveAdopted(ctx context.Context, adopted Adopted) error {
	// Releases before 2.2.0 know neither a server that waits nor the last change of a server. The mark
	// comes first: without a server it does no harm.
	if err := s.MarkMoved(ctx); err != nil {
		return err
	}
	if err := s.markProfiles(ctx, adopted.Server); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	srv := adopted.Server
	srv.Enabled = len(adopted.Differences) == 0
	if err := addServer(ctx, tx, srv); err != nil {
		return err
	}
	for _, u := range adopted.Users {
		u.ServerID = srv.ID
		if err := addUserAsIs(ctx, tx, u); err != nil {
			return err
		}
	}
	if err := saveDeploySettings(ctx, tx, srv.ID, DeploySettings{Values: adopted.Settings}); err != nil {
		return err
	}
	if adopted.Change != "" {
		if err := addKnownChange(ctx, tx, adopted.Change); err != nil {
			return err
		}
	}
	if adopted.PlaceholderReality {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO workspace_meta (key, value) VALUES (?, '1')`, placeholderKey(srv.ID)); err != nil {
			return err
		}
	}
	for _, id := range adopted.RealityFor {
		key, err := encryptSensitiveField(srv.RealityPrivateKey)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET reality_private_key=?, reality_public_key=?, reality_short_ids=? WHERE id=?`, key, srv.RealityPublicKey, srv.RealityShortIDs, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_meta WHERE key=?`, placeholderKey(id)); err != nil {
			return err
		}
	}
	if len(adopted.Differences) == 0 {
		now := util.NowUTC().Truncate(time.Second)
		stamp := now.Format(time.RFC3339)
		if _, err := tx.ExecContext(ctx, `UPDATE servers SET last_deploy_at=?, deployed_settings=? WHERE id=?`,
			stamp, deploySettingsValue(stamp, srv.DeploySettingsHash(model.DeployRelations{})), srv.ID); err != nil {
			return err
		}
		srv.LastDeployAt = &now
	} else {
		raw, err := json.Marshal(adopted.Differences)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO workspace_meta (key, value) VALUES (?, ?)`, adoptKey(srv.ID), string(raw)); err != nil {
			return err
		}
	}
	undo := func() {}
	if adopted.Files != nil {
		if undo, err = adopted.Files(); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		undo()
		return err
	}
	return nil
}

// AdoptDifferences returns the differences of an adopted server that nobody accepted yet.
func (s *Store) AdoptDifferences(ctx context.Context, serverID int64) ([]string, error) {
	if exists, err := s.tableExists(ctx, "workspace_meta"); err != nil || !exists {
		return nil, err
	}
	value, err := s.meta(ctx, adoptKey(serverID))
	if err != nil || value == "" {
		return nil, err
	}
	var differences []string
	if err := json.Unmarshal([]byte(value), &differences); err != nil || len(differences) == 0 {
		return nil, errors.Join(errors.New("the differences of this server are not readable"), err)
	}
	return differences, nil
}

// SetAdoptDifferences replaces the list of a server that waits, for example after the server changed.
func (s *Store) SetAdoptDifferences(ctx context.Context, serverID int64, differences []string) error {
	raw, err := json.Marshal(differences)
	if err != nil {
		return err
	}
	return s.setMeta(ctx, adoptKey(serverID), string(raw))
}

// HasPlaceholderReality reports whether adopt made the REALITY key of this server up, because the server
// does not use REALITY and so does not have the key of its workspace.
func (s *Store) HasPlaceholderReality(ctx context.Context, serverID int64) (bool, error) {
	if exists, err := s.tableExists(ctx, "workspace_meta"); err != nil || !exists {
		return false, err
	}
	value, err := s.meta(ctx, placeholderKey(serverID))
	return value != "", err
}
