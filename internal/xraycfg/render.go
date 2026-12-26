package xraycfg

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"xraykeeper/internal/deploy/site"
	"xraykeeper/internal/model"
)

type Spec struct {
	Role                    string
	ProxyPreset             string
	XrayVersion             string
	Domain                  string
	RealityPrivateKey       string
	RealityServerName       string
	RealityTarget           string
	RealityMinClientVersion string
	RealityPublicKey        string
	VLESSServerDecryption   string
	SecurityProfile         string
	ThreatDNSServers        []string
	LimitFallbackUpload     *FallbackRateLimit
	LimitFallbackDownload   *FallbackRateLimit
	ShortIDs                []string
	EnabledProfiles         []string
	APIListen               string
	APIPort                 int
	LogLevel                string
	AccessLogPath           string
	TLSSelfSNICertFile      string
	TLSSelfSNIKeyFile       string
	TLSSelfSNIFallbackDest  string
	Users                   []model.User
	ServiceUsers            []ServiceUser
	ProxyRelay              *ProxyRelay
}

type FallbackRateLimit struct {
	AfterBytes       int64
	BytesPerSec      int64
	BurstBytesPerSec int64
}

type ServiceUser struct {
	UUID  string
	Email string
}

type ProxyRelay struct {
	// Closed renders an entry without backends: foreign traffic is dropped, never
	// sent directly from the entry.
	Closed      bool
	Address     string
	Port        int
	ServiceUUID string
	ServerName  string
	PublicKey   string
	ShortID     string
}

type XrayConfig struct {
	Log       any   `json:"log"`
	DNS       any   `json:"dns,omitempty"`
	Stats     any   `json:"stats"`
	Policy    any   `json:"policy"`
	API       any   `json:"api"`
	Routing   any   `json:"routing"`
	Inbounds  []any `json:"inbounds"`
	Outbounds []any `json:"outbounds"`
}

const (
	SecurityProfileMinimal = "minimal"
	SecurityProfileOff     = "off"

	DefaultClientFingerprint = "firefox"

	DefaultTLSSelfSNICertFile     = "/etc/xray/certs/fullchain.pem"
	DefaultTLSSelfSNIKeyFile      = "/etc/xray/certs/privkey.pem"
	DefaultTLSSelfSNIFallbackDest = "xraykeeper-web:8080"

	// XHTTPTLSFallbackDest is the port of the web service that takes the PROXY protocol.
	XHTTPTLSFallbackDest = "xraykeeper-web:8081"
	// XHTTPTLSPort is where the web service finds XHTTP inside the network of the containers.
	XHTTPTLSPort = 8444
)

var defaultThreatDNSServers = []string{"9.9.9.9", "149.112.112.112"}

var supportedClientFingerprints = []string{
	"firefox",
	"chrome",
	"safari",
	"ios",
	"android",
	"edge",
	"360",
	"qq",
	"random",
	"randomized",
}

// realityClientFingerprints are the ones that always send a post-quantum key. A REALITY server
// with Xray 26.9.8 or later refuses the rest; "randomized" passes only by chance.
var realityClientFingerprints = []string{"firefox", "chrome", "safari", "random"}

