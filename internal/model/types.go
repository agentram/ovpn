package model

import (
	"strings"
	"time"
)

const (
	ServerRoleVPN   = "vpn"
	ServerRoleProxy = "proxy"
)

const (
	TransportProfileRealityTCPVision = "vless-reality-tcp-vision"
	TransportProfilePlainXHTTP       = "vless-xhttp-plain"
	TransportProfileTLSSelfSNIWeb    = "vless-tcp-tls-selfsni-web"
	TransportProfileVLESSEncXHTTP    = "vless-xhttp-vlessenc"
	TransportProfileXHTTPReality     = "vless-xhttp-reality"
	TransportProfileXHTTPTLS         = "vless-xhttp-tls"
	TransportProfileHysteria2        = "hysteria2"
)

type SSHConfig struct {
	User            string `json:"user"`
	Port            int    `json:"port"`
	IdentityFile    string `json:"identity_file"`
	KnownHostsFile  string `json:"known_hosts_file"`
	StrictHostKey   bool   `json:"strict_host_key"`
	ConnectTimeoutS int    `json:"connect_timeout_s"`
}

type Server struct {
	ID                      int64      `json:"id"`
	Name                    string     `json:"name"`
	Role                    string     `json:"role"`
	Host                    string     `json:"host"`
	Domain                  string     `json:"domain"`
	Country                 string     `json:"country,omitempty"`
	CountryManual           bool       `json:"country_manual,omitempty"` // the operator chose Country, also when empty
	SSHUser                 string     `json:"ssh_user"`
	SSHPort                 int        `json:"ssh_port"`
	SSHIdentityFile         string     `json:"ssh_identity_file"`
	SSHKnownHostsFile       string     `json:"ssh_known_hosts_file"`
	SSHStrictHostKey        bool       `json:"ssh_strict_host_key"`
	XrayVersion             string     `json:"xray_version"`
	RealityPrivateKey       string     `json:"reality_private_key"`
	RealityPublicKey        string     `json:"reality_public_key"`
	RealityShortIDs         string     `json:"reality_short_ids"`
	RealityServerName       string     `json:"reality_server_name"`
	RealityTarget           string     `json:"reality_target"`
	RealityMinClientVersion string     `json:"reality_min_client_version"`
	VLESSClientEncryption   string     `json:"vless_client_encryption"`
	VLESSServerDecryption   string     `json:"vless_server_decryption"`
	PrimaryProfile          string     `json:"primary_profile"`
	EnabledProfiles         string     `json:"enabled_profiles"`
	ProxyPreset             string     `json:"proxy_preset"`
	ProxyServiceUUID        string     `json:"proxy_service_uuid"`
	Enabled                 bool       `json:"enabled"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
	LastDeployAt            *time.Time `json:"last_deploy_at,omitempty"`
}

type ProxyBackend struct {
	ID              int64     `json:"id"`
	ProxyServerID   int64     `json:"proxy_server_id"`
	BackendServerID int64     `json:"backend_server_id"`
	Enabled         bool      `json:"enabled"`
	Priority        int       `json:"priority"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	BackendServer   *Server   `json:"backend_server,omitempty"`
}

// NormalizedRole returns the normalized server role.
func (s Server) NormalizedRole() string {
	return NormalizeServerRole(s.Role)
}

// IsProxy reports whether server role is proxy.
func (s Server) IsProxy() bool {
	return s.NormalizedRole() == ServerRoleProxy
}

// IsVPN reports whether server role is vpn.
func (s Server) IsVPN() bool {
	return s.NormalizedRole() == ServerRoleVPN
}

