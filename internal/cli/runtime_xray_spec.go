package cli

import (
	"fmt"
	"strconv"
	"strings"

	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
	"xraykeeper/internal/xraycfg"
)

// buildXraySpec assembles the xraycfg.Spec for a server from its record, users and settings.
func (a *App) buildXraySpec(srv model.Server, users []model.User) (xraycfg.Spec, error) {
	settings, err := a.settingsOf(srv)
	if err != nil {
		return xraycfg.Spec{}, err
	}
	fallbackUpload, fallbackDownload, err := settings.fallbackRateLimits()
	if err != nil {
		return xraycfg.Spec{}, err
	}
	securityProfile, err := settings.securityProfile()
	if err != nil {
		return xraycfg.Spec{}, err
	}
	var threatDNSServers []string
	if securityProfile == xraycfg.SecurityProfileMinimal {
		threatDNSServers, err = settings.threatDNSServers()
		if err != nil {
			return xraycfg.Spec{}, err
		}
	}
	spec := xraycfg.Spec{
		Role:                    srv.NormalizedRole(),
		ProxyPreset:             srv.NormalizedProxyPreset(),
		XrayVersion:             srv.XrayVersion,
		Domain:                  srv.Domain,
		RealityPrivateKey:       srv.RealityPrivateKey,
		RealityPublicKey:        srv.RealityPublicKey,
		RealityServerName:       srv.RealityServerName,
		RealityTarget:           srv.RealityTarget,
		RealityMinClientVersion: srv.RealityMinClientVersion,
		VLESSServerDecryption:   srv.VLESSServerDecryption,
		SecurityProfile:         securityProfile,
		ThreatDNSServers:        threatDNSServers,
		LimitFallbackUpload:     fallbackUpload,
		LimitFallbackDownload:   fallbackDownload,
		ShortIDs:                util.ParseCSV(srv.RealityShortIDs),
		EnabledProfiles:         srv.NormalizedEnabledProfiles(),
		APIListen:               "0.0.0.0",
		APIPort:                 10085,
		LogLevel:                a.xrayLogLevel(),
		AccessLogPath:           settings.accessLogPath(),
		Users:                   users,
	}
	serviceUsers, err := a.vpnServiceUsers(srv)
	if err != nil {
		return xraycfg.Spec{}, err
	}
	if len(serviceUsers) > 0 {
		spec.ServiceUsers = serviceUsers
	}
	if srv.IsProxy() {
		relay, _, err := a.buildProxyRelay(srv)
		if err != nil {
			return xraycfg.Spec{}, err
		}
		spec.ProxyRelay = relay
	}
	return spec, nil
}

// fallbackRateLimits parses the optional REALITY upload and download fallback rate limits.
func (s deploySettings) fallbackRateLimits() (upload, download *xraycfg.FallbackRateLimit, err error) {
	if upload, err = s.fallbackRateLimit(setLimitUpload); err != nil {
		return nil, nil, err
	}
	download, err = s.fallbackRateLimit(setLimitDownload)
	return upload, download, err
}

// fallbackRateLimit parses one limit; it is nil when none of its three values is set.
func (s deploySettings) fallbackRateLimit(prefix string) (*xraycfg.FallbackRateLimit, error) {
	var values [3]int64
	set := false
	for i, suffix := range []string{limitAfterBytes, limitBytesPerSec, limitBurstPerSec} {
		raw := strings.TrimSpace(s.get(prefix + suffix))
		if raw == "" {
			continue
		}
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return nil, fmt.Errorf("%s must be an integer >= 0", prefix+suffix)
		}
		values[i], set = v, true
	}
	if !set {
		return nil, nil
	}
	return &xraycfg.FallbackRateLimit{AfterBytes: values[0], BytesPerSec: values[1], BurstBytesPerSec: values[2]}, nil
}

// securityProfile validates the XRAYKEEPER_SECURITY_PROFILE setting.
func (s deploySettings) securityProfile() (string, error) {
	switch profile := strings.ToLower(strings.TrimSpace(s.get(setSecurityProfile))); profile {
	case xraycfg.SecurityProfileMinimal, xraycfg.SecurityProfileOff:
		return profile, nil
	default:
		return "", fmt.Errorf("%s must be %q or %q", setSecurityProfile, xraycfg.SecurityProfileMinimal, xraycfg.SecurityProfileOff)
	}
}

// threatDNSServers parses the DNS servers of the minimal security profile.
func (s deploySettings) threatDNSServers() ([]string, error) {
	servers := util.ParseCSV(s.get(setThreatDNS))
	if len(servers) == 0 {
		return nil, fmt.Errorf("%s must contain at least one DNS server", setThreatDNS)
	}
	for _, server := range servers {
		if strings.Contains(server, "://") {
			return nil, fmt.Errorf("%s entry %q must not contain URI scheme", setThreatDNS, server)
		}
	}
	return servers, nil
}