// RenderServerJSON renders a complete Xray server config (inbounds, routing, outbounds) as JSON from spec.
func RenderServerJSON(spec Spec) ([]byte, error) {
	spec.SecurityProfile = normalizeSecurityProfile(spec.SecurityProfile)
	spec.Role = model.NormalizeServerRole(spec.Role)
	if spec.Role == "" {
		spec.Role = model.ServerRoleVPN
	}
	if spec.SecurityProfile == SecurityProfileMinimal && len(spec.ThreatDNSServers) == 0 {
		spec.ThreatDNSServers = append([]string(nil), defaultThreatDNSServers...)
	}
	spec.EnabledProfiles = normalizeEnabledProfiles(spec.EnabledProfiles)
	if includesProfile(spec.EnabledProfiles, model.TransportProfileTLSSelfSNIWeb) || includesProfile(spec.EnabledProfiles, model.TransportProfileHysteria2) {
		if strings.TrimSpace(spec.TLSSelfSNICertFile) == "" {
			spec.TLSSelfSNICertFile = DefaultTLSSelfSNICertFile
		}
		if strings.TrimSpace(spec.TLSSelfSNIKeyFile) == "" {
			spec.TLSSelfSNIKeyFile = DefaultTLSSelfSNIKeyFile
		}
		if strings.TrimSpace(spec.TLSSelfSNIFallbackDest) == "" {
			spec.TLSSelfSNIFallbackDest = DefaultTLSSelfSNIFallbackDest
		}
	}
	if err := ValidateSpec(spec); err != nil {
		return nil, err
	}
	if spec.APIListen == "" {
		spec.APIListen = "0.0.0.0"
	}
	if spec.APIPort == 0 {
		spec.APIPort = 10085
	}
	if profilesNeedReality(spec.EnabledProfiles) && len(spec.ShortIDs) == 0 {
		return nil, fmt.Errorf("at least one short ID is required")
	}
	// Backward compatibility: older xraykeeper versions persisted REALITY keys in std-base64.
	// Normalize to URL-safe raw base64 before rendering, so existing local DB state still deploys.
	if profilesNeedReality(spec.EnabledProfiles) {
		spec.RealityPrivateKey = normalizeX25519KeyBase64(spec.RealityPrivateKey)
	}
	realitySettings := map[string]any{
		"show":        false,
		"target":      spec.RealityTarget,
		"xver":        0,
		"serverNames": []string{spec.RealityServerName},
		"privateKey":  spec.RealityPrivateKey,
		"shortIds":    spec.ShortIDs,
	}
	if spec.RealityMinClientVersion != "" {
		realitySettings["minClientVer"] = spec.RealityMinClientVersion
	}
	if spec.LimitFallbackUpload != nil {
		realitySettings["limitFallbackUpload"] = map[string]any{
			"afterBytes":       spec.LimitFallbackUpload.AfterBytes,
			"bytesPerSec":      spec.LimitFallbackUpload.BytesPerSec,
			"burstBytesPerSec": spec.LimitFallbackUpload.BurstBytesPerSec,
		}
	}
	if spec.LimitFallbackDownload != nil {
		realitySettings["limitFallbackDownload"] = map[string]any{
			"afterBytes":       spec.LimitFallbackDownload.AfterBytes,
			"bytesPerSec":      spec.LimitFallbackDownload.BytesPerSec,
			"burstBytesPerSec": spec.LimitFallbackDownload.BurstBytesPerSec,
		}
	}

	rules := []any{
		map[string]any{
			"type":        "field",
			"inboundTag":  []string{"api"},
			"outboundTag": "api",
		},
	}
	logConfig := map[string]any{
		"loglevel": normalizeLogLevel(spec.LogLevel),
	}
	if strings.TrimSpace(spec.AccessLogPath) != "" {
		logConfig["access"] = strings.TrimSpace(spec.AccessLogPath)
	}
	cfg := XrayConfig{
		Log:   logConfig,
		Stats: map[string]any{},
		Policy: map[string]any{
			"levels": map[string]any{
				"0": map[string]any{
					"statsUserUplink":   true,
					"statsUserDownlink": true,
					"statsUserOnline":   true,
				},
			},
			"system": map[string]any{
				"statsInboundUplink":    true,
				"statsInboundDownlink":  true,
				"statsOutboundUplink":   true,
				"statsOutboundDownlink": true,
			},
		},
		API: map[string]any{
			"tag":      "api",
			"services": []string{"StatsService", "HandlerService"},
		},
		Routing: map[string]any{
			"domainStrategy": "AsIs",
			"rules":          rules,
		},
		Inbounds: []any{
			map[string]any{
				// API must listen on container network (not localhost) so xraykeeper-agent sidecar can reach it.
				"listen":   spec.APIListen,
				"port":     spec.APIPort,
				"protocol": "dokodemo-door",
				"settings": map[string]any{"address": "127.0.0.1"},
				"tag":      "api",
			},
		},
		Outbounds: baseOutbounds(spec),
	}
	cfg.Inbounds = append(cfg.Inbounds, buildProfileInbounds(spec, realitySettings)...)
	if spec.SecurityProfile == SecurityProfileMinimal {
		cfg.DNS = map[string]any{
			"queryStrategy": "UseIPv4",
			"servers":       spec.ThreatDNSServers,
		}
		cfg.Routing.(map[string]any)["rules"] = append(rules,
			map[string]any{
				"type":        "field",
				"ip":          []string{"::/0"},
				"outboundTag": "block",
			},
			map[string]any{
				"type":        "field",
				"protocol":    []string{"bittorrent"},
				"outboundTag": "block",
			},
			map[string]any{
				"type":        "field",
				"domain":      []string{"geosite:category-public-tracker"},
				"outboundTag": "block",
			},
		)
	}
	if spec.Role == model.ServerRoleProxy {
		proxyPreset, err := resolveProxyPreset(spec.ProxyPreset)
		if err != nil {
			return nil, err
		}
		cfg.Routing.(map[string]any)["rules"] = append(cfg.Routing.(map[string]any)["rules"].([]any),
			map[string]any{
				"type":        "field",
				"domain":      proxyPreset.DirectDomains,
				"outboundTag": "direct",
			},
			map[string]any{
				"type":        "field",
				"ip":          proxyPreset.DirectIPs,
				"outboundTag": "direct",
			},
			map[string]any{
				"type":        "field",
				"inboundTag":  profileInboundTags(spec.EnabledProfiles),
				"outboundTag": "foreign-pool",
			},
		)
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return b, nil
}

func buildClientUsers(users []model.User, serviceUsers []ServiceUser, flow string) []map[string]any {
	out := make([]map[string]any, 0, len(users)+len(serviceUsers))
	for _, u := range users {
		if !u.Enabled {
			continue
		}
		row := map[string]any{
			"id":    u.UUID,
			"email": u.Email,
		}
		if strings.TrimSpace(flow) != "" {
			row["flow"] = flow
		}
		out = append(out, row)
	}
	for _, svc := range serviceUsers {
		row := map[string]any{
			"id":    svc.UUID,
			"email": svc.Email,
		}
		if strings.TrimSpace(flow) != "" {
			row["flow"] = flow
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["email"].(string) < out[j]["email"].(string)
	})
	return out
}

func normalizeEnabledProfiles(raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw)+1)
	if len(raw) == 0 {
		raw = []string{model.TransportProfileRealityTCPVision}
	}
	for _, p := range raw {
		name := model.NormalizeTransportProfile(p)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		return []string{model.TransportProfileRealityTCPVision}
	}
	return out
}

