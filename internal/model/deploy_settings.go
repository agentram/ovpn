package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"sort"
	"strings"
)

// deploySettings lists the server settings that take effect only after a
// deploy. User changes are applied at runtime and are not part of it.
type deploySettings struct {
	Role                    string          `json:"role"`
	Host                    string          `json:"host"`
	Domain                  string          `json:"domain"`
	XrayVersion             string          `json:"xray_version"`
	RealityTarget           string          `json:"reality_target"`
	RealityServerName       string          `json:"reality_server_name"`
	RealityMinClientVersion string          `json:"reality_min_client_version"`
	PrimaryProfile          string          `json:"primary_profile"`
	Profiles                []string        `json:"profiles"`
	ProxyPreset             string          `json:"proxy_preset"`
	Backends                []deployBackend `json:"backends"`
	Delivery                bool            `json:"delivery"`
	Subscription            bool            `json:"subscription"`
}

type deployBackend struct {
	ServerID int64 `json:"server_id"`
	Enabled  bool  `json:"enabled"`
	Priority int   `json:"priority"`
}

// DeploySettingsHash fingerprints the settings that a deploy applies, so a
// later change can be reported as waiting for a deploy.
func (s Server) DeploySettingsHash(backends []ProxyBackend, delivery, subscription bool) string {
	settings := deploySettings{
		Role:                    s.NormalizedRole(),
		Host:                    strings.TrimSpace(s.Host),
		Domain:                  strings.TrimSpace(s.Domain),
		XrayVersion:             strings.TrimSpace(s.XrayVersion),
		RealityTarget:           strings.TrimSpace(s.RealityTarget),
		RealityServerName:       strings.TrimSpace(s.RealityServerName),
		RealityMinClientVersion: strings.TrimSpace(s.RealityMinClientVersion),
		PrimaryProfile:          s.NormalizedPrimaryProfile(),
		Profiles:                s.NormalizedEnabledProfiles(),
		ProxyPreset:             strings.TrimSpace(s.ProxyPreset),
		Backends:                []deployBackend{},
		Delivery:                delivery,
		Subscription:            subscription,
	}
	for _, backend := range backends {
		settings.Backends = append(settings.Backends, deployBackend{ServerID: backend.BackendServerID, Enabled: backend.Enabled, Priority: backend.Priority})
	}
	sort.Slice(settings.Backends, func(i, j int) bool { return settings.Backends[i].ServerID < settings.Backends[j].ServerID })
	raw, _ := json.Marshal(settings)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// HasDomainName reports whether the server has a domain name rather than an
// empty value or an IP address.
func (s Server) HasDomainName() bool {
	domain := strings.TrimSpace(s.Domain)
	return domain != "" && net.ParseIP(domain) == nil
}

// Subscription states of a server in managed subscriptions.
const (
	SubscriptionOff       = "off"
	SubscriptionPending   = "pending"
	SubscriptionPublished = "published"
)

// Deploy states of a server's saved settings.
const (
	DeployNever   = "never"
	DeployUnknown = "unknown"
	DeployCurrent = "current"
	DeployPending = "pending"
)

// ServerDeployState is the deploy and delivery state reported to Desk.
type ServerDeployState struct {
	HasDomain    bool
	Delivery     bool
	Subscription string
	Deploy       string
	LastDeployAt string
}
