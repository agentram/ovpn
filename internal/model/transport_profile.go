package model

import (
	"sort"
	"strings"
)

const (
	// VLESSEncryptionClientPrefix identifies the ML-KEM native 0-RTT value
	// supplied to VLESS Encryption clients.
	VLESSEncryptionClientPrefix = "mlkem768x25519plus.native.0rtt."
	// VLESSEncryptionServerPrefix identifies the ML-KEM native ticket value
	// retained by the server as VLESS inbound decryption configuration.
	VLESSEncryptionServerPrefix = "mlkem768x25519plus.native.600s."
)

// IsValidVLESSEncryptionClientValue reports whether value has the supported
// ML-KEM native client form and contains non-whitespace key material.
func IsValidVLESSEncryptionClientValue(value string) bool {
	return isValidVLESSEncryptionValue(value, VLESSEncryptionClientPrefix)
}

// IsValidVLESSEncryptionServerValue reports whether value has the supported
// ML-KEM native server form and contains non-whitespace key material.
func IsValidVLESSEncryptionServerValue(value string) bool {
	return isValidVLESSEncryptionValue(value, VLESSEncryptionServerPrefix)
}

func isValidVLESSEncryptionValue(value, prefix string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, prefix) &&
		strings.TrimSpace(strings.TrimPrefix(value, prefix)) != "" &&
		!strings.ContainsAny(value, " \t\r\n")
}

const (
	TransportProfileStatusDefault      = "default"
	TransportProfileStatusFallback     = "fallback"
	TransportProfileStatusCamouflage   = "camouflage"
	TransportProfileStatusExperimental = "experimental"

	// PlainXHTTPOperatorNote is shown to operators when they enable plain XHTTP.
	PlainXHTTPOperatorNote = "note: vless-xhttp-plain adds no transport encryption: HTTPS sites stay encrypted, but the user ID and plain HTTP traffic are visible on the network path. Apps on Xray released since July 2026 refuse it; XrayKeeper Tunnel accepts it. Keep it as the last fallback."
)

// PlainXHTTPReplacement tells an operator what to use instead of plain XHTTP on this server.
func PlainXHTTPReplacement(srv Server) string {
	if srv.IsProxy() {
		return "a proxy does not support " + TransportProfileVLESSEncXHTTP + "; use " + TransportProfileTLSSelfSNIWeb + " or REALITY"
	}
	return "use the encrypted profile instead: open 13180/tcp, then run `xraykeeper server profile enable " + srv.Name + " " + TransportProfileVLESSEncXHTTP + "` and deploy"
}

// transportProfiles keeps the persistence and server rendering order. Changing
// it changes rendered Xray configs; use clientProfileOrder for client lists.
var transportProfiles = []TransportProfile{
	{
		Name:        TransportProfileRealityTCPVision,
		Label:       "REALITY",
		Kind:        "reality",
		Status:      TransportProfileStatusDefault,
		Port:        443,
		InboundTag:  "vless-reality",
		Description: "Default VLESS over TCP with REALITY and xtls-rprx-vision flow; kept for compatibility and as the baseline REALITY profile.",
	},
	{
		Name:        TransportProfilePlainXHTTP,
		Label:       "Plain XHTTP",
		Kind:        "plain-xhttp",
		Status:      TransportProfileStatusFallback,
		Port:        13179,
		InboundTag:  "vless-xhttp-plain",
		Description: "VLESS over XHTTP without transport encryption on a high port; last operator-controlled fallback.",
	},
	{
		Name:        TransportProfileTLSSelfSNIWeb,
		Label:       "TLS",
		Kind:        "tls-selfsni-web",
		Status:      TransportProfileStatusCamouflage,
		Port:        443,
		InboundTag:  "vless-tcp-tls-selfsni-web",
		Description: "VLESS over TCP/TLS with xtls-rprx-vision and HTTPS fallback to a normal internal web service.",
	},
	{
		Name:        TransportProfileVLESSEncXHTTP,
		Label:       "Encrypted XHTTP",
		Kind:        "vless-encryption-xhttp",
		Status:      TransportProfileStatusFallback,
		Port:        13180,
		InboundTag:  "vless-xhttp-vlessenc",
		Description: "VLESS Encryption over XHTTP with ML-KEM-768/X25519 and ticket-based 0-RTT; encrypted fallback for degraded REALITY and TLS paths.",
	},
}

// clientProfileOrder is the order in which clients receive profiles: the main
// profile first, encrypted XHTTP next and plain XHTTP as the last fallback.
var clientProfileOrder = []string{
	TransportProfileRealityTCPVision,
	TransportProfileTLSSelfSNIWeb,
	TransportProfileVLESSEncXHTTP,
	TransportProfilePlainXHTTP,
}