func buildProfileInbounds(spec Spec, realitySettings map[string]any) []any {
	visionUsers := buildClientUsers(spec.Users, spec.ServiceUsers, "xtls-rprx-vision")
	plainUsers := buildClientUsers(spec.Users, spec.ServiceUsers, "")
	behindVision := includesProfile(spec.EnabledProfiles, model.TransportProfileRealityTCPVision) &&
		includesProfile(spec.EnabledProfiles, model.TransportProfileXHTTPReality)
	out := make([]any, 0, len(spec.EnabledProfiles))
	for _, profile := range spec.EnabledProfiles {
		switch profile {
		case model.TransportProfileRealityTCPVision:
			var extra map[string]any
			if behindVision {
				extra = map[string]any{"fallbacks": []any{map[string]any{"dest": xhttpRealitySocket, "xver": 2}}}
			}
			out = append(out, vlessInboundWithSettings("vless-reality", 443, visionUsers, map[string]any{
				"network":         "tcp",
				"security":        "reality",
				"realitySettings": realitySettings,
			}, extra))
		case model.TransportProfilePlainXHTTP:
			out = append(out, vlessInbound("vless-xhttp-plain", 13179, plainUsers, map[string]any{
				"network":  "xhttp",
				"security": "none",
				"xhttpSettings": map[string]any{
					"path": "/",
					"mode": "auto",
				},
			}))
		case model.TransportProfileVLESSEncXHTTP:
			out = append(out, vlessInboundWithSettings("vless-xhttp-vlessenc", 13180, visionUsers, map[string]any{
				"network":  "xhttp",
				"security": "none",
				"xhttpSettings": map[string]any{
					"path": "/",
					"mode": "auto",
				},
			}, map[string]any{
				"decryption": spec.VLESSServerDecryption,
			}))
		case model.TransportProfileTLSSelfSNIWeb:
			alpn, fallback := []string{"http/1.1"}, map[string]any{"dest": spec.TLSSelfSNIFallbackDest}
			if includesProfile(spec.EnabledProfiles, model.TransportProfileXHTTPTLS) {
				// The web service sorts the requests by path, and needs HTTP/2 and the client address for it.
				alpn, fallback = []string{"h2", "http/1.1"}, map[string]any{"dest": XHTTPTLSFallbackDest, "xver": 1}
			}
			out = append(out, vlessInboundWithSettings("vless-tcp-tls-selfsni-web", 443, visionUsers, map[string]any{
				"network":     "tcp",
				"security":    "tls",
				"tlsSettings": tlsSettings(spec, alpn...),
			}, map[string]any{
				"fallbacks": []any{fallback},
			}))
		case model.TransportProfileXHTTPTLS:
			// Only the web service reaches this port: compose does not publish it.
			out = append(out, vlessInbound("vless-xhttp-tls", XHTTPTLSPort, plainUsers, map[string]any{
				"network":       "xhttp",
				"security":      "none",
				"xhttpSettings": map[string]any{"path": XHTTPPath(profile, spec.RealityPublicKey), "mode": "auto"},
				"sockopt":       map[string]any{"trustedXForwardedFor": []string{"X-Forwarded-For"}},
			}))
		case model.TransportProfileXHTTPReality:
			stream := map[string]any{
				"network":       "xhttp",
				"xhttpSettings": map[string]any{"path": XHTTPPath(profile, spec.RealityPublicKey), "mode": "auto"},
			}
			inbound := vlessInbound("vless-xhttp-reality", model.TransportProfilePort(spec.EnabledProfiles, profile), plainUsers, stream)
			if behindVision {
				// The REALITY inbound on 443 opens the connection and passes on what is not VLESS.
				inbound["listen"] = xhttpRealitySocket
				delete(inbound, "port")
				stream["security"] = "none"
				stream["sockopt"] = map[string]any{"acceptProxyProtocol": true}
			} else {
				stream["security"] = "reality"
				stream["realitySettings"] = realitySettings
			}
			out = append(out, inbound)
		case model.TransportProfileHysteria2:
			out = append(out, hysteria2Inbound(spec, plainUsers))
		}
	}
	return out
}

