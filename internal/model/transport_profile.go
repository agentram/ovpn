package model

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"xraykeeper/internal/defaults"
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
		Description: "Start here. Looks like a visit to a large site and needs no domain.",
		Apps:        "almost all apps",
	},
	{
		Name:        TransportProfilePlainXHTTP,
		Label:       "Plain XHTTP",
		Kind:        "plain-xhttp",
		Status:      TransportProfileStatusFallback,
		Port:        13179,
		InboundTag:  "vless-xhttp-plain",
		Description: "The last way out. Not encrypted by itself: HTTPS sites stay protected, the user ID does not.",
		Apps:        "XrayKeeper Tunnel; apps on Xray since July 2026 refuse it",
	},
	{
		Name:        TransportProfileTLSSelfSNIWeb,
		Label:       "TLS",
		Kind:        "tls-selfsni-web",
		Status:      TransportProfileStatusCamouflage,
		Port:        443,
		InboundTag:  "vless-tcp-tls-selfsni-web",
		Description: "When REALITY is blocked. Your own domain with a real certificate, and an ordinary page for other visitors. Takes the place of REALITY.",
		Apps:        "almost all apps",
	},
	{
		Name:        TransportProfileVLESSEncXHTTP,
		Label:       "Encrypted XHTTP",
		Kind:        "vless-encryption-xhttp",
		Status:      TransportProfileStatusFallback,
		Port:        13180,
		InboundTag:  "vless-xhttp-vlessenc",
		Description: "When port 443 is blocked or slow. Encrypted XHTTP on a port of its own; needs no domain.",
		Apps:        "XrayKeeper Tunnel, apps on Xray or Mihomo; not sing-box",
	},
	{
		Name:         TransportProfileXHTTPReality,
		Label:        "XHTTP + REALITY",
		Kind:         "reality",
		Status:       TransportProfileStatusFallback,
		Port:         443,
		InboundTag:   "vless-xhttp-reality",
		Description:  "When REALITY connects but is slow or breaks. Many short requests in place of one long connection; same keys, no domain.",
		Apps:         "XrayKeeper Tunnel for Android from 0.7.0, apps on Xray or Mihomo; not sing-box",
		NeedsRelease: NewProfilesRelease,
	},
	{
		Name:         TransportProfileXHTTPTLS,
		Label:        "XHTTP + TLS",
		Kind:         "xhttp-tls",
		Status:       TransportProfileStatusFallback,
		Port:         443,
		InboundTag:   "vless-xhttp-tls",
		Description:  "Next to the TLS profile, on the same port and domain. Many short requests to a secret path; can go through a CDN when the server cannot be reached.",
		Apps:         "XrayKeeper Tunnel for Android from 0.7.0, apps on Xray or Mihomo; not sing-box",
		NeedsRelease: NewProfilesRelease,
	},
	{
		Name:         TransportProfileHysteria2,
		Label:        "Hysteria2",
		Kind:         "hysteria2",
		Status:       TransportProfileStatusFallback,
		Port:         443,
		InboundTag:   "hysteria2",
		Description:  "When connections over TCP are slow or lose packets. Uses UDP and needs your domain with a certificate.",
		Apps:         "XrayKeeper Tunnel for Android from 0.7.0, apps on Xray, sing-box or Mihomo",
		NeedsRelease: NewProfilesRelease,
	},
}

// NewProfilesRelease is the first release that knows XHTTP + REALITY, XHTTP + TLS and Hysteria2.
const NewProfilesRelease = "2.3.0"

// hysteria2Xray is the first Xray that closes the open connections of a removed Hysteria2 user.
const hysteria2Xray = "26.12.22"

// CheckHysteria2Xray refuses Hysteria2 with an older Xray. A version of another form, such as latest,
// was chosen by the operator.
func CheckHysteria2Xray(version, server string) error {
	if reason := hysteria2XrayReason(version, server); reason != nil {
		return reason.err()
	}
	return nil
}

func hysteria2XrayReason(version, server string) *ProfileReason {
	if order, ok := defaults.CompareVersions(version, hysteria2Xray); !ok || order >= 0 {
		return nil
	}
	return &ProfileReason{Code: ReasonXrayTooOld, Blocks: true, Params: map[string]string{"needs": hysteria2Xray, "has": version},
		Text: fmt.Sprintf("%s needs Xray %s or later, not %s: an older one keeps the open connections of people whom you remove", TransportProfileHysteria2, hysteria2Xray, version),
		Next: fmt.Sprintf("`xraykeeper update apply %s` updates it", server)}
}

// UsesNewProfiles reports whether a program before NewProfilesRelease would drop a profile of the server.
func (s Server) UsesNewProfiles() bool {
	return slices.ContainsFunc(s.NormalizedEnabledProfiles(), func(name string) bool {
		meta, _ := LookupTransportProfile(name)
		return meta.NeedsRelease != ""
	})
}

// xhttpRealityAltPort is used while the TLS profile holds 443/tcp.
const xhttpRealityAltPort = 8443

// TransportProfilePort returns the public port of a profile on a server with the enabled profiles.
func TransportProfilePort(enabled []string, profile string) int {
	meta, _ := LookupTransportProfile(profile)
	if meta.Name == TransportProfileXHTTPReality && slices.ContainsFunc(enabled, func(name string) bool {
		return strings.TrimSpace(name) != "" && NormalizeTransportProfile(name) == TransportProfileTLSSelfSNIWeb
	}) {
		return xhttpRealityAltPort
	}
	return meta.Port
}

// Network returns the transport protocol of the profile's port: tcp or udp.
func (p TransportProfile) Network() string {
	if p.Name == TransportProfileHysteria2 {
		return "udp"
	}
	return "tcp"
}

// TransportProfilePort returns the public port of a profile on this server.
func (s Server) TransportProfilePort(profile string) int {
	return TransportProfilePort(s.NormalizedEnabledProfiles(), profile)
}

// UsesReality reports whether any enabled profile uses the REALITY keys and target.
func (s Server) UsesReality() bool {
	return slices.ContainsFunc(s.NormalizedEnabledProfiles(), func(name string) bool {
		meta, _ := LookupTransportProfile(name)
		return meta.Kind == "reality"
	})
}

// UsesCertificate reports whether any enabled profile needs a certificate for the domain.
func (s Server) UsesCertificate() bool {
	return slices.ContainsFunc(s.NormalizedEnabledProfiles(), needsCertificate)
}

// clientProfileOrder is the order in which clients receive profiles: the main
// profile first, encrypted XHTTP next, plain XHTTP after it and the profiles
// that fewer apps know at the end.
var clientProfileOrder = []string{
	TransportProfileRealityTCPVision,
	TransportProfileTLSSelfSNIWeb,
	TransportProfileVLESSEncXHTTP,
	TransportProfilePlainXHTTP,
	TransportProfileXHTTPReality,
	TransportProfileXHTTPTLS,
	TransportProfileHysteria2,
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
	case "xhttp-reality", "reality-xhttp", TransportProfileXHTTPReality:
		return TransportProfileXHTTPReality
	case "xhttp-tls", "tls-xhttp", TransportProfileXHTTPTLS:
		return TransportProfileXHTTPTLS
	case "hy2", TransportProfileHysteria2:
		return TransportProfileHysteria2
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
