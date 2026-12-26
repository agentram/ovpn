package model

import (
	"errors"
	"net/mail"
	"strings"
)

// NormalizeServerRole canonicalizes a server role to "vpn" or "proxy", returning "" when invalid.
func NormalizeServerRole(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ServerRoleVPN:
		return ServerRoleVPN
	case ServerRoleProxy:
		return ServerRoleProxy
	default:
		return ""
	}
}

// Validate reports the combined set of problems with a server record, or nil when it is well-formed.
func (s Server) Validate() error {
	var errs []string

	role := NormalizeServerRole(s.Role)
	if role == "" {
		errs = append(errs, "role must be \"vpn\" or \"proxy\"")
	}

	if strings.TrimSpace(s.Name) == "" {
		errs = append(errs, "name is required")
	}
	if strings.TrimSpace(s.Host) == "" {
		errs = append(errs, "host is required")
	}
	if strings.TrimSpace(s.Domain) == "" {
		errs = append(errs, "domain is required")
	}
	if strings.TrimSpace(s.SSHUser) == "" {
		errs = append(errs, "ssh_user is required")
	}
	if s.SSHPort < 1 || s.SSHPort > 65535 {
		errs = append(errs, "ssh_port must be between 1 and 65535")
	}
	if strings.TrimSpace(s.XrayVersion) == "" {
		errs = append(errs, "xray_version is required")
	}
	if strings.TrimSpace(s.RealityPrivateKey) == "" {
		errs = append(errs, "reality_private_key is required")
	}
	if strings.TrimSpace(s.RealityPublicKey) == "" {
		errs = append(errs, "reality_public_key is required")
	}
	if strings.TrimSpace(s.RealityShortIDs) == "" {
		errs = append(errs, "reality_short_ids is required")
	}
	if strings.TrimSpace(s.RealityServerName) == "" {
		errs = append(errs, "reality_server_name is required")
	} else if strings.Contains(s.RealityServerName, "*") {
		// REALITY does not support wildcard serverNames and strict values reduce probing surface.
		errs = append(errs, "reality_server_name must not contain wildcard '*'")
	}
	if strings.TrimSpace(s.RealityTarget) == "" {
		errs = append(errs, "reality_target is required")
	}
	if err := ValidateRealityMinClientVersion(s.RealityMinClientVersion); err != nil {
		errs = append(errs, err.Error())
	}
	if err := ValidateCountry(s.Country); err != nil {
		errs = append(errs, err.Error())
	}
	hasVLESSClientEncryption := strings.TrimSpace(s.VLESSClientEncryption) != ""
	hasVLESSServerDecryption := strings.TrimSpace(s.VLESSServerDecryption) != ""
	if hasVLESSClientEncryption != hasVLESSServerDecryption {
		errs = append(errs, "vless encryption client and server values must be configured together")
	}
	primary := NormalizeTransportProfile(s.PrimaryProfile)
	if primary == "" {
		errs = append(errs, "primary_profile must be a supported transport profile")
	}
	enabled := NormalizeEnabledProfiles(primary, s.EnabledProfiles)
	if len(enabled) == 0 {
		errs = append(errs, "enabled_profiles must contain at least one supported transport profile")
	}
	if strings.TrimSpace(s.EnabledProfiles) != "" {
		for _, raw := range strings.Split(s.EnabledProfiles, ",") {
			raw = strings.TrimSpace(raw)
			if raw != "" && NormalizeTransportProfile(raw) == "" {
				errs = append(errs, "enabled_profiles contains unsupported transport profile "+raw)
			}
		}
	}
	if primary != "" {
		found := false
		for _, p := range enabled {
			if p == primary {
				found = true
				break
			}
		}
		if !found {
			errs = append(errs, "enabled_profiles must include primary_profile")
		}
	}
	if s.IsTransportProfileEnabled(TransportProfileVLESSEncXHTTP) {
		if role != ServerRoleVPN {
			errs = append(errs, TransportProfileVLESSEncXHTTP+" is only supported for vpn role")
		}
		if !hasVLESSClientEncryption || !hasVLESSServerDecryption {
			errs = append(errs, TransportProfileVLESSEncXHTTP+" requires generated VLESS encryption values")
		}
	}
	if s.IsTransportProfileEnabled(TransportProfileXHTTPTLS) && !s.IsTransportProfileEnabled(TransportProfileTLSSelfSNIWeb) {
		errs = append(errs, TransportProfileXHTTPTLS+" works only next to "+TransportProfileTLSSelfSNIWeb)
	}
	if s.IsTransportProfileEnabled(TransportProfileHysteria2) {
		if role != ServerRoleVPN {
			errs = append(errs, TransportProfileHysteria2+" is only supported for vpn role")
		}
		if err := CheckHysteria2Xray(s.XrayVersion, s.Name); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if role == ServerRoleProxy {
		if NormalizeProxyPreset(s.ProxyPreset) == "" {
			errs = append(errs, "proxy_preset must be one of: "+SupportedProxyPresetsText())
		}
	} else if strings.TrimSpace(s.ProxyPreset) != "" {
		errs = append(errs, "proxy_preset is only supported for proxy role")
	}
	if len(errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(errs, "; "))
}

// Validate reports the combined set of problems with a user record, or nil when it is well-formed.
func (u User) Validate() error {
	var errs []string

	if u.ServerID <= 0 {
		errs = append(errs, "server_id is required")
	}
	if strings.TrimSpace(u.Username) == "" {
		errs = append(errs, "username is required")
	}
	if strings.TrimSpace(u.UUID) == "" {
		errs = append(errs, "uuid is required")
	}
	if strings.TrimSpace(u.Email) == "" {
		errs = append(errs, "email is required")
	} else if _, err := mail.ParseAddress(u.Email); err != nil {
		errs = append(errs, "email is invalid")
	}
	if u.TrafficLimitByte != nil && *u.TrafficLimitByte < 0 {
		errs = append(errs, "traffic_limit_byte must be >= 0")
	}

	if len(errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(errs, "; "))
}