// xhttpRealitySocket joins the two REALITY profiles that share 443/tcp. It is an abstract socket
// inside the Xray container.
const xhttpRealitySocket = "@xraykeeper-xhttp"

// XHTTPPath returns the secret XHTTP path of a profile on a server. It comes from the public REALITY
// key, which only people with a link have and every server has, so the path needs no storage.
func XHTTPPath(profile, realityPublicKey string) string {
	sum := sha256.Sum256([]byte(profile + "\x00" + NormalizeRealityKey(realityPublicKey)))
	return "/" + hex.EncodeToString(sum[:8])
}

func tlsSettings(spec Spec, alpn ...string) map[string]any {
	return map[string]any{
		"alpn": alpn,
		"certificates": []any{
			map[string]any{
				"certificateFile": spec.TLSSelfSNICertFile,
				"keyFile":         spec.TLSSelfSNIKeyFile,
			},
		},
	}
}

// hysteria2Inbound answers a stranger with the page of the TLS profile, or with the default page
// when the web service does not run.
func hysteria2Inbound(spec Spec, users []map[string]any) map[string]any {
	clients := make([]map[string]any, 0, len(users))
	for _, user := range users {
		clients = append(clients, map[string]any{"auth": user["id"], "email": user["email"]})
	}
	masquerade := map[string]any{
		"type":       "string",
		"content":    site.Default(),
		"headers":    map[string]string{"Content-Type": "text/html"},
		"statusCode": 200,
	}
	if includesProfile(spec.EnabledProfiles, model.TransportProfileTLSSelfSNIWeb) {
		masquerade = map[string]any{"type": "proxy", "url": "http://" + spec.TLSSelfSNIFallbackDest}
	}
	inbound := vlessInbound("hysteria2", 443, nil, map[string]any{
		"network":          "hysteria",
		"security":         "tls",
		"tlsSettings":      tlsSettings(spec, "h3"),
		"hysteriaSettings": map[string]any{"version": 2, "masquerade": masquerade},
	})
	inbound["protocol"] = "hysteria"
	inbound["settings"] = map[string]any{"version": 2, "clients": clients}
	return inbound
}

func vlessInbound(tag string, port int, users []map[string]any, streamSettings map[string]any) map[string]any {
	return vlessInboundWithSettings(tag, port, users, streamSettings, nil)
}

func vlessInboundWithSettings(tag string, port int, users []map[string]any, streamSettings map[string]any, extraSettings map[string]any) map[string]any {
	settings := map[string]any{
		"clients":    users,
		"decryption": "none",
	}
	for k, v := range extraSettings {
		settings[k] = v
	}
	return map[string]any{
		"tag":            tag,
		"listen":         "0.0.0.0",
		"port":           port,
		"protocol":       "vless",
		"settings":       settings,
		"streamSettings": streamSettings,
		"sniffing": map[string]any{
			"enabled":      true,
			"destOverride": []string{"http", "tls", "quic"},
			"routeOnly":    true,
		},
	}
}

