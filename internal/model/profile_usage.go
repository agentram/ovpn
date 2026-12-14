package model

// ProfileUsage is the usage of one transport profile on one server. It holds
// aggregates only: no client addresses, destinations or user identifiers.
type ProfileUsage struct {
	// Profile is the transport profile name; empty when the inbound tag is not a known profile.
	Profile    string `json:"profile,omitempty"`
	InboundTag string `json:"inbound_tag"`
	// Daily bytes of the report date and totals since the counters were enabled.
	UplinkBytes        int64 `json:"uplink_bytes"`
	DownlinkBytes      int64 `json:"downlink_bytes"`
	TotalUplinkBytes   int64 `json:"total_uplink_bytes"`
	TotalDownlinkBytes int64 `json:"total_downlink_bytes"`
	// Connection counts and distinct active users come from the access log. They are
	// null when connection diagnostics are off.
	AcceptedConnections *int64 `json:"accepted_connections"`
	BlockedConnections  *int64 `json:"blocked_connections"`
	ActiveUsers         *int64 `json:"active_users"`
}

// ProfileUsageReport is the per-profile usage of a server for one UTC day.
type ProfileUsageReport struct {
	Date string `json:"date"`
	// ConnectionsAvailable is false when connection diagnostics are off on the server.
	ConnectionsAvailable bool           `json:"connections_available"`
	Profiles             []ProfileUsage `json:"profiles"`
}

// TransportProfileByInboundTag returns the profile that renders the inbound tag.
func TransportProfileByInboundTag(tag string) (TransportProfile, bool) {
	for _, p := range transportProfiles {
		if p.InboundTag == tag {
			return p, true
		}
	}
	return TransportProfile{}, false
}