// ClientOrderedProfiles returns profiles in the order clients should see them.
// Unknown names keep their relative order after the known ones.
func ClientOrderedProfiles(in []string) []string {
	rank := make(map[string]int, len(clientProfileOrder))
	for i, name := range clientProfileOrder {
		rank[name] = i
	}
	out := append([]string(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		ri, iok := rank[out[i]]
		rj, jok := rank[out[j]]
		if !iok || !jok {
			return iok && !jok
		}
		return ri < rj
	})
	return out
}

// SupportedTransportProfiles returns all known profiles in stable display order.
func SupportedTransportProfiles() []TransportProfile {
	out := make([]TransportProfile, len(transportProfiles))
	copy(out, transportProfiles)
	return out
}

// SupportedTransportProfilesText returns supported profile names for help text and errors.
func SupportedTransportProfilesText() string {
	names := make([]string, 0, len(transportProfiles))
	for _, profile := range transportProfiles {
		names = append(names, profile.Name)
	}
	return strings.Join(names, ", ")
}

// LookupTransportProfile returns profile metadata and whether it exists.
func LookupTransportProfile(name string) (TransportProfile, bool) {
	name = NormalizeTransportProfile(name)
	for _, p := range transportProfiles {
		if p.Name == name {
			return p, true
		}
	}
	return TransportProfile{}, false
}

// NormalizeTransportProfile canonicalizes a profile name.
func NormalizeTransportProfile(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "", "default", "tcp", "reality", "vision", "vless-reality", TransportProfileRealityTCPVision:
		return TransportProfileRealityTCPVision
	case "plain-xhttp", "xhttp-plain", "emergency-xhttp", TransportProfilePlainXHTTP:
		return TransportProfilePlainXHTTP
	case "tls", "selfsni", "self-sni", "tls-selfsni", "tls-selfsni-web", "vless-tls", TransportProfileTLSSelfSNIWeb:
		return TransportProfileTLSSelfSNIWeb
	case "vlessenc", "vless-enc", "xhttp-vlessenc", "vlessenc-xhttp", TransportProfileVLESSEncXHTTP:
		return TransportProfileVLESSEncXHTTP
	default:
		return ""
	}
}

// NormalizeEnabledProfiles returns unique enabled profile names in display order.
// Unknown historical profile names are ignored so old local state remains
// loadable without rendering removed profiles again.
func NormalizeEnabledProfiles(primary string, raw string) []string {
	seen := map[string]bool{}
	var candidates []string
	if strings.TrimSpace(raw) != "" {
		candidates = append(candidates, strings.Split(raw, ",")...)
	}
	candidates = append([]string{primary}, candidates...)
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		name := NormalizeTransportProfile(candidate)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		out = append(out, TransportProfileRealityTCPVision)
	}
	return sortProfilesByKnownOrder(out)
}

// EnabledProfilesCSV returns a normalized comma-separated profile list.
func EnabledProfilesCSV(primary string, raw string) string {
	return strings.Join(NormalizeEnabledProfiles(primary, raw), ",")
}

// NormalizedPrimaryProfile returns the server's primary transport profile.
func (s Server) NormalizedPrimaryProfile() string {
	primary := NormalizeTransportProfile(s.PrimaryProfile)
	if primary == "" {
		return TransportProfileRealityTCPVision
	}
	return primary
}

// NormalizedEnabledProfiles returns the server's enabled transport profiles.
func (s Server) NormalizedEnabledProfiles() []string {
	return NormalizeEnabledProfiles(s.NormalizedPrimaryProfile(), s.EnabledProfiles)
}

// EnabledProfilesCSV returns normalized enabled profiles for persistence.
func (s Server) EnabledProfilesCSV() string {
	return EnabledProfilesCSV(s.NormalizedPrimaryProfile(), s.EnabledProfiles)
}

// IsTransportProfileEnabled reports whether the profile is enabled on the server.
func (s Server) IsTransportProfileEnabled(profile string) bool {
	name := NormalizeTransportProfile(profile)
	if name == "" {
		return false
	}
	for _, enabled := range s.NormalizedEnabledProfiles() {
		if enabled == name {
			return true
		}
	}
	return false
}

func sortProfilesByKnownOrder(in []string) []string {
	seen := map[string]bool{}
	for _, item := range in {
		seen[item] = true
	}
	out := make([]string, 0, len(in))
	for _, known := range transportProfiles {
		if seen[known.Name] {
			out = append(out, known.Name)
			delete(seen, known.Name)
		}
	}
	for _, item := range in {
		if seen[item] {
			out = append(out, item)
			delete(seen, item)
		}
	}
	return out
}