func profileInboundTags(profiles []string) []string {
	tags := make([]string, 0, len(profiles))
	for _, profile := range normalizeEnabledProfiles(profiles) {
		meta, ok := model.LookupTransportProfile(profile)
		if !ok || strings.TrimSpace(meta.InboundTag) == "" {
			continue
		}
		tags = append(tags, meta.InboundTag)
	}
	if len(tags) == 0 {
		return []string{"vless-reality"}
	}
	return tags
}

func baseOutbounds(spec Spec) []any {
	if spec.Role != model.ServerRoleProxy || spec.ProxyRelay == nil {
		return []any{
			freedomOutbound("direct"),
			map[string]any{"protocol": "blackhole", "tag": "block"},
			freedomOutbound("api"),
		}
	}
	if spec.ProxyRelay.Closed {
		return []any{
			map[string]any{"protocol": "blackhole", "tag": "block"},
			freedomOutbound("direct"),
			freedomOutbound("api"),
			map[string]any{"protocol": "blackhole", "tag": "foreign-pool"},
		}
	}
	return []any{
		map[string]any{"protocol": "blackhole", "tag": "block"},
		freedomOutbound("direct"),
		freedomOutbound("api"),
		map[string]any{
			"tag":      "foreign-pool",
			"protocol": "vless",
			"settings": map[string]any{
				"address":    spec.ProxyRelay.Address,
				"port":       spec.ProxyRelay.Port,
				"id":         spec.ProxyRelay.ServiceUUID,
				"encryption": "none",
				"flow":       "xtls-rprx-vision",
			},
			"streamSettings": map[string]any{
				"network":  "tcp",
				"security": "reality",
				"realitySettings": map[string]any{
					"serverName":  spec.ProxyRelay.ServerName,
					"publicKey":   spec.ProxyRelay.PublicKey,
					"shortId":     spec.ProxyRelay.ShortID,
					"fingerprint": "chrome",
					"spiderX":     "/",
				},
			},
		},
	}
}

func freedomOutbound(tag string) map[string]any {
	return map[string]any{
		"protocol": "freedom",
		"tag":      tag,
		"settings": map[string]any{
			"domainStrategy": "UseIPv4",
		},
	}
}

// NormalizeRealityKey returns a REALITY key as the server configuration spells it.
func NormalizeRealityKey(raw string) string { return normalizeX25519KeyBase64(raw) }

// normalizeX25519KeyBase64 re-encodes a 32-byte X25519 key to URL-safe raw base64, accepting legacy encodings.
func normalizeX25519KeyBase64(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw
	}
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(raw); err == nil && len(b) == 32 {
			return base64.RawURLEncoding.EncodeToString(b)
		}
	}
	return raw
}

// normalizeLogLevel canonicalizes an Xray log level, defaulting to warning.
func normalizeLogLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return "debug"
	case "info":
		return "info"
	case "warning", "warn":
		return "warning"
	case "error":
		return "error"
	default:
		return "warning"
	}
}

// normalizeSecurityProfile canonicalizes the security profile to minimal or off, returning "" when invalid.
func normalizeSecurityProfile(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", SecurityProfileMinimal:
		return SecurityProfileMinimal
	case SecurityProfileOff:
		return SecurityProfileOff
	default:
		return ""
	}
}

type proxyPreset struct {
	DirectDomains []string
	DirectIPs     []string
}

func resolveProxyPreset(raw string) (proxyPreset, error) {
	switch model.NormalizeProxyPreset(raw) {
	case model.ProxyPresetRU:
		return proxyPreset{
			DirectDomains: []string{"geosite:ru-available-only-inside", "regexp:.*\\.ru$", "regexp:.*\\.su$", "regexp:.*\\.xn--p1ai$"},
			DirectIPs:     []string{"geoip:ru", "geoip:private"},
		}, nil
	case model.ProxyPresetCN:
		return proxyPreset{
			DirectDomains: []string{"geosite:cn", "regexp:.*\\.cn$", "regexp:.*\\.xn--fiqs8s$", "regexp:.*\\.xn--fiqz9s$", "regexp:.*\\.xn--55qx5d$", "regexp:.*\\.xn--io0a7i$"},
			DirectIPs:     []string{"geoip:cn", "geoip:private"},
		}, nil
	default:
		return proxyPreset{}, fmt.Errorf("proxy preset must be one of: %s", model.SupportedProxyPresetsText())
	}
}