type User struct {
	ID               int64      `json:"id"`
	ServerID         int64      `json:"server_id"`
	Username         string     `json:"username"`
	UUID             string     `json:"uuid"`
	Email            string     `json:"email"`
	Enabled          bool       `json:"enabled"`
	ExpiryDate       *time.Time `json:"expiry_date,omitempty"`
	TrafficLimitByte *int64     `json:"traffic_limit_byte,omitempty"`
	QuotaEnabled     bool       `json:"quota_enabled"`
	QuotaBlocked     bool       `json:"quota_blocked"`
	QuotaBlockedAt   *time.Time `json:"quota_blocked_at,omitempty"`
	Notes            string     `json:"notes"`
	TagsCSV          string     `json:"tags_csv"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

type DeployRevision struct {
	ID          int64     `json:"id"`
	ServerID    int64     `json:"server_id"`
	Revision    string    `json:"revision"`
	ConfigHash  string    `json:"config_hash"`
	AppliedBy   string    `json:"applied_by"`
	AppliedAt   time.Time `json:"applied_at"`
	Status      string    `json:"status"`
	Description string    `json:"description"`
}

// Field returns a value of the description, which is a list of name=value.
func (r DeployRevision) Field(name string) string {
	for _, field := range strings.Fields(r.Description) {
		if value, ok := strings.CutPrefix(field, name+"="); ok {
			return value
		}
	}
	return ""
}

type BackupRecord struct {
	ID         int64     `json:"id"`
	ServerID   int64     `json:"server_id"`
	Type       string    `json:"type"`
	Path       string    `json:"path"`
	SHA256     string    `json:"sha256"`
	CreatedAt  time.Time `json:"created_at"`
	CreatedBy  string    `json:"created_by"`
	RemotePath string    `json:"remote_path"`
}

type UserTraffic struct {
	ServerID      int64     `json:"server_id"`
	Email         string    `json:"email"`
	WindowStart   time.Time `json:"window_start"`
	WindowType    string    `json:"window_type"`
	UplinkBytes   int64     `json:"uplink_bytes"`
	DownlinkBytes int64     `json:"downlink_bytes"`
}

type TrafficWindow struct {
	Window        string `json:"window"`
	Start         string `json:"start"`
	End           string `json:"end"`
	UplinkBytes   int64  `json:"uplink_bytes"`
	DownlinkBytes int64  `json:"downlink_bytes"`
	TotalBytes    int64  `json:"total_bytes"`
}

type ConnectionEvent struct {
	Timestamp          time.Time `json:"timestamp"`
	Result             string    `json:"result"`
	Email              string    `json:"email"`
	SourceNetwork      string    `json:"source_network,omitempty"`
	Destination        string    `json:"destination,omitempty"`
	DestinationPort    int       `json:"destination_port,omitempty"`
	DestinationFamily  string    `json:"destination_family"`
	RawDestinationHint string    `json:"-"`
	// InboundTag names the transport profile inbound; Blocked marks a connection that was
	// rejected or routed to the blocking outbound. Both feed per-profile aggregates only.
	InboundTag string `json:"-"`
	Blocked    bool   `json:"-"`
}

type ConnectionPortCount struct {
	Port  int   `json:"port"`
	Count int64 `json:"count"`
}

type UserConnectionDiagnostics struct {
	Email                   string                `json:"email"`
	Since                   string                `json:"since"`
	Until                   string                `json:"until"`
	LastSeenAt              *time.Time            `json:"last_seen_at,omitempty"`
	AcceptedCount           int64                 `json:"accepted_count"`
	RejectedCount           int64                 `json:"rejected_count"`
	DestinationIPv4Count    int64                 `json:"destination_ipv4_count"`
	DestinationIPv6Count    int64                 `json:"destination_ipv6_count"`
	DestinationDomainCount  int64                 `json:"destination_domain_count"`
	DestinationUnknownCount int64                 `json:"destination_unknown_count"`
	ApproxSourceNetworks    int                   `json:"approx_source_networks"`
	SourceNetworksOverflow  int64                 `json:"source_networks_overflow"`
	TopPorts                []ConnectionPortCount `json:"top_ports,omitempty"`
	DebugActive             bool                  `json:"debug_active"`
	DebugExpiresAt          *time.Time            `json:"debug_expires_at,omitempty"`
}

type UserDiagnosticsResponse struct {
	Time           string                    `json:"time"`
	Email          string                    `json:"email"`
	Username       string                    `json:"username,omitempty"`
	User           *UserAccessStatus         `json:"user,omitempty"`
	TrafficWindows []TrafficWindow           `json:"traffic_windows"`
	Connections    UserConnectionDiagnostics `json:"connections"`
	Hints          []string                  `json:"hints,omitempty"`
}

type ConnectionDebugSession struct {
	Email     string    `json:"email"`
	StartedAt time.Time `json:"started_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ConnectionDebugEvent struct {
	Timestamp         time.Time `json:"timestamp"`
	Result            string    `json:"result"`
	Email             string    `json:"email"`
	SourceNetwork     string    `json:"source_network,omitempty"`
	Destination       string    `json:"destination,omitempty"`
	DestinationPort   int       `json:"destination_port,omitempty"`
	DestinationFamily string    `json:"destination_family"`
}

