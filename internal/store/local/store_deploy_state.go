package local

import (
	"context"
	"database/sql"
	"errors"

	"ovpn/internal/model"
)

// DeploySettingsHash fingerprints the server settings that the next deploy applies.
func (s *Store) DeploySettingsHash(ctx context.Context, srv model.Server) (string, error) {
	var backends []model.ProxyBackend
	if srv.IsProxy() {
		var err error
		if backends, err = s.ListProxyBackends(ctx, srv.ID); err != nil {
			return "", err
		}
	}
	delivery, err := s.optionalFlag(ctx, "delivery_hosts", `SELECT COUNT(*) FROM delivery_hosts WHERE server_id=?`, srv.ID)
	if err != nil {
		return "", err
	}
	subscription, err := s.optionalFlag(ctx, "subscription_nodes", `SELECT COUNT(*) FROM subscription_nodes WHERE server_id=?`, srv.ID)
	if err != nil {
		return "", err
	}
	return srv.DeploySettingsHash(backends, delivery, subscription), nil
}

// RecordDeploySettings saves the fingerprint of the settings a successful deploy applied.
func (s *Store) RecordDeploySettings(ctx context.Context, serverID int64, hash string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE servers SET deployed_settings=? WHERE id=?`, hash, serverID)
	return err
}

// ServerDeployState reports domain, subscription and deploy state without
// returning addresses or credentials. It works on a read-only workspace that an
// older version created: missing tables or columns read as off or unknown.
func (s *Store) ServerDeployState(ctx context.Context, serverID int64) (model.ServerDeployState, error) {
	state := model.ServerDeployState{Subscription: model.SubscriptionOff, Deploy: model.DeployNever}
	recorded, err := s.hasColumn(ctx, "servers", "deployed_settings")
	if err != nil {
		return state, err
	}
	column := "''"
	if recorded {
		column = "deployed_settings"
	}
	var srv model.Server
	var lastDeploy, deployed string
	err = s.db.QueryRowContext(ctx, `SELECT id,role,host,domain,xray_version,reality_target,reality_server_name,
		reality_min_client_version,primary_profile,enabled_profiles,proxy_preset,COALESCE(last_deploy_at,''),`+column+`
		FROM servers WHERE id=?`, serverID).Scan(&srv.ID, &srv.Role, &srv.Host, &srv.Domain, &srv.XrayVersion,
		&srv.RealityTarget, &srv.RealityServerName, &srv.RealityMinClientVersion, &srv.PrimaryProfile,
		&srv.EnabledProfiles, &srv.ProxyPreset, &lastDeploy, &deployed)
	if err != nil {
		return state, err
	}
	state.HasDomain = srv.HasDomainName()
	if state.Delivery, err = s.optionalFlag(ctx, "delivery_hosts", `SELECT COUNT(*) FROM delivery_hosts WHERE server_id=?`, serverID); err != nil {
		return state, err
	}
	if optedIn, err := s.optionalFlag(ctx, "subscription_nodes", `SELECT COUNT(*) FROM subscription_nodes WHERE server_id=?`, serverID); err != nil {
		return state, err
	} else if optedIn {
		state.Subscription = model.SubscriptionPending
		published, err := s.optionalFlag(ctx, "subscription_nodes", `SELECT COUNT(*) FROM subscription_nodes WHERE server_id=? AND applied_config IS NOT NULL`, serverID)
		if err != nil {
			return state, err
		}
		if published {
			state.Subscription = model.SubscriptionPublished
		}
	}
	state.LastDeployAt = lastDeploy
	switch {
	case lastDeploy == "":
		state.Deploy = model.DeployNever
	case deployed == "":
		state.Deploy = model.DeployUnknown
	default:
		current, err := s.DeploySettingsHash(ctx, srv)
		if err != nil {
			return state, err
		}
		state.Deploy = model.DeployCurrent
		if current != deployed {
			state.Deploy = model.DeployPending
		}
	}
	return state, nil
}

// optionalFlag counts rows in a table that an older workspace may not have yet.
func (s *Store) optionalFlag(ctx context.Context, table, query string, args ...any) (bool, error) {
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&exists); err != nil {
		return false, err
	}
	if exists == 0 {
		return false, nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return n > 0, nil
}

func (s *Store) hasColumn(ctx context.Context, table, column string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, table, column).Scan(&n)
	return n > 0, err
}