// ValidateSpec checks that a Spec has the REALITY and security fields required to render a valid config.
func ValidateSpec(spec Spec) error {
	if err := model.ValidateRealityMinClientVersion(spec.RealityMinClientVersion); err != nil {
		return err
	}
	if spec.SecurityProfile == "" {
		spec.SecurityProfile = SecurityProfileMinimal
	}
	spec.EnabledProfiles = normalizeEnabledProfiles(spec.EnabledProfiles)
	if spec.SecurityProfile != SecurityProfileMinimal && spec.SecurityProfile != SecurityProfileOff {
		return fmt.Errorf("security profile must be %q or %q", SecurityProfileMinimal, SecurityProfileOff)
	}
	if profilesNeedReality(spec.EnabledProfiles) {
		if strings.TrimSpace(spec.RealityPrivateKey) == "" {
			return fmt.Errorf("reality private key is required")
		}
		if strings.TrimSpace(spec.RealityServerName) == "" {
			return fmt.Errorf("reality server name is required")
		}
		if strings.Contains(spec.RealityServerName, "*") {
			return fmt.Errorf("reality server name must not contain wildcard '*'")
		}
		if strings.TrimSpace(spec.RealityTarget) == "" {
			return fmt.Errorf("reality target is required")
		}
		if len(spec.ShortIDs) == 0 {
			return fmt.Errorf("at least one short ID is required")
		}
	}
	if spec.SecurityProfile == SecurityProfileMinimal {
		if len(spec.ThreatDNSServers) == 0 {
			return fmt.Errorf("threat dns servers are required when security profile is %q", SecurityProfileMinimal)
		}
		for _, raw := range spec.ThreatDNSServers {
			server := strings.TrimSpace(raw)
			if server == "" {
				return fmt.Errorf("threat dns servers must not contain empty values")
			}
			if strings.Contains(server, "://") {
				return fmt.Errorf("threat dns server %q must not contain URI scheme", server)
			}
		}
	}
	if spec.LimitFallbackUpload != nil {
		if spec.LimitFallbackUpload.AfterBytes < 0 || spec.LimitFallbackUpload.BytesPerSec < 0 || spec.LimitFallbackUpload.BurstBytesPerSec < 0 {
			return fmt.Errorf("limitFallbackUpload values must be >= 0")
		}
	}
	if spec.LimitFallbackDownload != nil {
		if spec.LimitFallbackDownload.AfterBytes < 0 || spec.LimitFallbackDownload.BytesPerSec < 0 || spec.LimitFallbackDownload.BurstBytesPerSec < 0 {
			return fmt.Errorf("limitFallbackDownload values must be >= 0")
		}
	}
	for _, raw := range spec.EnabledProfiles {
		name := model.NormalizeTransportProfile(raw)
		if name == "" {
			return fmt.Errorf("unsupported transport profile %q", raw)
		}
	}
	if includesProfile(spec.EnabledProfiles, model.TransportProfileTLSSelfSNIWeb) {
		if includesProfile(spec.EnabledProfiles, model.TransportProfileRealityTCPVision) {
			return fmt.Errorf("%s conflicts with %s because both require 443/tcp; disable one profile before deploy", model.TransportProfileTLSSelfSNIWeb, model.TransportProfileRealityTCPVision)
		}
		if strings.TrimSpace(spec.Domain) == "" {
			return fmt.Errorf("%s requires server domain for TLS SNI", model.TransportProfileTLSSelfSNIWeb)
		}
		if strings.TrimSpace(spec.TLSSelfSNICertFile) == "" || strings.TrimSpace(spec.TLSSelfSNIKeyFile) == "" {
			return fmt.Errorf("%s requires TLS certificate and key files", model.TransportProfileTLSSelfSNIWeb)
		}
		if strings.TrimSpace(spec.TLSSelfSNIFallbackDest) == "" {
			return fmt.Errorf("%s requires fallback destination", model.TransportProfileTLSSelfSNIWeb)
		}
	}
	if includesProfile(spec.EnabledProfiles, model.TransportProfileVLESSEncXHTTP) {
		if spec.Role == model.ServerRoleProxy {
			return fmt.Errorf("%s is only supported on vpn servers", model.TransportProfileVLESSEncXHTTP)
		}
		if !model.IsValidVLESSEncryptionServerValue(spec.VLESSServerDecryption) {
			return fmt.Errorf("%s requires a valid ML-KEM-768 native server decryption value; enable the profile with `xraykeeper server profile enable <server> %s`", model.TransportProfileVLESSEncXHTTP, model.TransportProfileVLESSEncXHTTP)
		}
	}
	for _, profile := range []string{model.TransportProfileXHTTPReality, model.TransportProfileXHTTPTLS} {
		if includesProfile(spec.EnabledProfiles, profile) && strings.TrimSpace(spec.RealityPublicKey) == "" {
			return fmt.Errorf("%s requires the REALITY public key", profile)
		}
	}
	if includesProfile(spec.EnabledProfiles, model.TransportProfileXHTTPTLS) && !includesProfile(spec.EnabledProfiles, model.TransportProfileTLSSelfSNIWeb) {
		return fmt.Errorf("%s works only next to %s", model.TransportProfileXHTTPTLS, model.TransportProfileTLSSelfSNIWeb)
	}
	if includesProfile(spec.EnabledProfiles, model.TransportProfileHysteria2) {
		if spec.Role == model.ServerRoleProxy {
			return fmt.Errorf("%s is only supported on vpn servers", model.TransportProfileHysteria2)
		}
		if err := model.CheckHysteria2Xray(spec.XrayVersion, "<server>"); err != nil {
			return err
		}
		if strings.TrimSpace(spec.Domain) == "" {
			return fmt.Errorf("%s requires server domain for TLS SNI", model.TransportProfileHysteria2)
		}
		if strings.TrimSpace(spec.TLSSelfSNICertFile) == "" || strings.TrimSpace(spec.TLSSelfSNIKeyFile) == "" {
			return fmt.Errorf("%s requires TLS certificate and key files", model.TransportProfileHysteria2)
		}
	}
	if spec.Role != "" && spec.Role != model.ServerRoleVPN && spec.Role != model.ServerRoleProxy {
		return fmt.Errorf("role must be %q or %q", model.ServerRoleVPN, model.ServerRoleProxy)
	}
	for _, u := range spec.Users {
		if !u.Enabled {
			continue
		}
		if strings.TrimSpace(u.UUID) == "" {
			return fmt.Errorf("enabled user %q is missing uuid", u.Username)
		}
		if strings.TrimSpace(u.Email) == "" {
			return fmt.Errorf("enabled user %q is missing email", u.Username)
		}
	}
	for _, svc := range spec.ServiceUsers {
		if strings.TrimSpace(svc.UUID) == "" || strings.TrimSpace(svc.Email) == "" {
			return fmt.Errorf("service users must include uuid and email")
		}
	}
	if spec.Role == model.ServerRoleProxy {
		if _, err := resolveProxyPreset(spec.ProxyPreset); err != nil {
			return err
		}
		if spec.ProxyRelay == nil {
			return fmt.Errorf("proxy relay is required for proxy role")
		}
		if spec.ProxyRelay.Closed {
			return nil
		}
		if strings.TrimSpace(spec.ProxyRelay.Address) == "" || spec.ProxyRelay.Port <= 0 {
			return fmt.Errorf("proxy relay address and port are required")
		}
		if strings.TrimSpace(spec.ProxyRelay.ServiceUUID) == "" {
			return fmt.Errorf("proxy relay service uuid is required")
		}
		if strings.TrimSpace(spec.ProxyRelay.ServerName) == "" || strings.TrimSpace(spec.ProxyRelay.PublicKey) == "" || strings.TrimSpace(spec.ProxyRelay.ShortID) == "" {
			return fmt.Errorf("proxy relay reality parameters are required")
		}
	}
	return nil
}

