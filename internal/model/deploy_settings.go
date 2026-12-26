package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"sort"
	"strings"
)

// DeploySettingsVersion prefixes stored fingerprints. A fingerprint from
// another version reads as unknown instead of pending.
const DeploySettingsVersion = "v1"

// DeployBackend is a backend of an HA entry server, with the fields of the
// backend that the entry server's configuration uses.
type DeployBackend struct {
	ServerID       int64  `json:"server_id"`
	Enabled        bool   `json:"enabled"`
	Priority       int    `json:"priority"`
	Host           string `json:"host"`
	Domain         string `json:"domain"`
	ServerName     string `json:"server_name"`
	PublicKey      string `json:"public_key"`
	ShortIDs       string `json:"short_ids"`
	ServiceUUID    string `json:"service_uuid"`
	PrimaryProfile string `json:"primary_profile"`
	Profiles       string `json:"profiles"`
}

// DeployRelations are the settings outside the server row that its deploy uses.
type DeployRelations struct {
	// Backends of an HA entry server.
	Backends []DeployBackend
	// EntryServers are the IDs of HA entry servers with an enabled link to this
	// backend or whose last deploy still routes to it.
	EntryServers []int64
	// Delivery reports that the server serves managed subscriptions.
	Delivery bool
}

// deploySettings lists the server settings that take effect only after a
// deploy. User changes and subscription publication are applied without one.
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
	ProxyServiceUUID        string          `json:"proxy_service_uuid"`
	Backends                []DeployBackend `json:"backends"`
	EntryServers            []int64         `json:"entry_servers"`
	Delivery                bool            `json:"delivery"`
}

// DeploySettingsHash fingerprints the settings that a deploy applies, so a
// later change can be reported as waiting for a deploy. The hash stays in the
// local workspace; Desk receives only the resulting state.
func (s Server) DeploySettingsHash(relations DeployRelations) string {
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
		ProxyPreset:             s.NormalizedProxyPreset(),
		ProxyServiceUUID:        strings.TrimSpace(s.ProxyServiceUUID),
		Backends:                append([]DeployBackend{}, relations.Backends...),
		EntryServers:            append([]int64{}, relations.EntryServers...),
		Delivery:                relations.Delivery,
	}
	sort.Slice(settings.Backends, func(i, j int) bool { return settings.Backends[i].ServerID < settings.Backends[j].ServerID })
	sort.Slice(settings.EntryServers, func(i, j int) bool { return settings.EntryServers[i] < settings.EntryServers[j] })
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
	Deployed     DeployedProfiles
}
