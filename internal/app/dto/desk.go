package dto

import (
	"time"
	"xraykeeper/internal/haproxy/api"
)

// Live fields are nullable so an unavailable agent never becomes a zero reading.
type UserLive struct {
	AccessAt       string `json:"accessAt,omitempty"`
	NextCheckAt    string `json:"nextCheckAt,omitempty"`
	RoutesTotal    int    `json:"routesTotal"`
	RoutesPassed   int    `json:"routesPassed"`
	RoutesFailed   int    `json:"routesFailed"`
	ServerID       string `json:"serverId"`
	Username       string `json:"username"`
	BlockedByQuota *bool  `json:"blockedByQuota"`
	Connected      *bool  `json:"connected"`
	PresenceAt     string `json:"presenceAt,omitempty"`
	PresenceCode   string `json:"presenceCode,omitempty"`
	TrafficAt      string `json:"trafficAt,omitempty"`
	UsedBytes      *int64 `json:"usedBytes"`
	QuotaBytes     *int64 `json:"quotaBytes"`
	RemainingBytes *int64 `json:"remainingBytes"`
	QuotaEnabled   *bool  `json:"quotaEnabled"`
	RuntimeApplied *bool  `json:"runtimeApplied"`
}
type ServerLive struct {
	HA           *api.Status `json:"ha,omitempty"`
	ServerID     string      `json:"serverId"`
	State        string      `json:"state"`
	Code         string      `json:"code,omitempty"`
	CheckedAt    string      `json:"checkedAt,omitempty"`
	AgentVersion string      `json:"agentVersion,omitempty"`
	Users        []UserLive  `json:"users"`
	// ProfileUsage is today's usage per transport profile; aggregates only.
	ProfileUsage *ProfileUsageLive `json:"profileUsage,omitempty"`
}

// ProfileUsageLive is a server's usage per transport profile for one UTC day. Code is
// AGENT_UPDATE_REQUIRED when the agent does not report it yet.
type ProfileUsageLive struct {
	Date                 string         `json:"date,omitempty"`
	ConnectionsAvailable bool           `json:"connectionsAvailable"`
	Code                 string         `json:"code,omitempty"`
	Profiles             []ProfileUsage `json:"profiles"`
}

// ProfileUsage holds no client addresses, destinations or user identifiers. Connection
// counts and active users are null when connection diagnostics are off.
type ProfileUsage struct {
	Profile             string `json:"profile,omitempty"`
	InboundTag          string `json:"inboundTag"`
	UplinkBytes         int64  `json:"uplinkBytes"`
	DownlinkBytes       int64  `json:"downlinkBytes"`
	TotalUplinkBytes    int64  `json:"totalUplinkBytes"`
	TotalDownlinkBytes  int64  `json:"totalDownlinkBytes"`
	AcceptedConnections *int64 `json:"acceptedConnections"`
	BlockedConnections  *int64 `json:"blockedConnections"`
	ActiveUsers         *int64 `json:"activeUsers"`
}
type RouteLive struct {
	Target ObservationTarget `json:"target"`
	State  string            `json:"state"`
	Sample *Observation      `json:"sample,omitempty"`
	NextAt time.Time         `json:"nextAt"`
}
type DeskSnapshot struct {
	Enabled     bool         `json:"enabled"`
	Running     bool         `json:"running"`
	Servers     []ServerLive `json:"servers"`
	Routes      []RouteLive  `json:"routes"`
	Checked     int          `json:"checked"`
	Total       int          `json:"total"`
	Active      int          `json:"active"`
	LastRefresh string       `json:"lastRefresh,omitempty"`
}

type DeskConfiguration struct {
	Enabled          bool `json:"enabled"`
	TrafficConfirmed bool `json:"trafficConfirmed"`
}
type RouteQuery struct {
	ServerID string `json:"serverId"`
	Username string `json:"username"`
	Cursor   string `json:"cursor"`
	Limit    int    `json:"limit"`
}
type RoutePage struct {
	Items      []RouteLive `json:"items"`
	NextCursor string      `json:"nextCursor,omitempty"`
}