func includesProfile(profiles []string, want string) bool {
	want = model.NormalizeTransportProfile(want)
	for _, profile := range profiles {
		if model.NormalizeTransportProfile(profile) == want {
			return true
		}
	}
	return false
}

func profilesNeedReality(profiles []string) bool {
	for _, profile := range normalizeEnabledProfiles(profiles) {
		meta, ok := model.LookupTransportProfile(profile)
		if ok && meta.Kind == "reality" {
			return true
		}
	}
	return false
}

type LinkInput struct {
	Address     string
	Port        int
	UUID        string
	ServerName  string
	Password    string
	ShortID     string
	Flow        string
	Label       string
	Profile     string
	Fingerprint string
	SpiderX     string
	Encryption  string
}

func NormalizeClientFingerprint(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return DefaultClientFingerprint
	}
	for _, fp := range supportedClientFingerprints {
		if v == fp {
			return v
		}
	}
	return ""
}

func SupportedClientFingerprintsText() string {
	return strings.Join(supportedClientFingerprints, ", ")
}

func RealityClientFingerprintsText() string {
	return strings.Join(realityClientFingerprints, ", ")
}

// WorksWithReality reports whether a REALITY server accepts a normalized fingerprint.
func WorksWithReality(fingerprint string) bool {
	return slices.Contains(realityClientFingerprints, fingerprint)
}

