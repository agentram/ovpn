package dto

import "xraykeeper/internal/model"

type Summary struct {
	State          string `json:"state"`
	Servers        int    `json:"servers"`
	EnabledServers int    `json:"enabledServers"`
	Users          int    `json:"users"`
	ReadOnly       bool   `json:"readOnly"`
}

// Server contains inventory only. Runtime health requires a separate observation.
type Backend struct {
	ServerID string `json:"serverId"`
	Enabled  bool   `json:"enabled"`
	Priority int    `json:"priority"`
}

type Server struct {
	ProxyPreset string    `json:"proxyPreset,omitempty"`
	Backends    []Backend `json:"backends,omitempty"`
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Role        string    `json:"role"`
	// Country is an ISO 3166 code, or empty when the operator has not set it.
	Country        string   `json:"country,omitempty"`
	Enabled        bool     `json:"enabled"`
	PrimaryProfile string   `json:"primaryProfile"`
	Profiles       []string `json:"profiles"`
	XrayVersion    string   `json:"xrayVersion"`
	Runtime        string   `json:"runtime"`
	// HasDomain reports a domain name without returning it.
	HasDomain bool `json:"hasDomain"`
	// Delivery reports that the server serves managed subscriptions.
	Delivery bool `json:"delivery"`
	// Subscription is off, pending (opted in, not yet published by a verified deploy) or published.
	Subscription string `json:"subscription"`
	// Deploy is never, unknown (deployed before deploy state was recorded), current or pending.
	Deploy       string `json:"deploy"`
	LastDeployAt string `json:"lastDeployAt,omitempty"`
	// Deployed is what the server runs; Profiles and PrimaryProfile are what the next deploy brings.
	Deployed DeployedProfiles `json:"deployed"`
	// ProfileOptions says for every profile what stands in the way of a change.
	ProfileOptions []model.ProfileOption `json:"profileOptions"`
}

// DeployedProfiles are the profiles of the last verified deploy. Known is false and the rest is empty
// for a server that was never deployed or was adopted, after a restore, and after a deploy that failed
// without a return to the backup.
type DeployedProfiles struct {
	Known          bool              `json:"known"`
	PrimaryProfile string            `json:"primaryProfile,omitempty"`
	Profiles       []DeployedProfile `json:"profiles"`
}

type DeployedProfile struct {
	Name    string `json:"name"`
	Port    int    `json:"port"`
	Network string `json:"network"`
}

type ServerPage struct {
	Items      []Server `json:"items"`
	NextCursor string   `json:"nextCursor,omitempty"`
}

type CheckRequest struct {
	ServerID string `json:"serverId"`
	Username string `json:"username"`
	Profile  string `json:"profile,omitempty"`
}

type Check struct {
	ServerID        string   `json:"serverId"`
	Profile         string   `json:"profile"`
	Source          string   `json:"source"`
	Kind            string   `json:"kind"`
	Outcome         string   `json:"outcome"`
	StatusCode      int      `json:"statusCode,omitempty"`
	DurationMS      int64    `json:"durationMs"`
	TTFBMS          int64    `json:"ttfbMs"`
	Bytes           int64    `json:"bytes"`
	ErrorCode       string   `json:"errorCode,omitempty"`
	MeasuredAt      string   `json:"measuredAt"`
	FreshForSeconds int      `json:"freshForSeconds"`
	Unverified      []string `json:"unverified"`
}