type ConnectionDebugEventsResponse struct {
	Email  string                 `json:"email"`
	Since  string                 `json:"since"`
	Until  string                 `json:"until"`
	Events []ConnectionDebugEvent `json:"events"`
}

type ConnectionDebugSessionsResponse struct {
	Time     string                   `json:"time"`
	Sessions []ConnectionDebugSession `json:"sessions"`
}

type LinkOptions struct {
	Fragment string
	Label    string
}

type TransportProfile struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	Port        int    `json:"port"`
	InboundTag  string `json:"inbound_tag"`
	Description string `json:"description"`
	// Apps names the apps that can use the profile.
	Apps string `json:"apps"`
	// NeedsRelease is the first release that can open a workspace with this profile, if not all can.
	NeedsRelease string `json:"needs_release,omitempty"`
}

type QuotaUserPolicy struct {
	Email            string `json:"email"`
	UUID             string `json:"uuid"`
	InboundTag       string `json:"inbound_tag"`
	QuotaEnabled     bool   `json:"quota_enabled"`
	MonthlyQuotaByte *int64 `json:"monthly_quota_byte,omitempty"`
}

type UserPolicy struct {
	Username   string     `json:"username"`
	Email      string     `json:"email"`
	UUID       string     `json:"uuid"`
	Enabled    bool       `json:"enabled"`
	ExpiryAt   *time.Time `json:"expiry_at,omitempty"`
	InboundTag string     `json:"inbound_tag"`
}

type QuotaUserStatus struct {
	Email              string     `json:"email"`
	QuotaEnabled       bool       `json:"quota_enabled"`
	Window30DQuotaByte int64      `json:"window_30d_quota_byte"`
	Window30DUsageByte int64      `json:"window_30d_usage_byte"`
	BlockedByQuota     bool       `json:"blocked_by_quota"`
	BlockedAt          *time.Time `json:"blocked_at,omitempty"`
	InboundTag         string     `json:"inbound_tag,omitempty"`
	HasRuntimeIdentity bool       `json:"has_runtime_identity"`
}

type QuotaStatusResponse struct {
	Window30DStart    string            `json:"window_30d_start"`
	Window30DEnd      string            `json:"window_30d_end"`
	DefaultQuotaByte  int64             `json:"default_quota_byte"`
	QuotaEnabledUsers int               `json:"quota_enabled_users"`
	BlockedUsers      int               `json:"blocked_users"`
	Users             []QuotaUserStatus `json:"users"`
}

type UserAccessStatus struct {
	TrafficKnown       bool       `json:"traffic_known"`
	QuotaPolicyKnown   bool       `json:"quota_policy_known"`
	Username           string     `json:"username"`
	Email              string     `json:"email"`
	UUID               string     `json:"uuid"`
	Enabled            bool       `json:"enabled"`
	ExpiryAt           *time.Time `json:"expiry_at,omitempty"`
	ExpiryDate         string     `json:"expiry_date,omitempty"`
	Expired            bool       `json:"expired"`
	EffectiveEnabled   bool       `json:"effective_enabled"`
	DaysUntilExpiry    *float64   `json:"days_until_expiry,omitempty"`
	InboundTag         string     `json:"inbound_tag,omitempty"`
	QuotaEnabled       bool       `json:"quota_enabled"`
	Window30DQuotaByte int64      `json:"window_30d_quota_byte"`
	Window30DUsageByte int64      `json:"window_30d_usage_byte"`
	BlockedByQuota     bool       `json:"blocked_by_quota"`
	BlockedAt          *time.Time `json:"blocked_at,omitempty"`
	HasRuntimeIdentity bool       `json:"has_runtime_identity"`
}

type UserStatusResponse struct {
	Time                  string             `json:"time"`
	EffectiveEnabledUsers int                `json:"effective_enabled_users"`
	Expiring2DUsers       int                `json:"expiring_2d_users"`
	ExpiredUsers          int                `json:"expired_users"`
	Users                 []UserAccessStatus `json:"users"`
}

// UserPresence contains identifiers only within the private management channel.
type UserPresence struct {
	Supported bool     `json:"supported"`
	SampledAt string   `json:"sampled_at"`
	Online    []string `json:"online"`
}