// BuildVLESSLink renders the client link of a profile, also of Hysteria2.
func BuildVLESSLink(in LinkInput) string {
	profile := model.NormalizeTransportProfile(in.Profile)
	if profile == "" {
		profile = model.TransportProfileRealityTCPVision
	}
	if in.Port == 0 {
		in.Port = model.TransportProfilePort(nil, profile)
	}
	if in.Flow == "" {
		in.Flow = "xtls-rprx-vision"
	}
	endpoint := net.JoinHostPort(strings.Trim(in.Address, "[]"), strconv.Itoa(in.Port))
	label := in.Label
	if strings.TrimSpace(label) == "" {
		label = "xraykeeper"
	}
	fingerprint := NormalizeClientFingerprint(in.Fingerprint)
	if fingerprint == "" {
		fingerprint = DefaultClientFingerprint
	}
	spiderX := strings.TrimSpace(in.SpiderX)
	switch profile {
	case model.TransportProfilePlainXHTTP:
		return fmt.Sprintf(
			"vless://%s@%s?security=none&encryption=none&type=xhttp&path=%s&mode=auto#%s",
			in.UUID,
			endpoint,
			url.QueryEscape("/"),
			urlEscapeLabel(label),
		)
	case model.TransportProfileTLSSelfSNIWeb:
		return fmt.Sprintf(
			"vless://%s@%s?security=tls&encryption=none&fp=%s&type=tcp&flow=%s&sni=%s&alpn=%s&headerType=none#%s",
			in.UUID,
			endpoint,
			fingerprint,
			in.Flow,
			in.ServerName,
			url.QueryEscape("http/1.1"),
			urlEscapeLabel(label),
		)
	case model.TransportProfileXHTTPTLS:
		return fmt.Sprintf(
			"vless://%s@%s?security=tls&encryption=none&fp=%s&type=xhttp&path=%s&mode=auto&sni=%s&alpn=h2#%s",
			in.UUID,
			endpoint,
			fingerprint,
			url.QueryEscape(XHTTPPath(profile, in.Password)),
			in.ServerName,
			urlEscapeLabel(label),
		)
	case model.TransportProfileVLESSEncXHTTP:
		return fmt.Sprintf(
			"vless://%s@%s?security=none&encryption=%s&type=xhttp&path=%s&mode=auto&flow=%s#%s",
			in.UUID,
			endpoint,
			url.QueryEscape(in.Encryption),
			url.QueryEscape("/"),
			in.Flow,
			urlEscapeLabel(label),
		)
	case model.TransportProfileHysteria2:
		return fmt.Sprintf("hysteria2://%s@%s/?sni=%s&alpn=h3#%s", in.UUID, endpoint, in.ServerName, urlEscapeLabel(label))
	}
	// Keep pbk query key for broad client compatibility. Mihomo leaves the post-quantum key out of
	// its first packet unless the last parameter asks for it; other clients ignore the parameter.
	spx := ""
	if spiderX != "" {
		spx = "&spx=" + url.QueryEscape(spiderX)
	}
	transport := "type=tcp&flow=" + in.Flow
	if profile == model.TransportProfileXHTTPReality {
		transport = "type=xhttp&path=" + url.QueryEscape(XHTTPPath(profile, in.Password)) + "&mode=auto"
	}
	return fmt.Sprintf(
		"vless://%s@%s?security=reality&encryption=none&pbk=%s&fp=%s&%s&sni=%s&sid=%s%s&support-x25519mlkem768=true#%s",
		in.UUID,
		endpoint,
		in.Password,
		fingerprint,
		transport,
		in.ServerName,
		in.ShortID,
		spx,
		urlEscapeLabel(label),
	)
}

// urlEscapeLabel escapes a value for use as the fragment label of a VLESS link.
func urlEscapeLabel(v string) string {
	return (&url.URL{Fragment: v}).EscapedFragment()
}
