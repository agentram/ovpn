package cli

import (
	"errors"
	"strings"

	"xraykeeper/internal/model"
)

// deployedServer returns the server with the profiles that it runs. After `profile enable`, `disable` or
// `switch` they differ from the saved ones until the next deploy. When the record of the
// last deploy does not name them, the server itself is asked.
func (a *App) deployedServer(srv model.Server) (model.Server, error) {
	if srv.LastDeployAt == nil || a.offlineSSH {
		return srv, nil
	}
	state, err := a.store.ServerDeployState(a.ctx, srv.ID)
	if err != nil || state.Deploy == model.DeployCurrent {
		return srv, err
	}
	if state.Deployed.Known {
		srv.PrimaryProfile, srv.EnabledProfiles = state.Deployed.Primary, strings.Join(state.Deployed.Enabled, ",")
		return srv, nil
	}
	config, err := a.readServerConfig(srv)
	if err != nil {
		return srv, err
	}
	profiles := config.profiles()
	if len(profiles) == 0 {
		return srv, errors.New("the Xray configuration of the server has no known profile")
	}
	return withProfiles(srv, profiles), nil
}

// withProfiles returns the server with other profiles, or as it is without any.
func withProfiles(srv model.Server, profiles []string) model.Server {
	if len(profiles) > 0 {
		srv.PrimaryProfile, srv.EnabledProfiles = profiles[0], strings.Join(profiles, ",")
	}
	return srv
}

func allProfiles() []string {
	var names []string
	for _, profile := range model.SupportedTransportProfiles() {
		names = append(names, profile.Name)
	}
	return names
}
