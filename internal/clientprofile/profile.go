package clientprofile

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"xraykeeper/internal/clientcfg"
	"xraykeeper/internal/model"
	"xraykeeper/internal/util"
	"xraykeeper/internal/xraycfg"
)

type Options struct {
	Fingerprint   string
	SpiderX       string
	NoSpiderX     bool
	LegacyReality bool
}

// BuiltInCheck reports whether the client inside XrayKeeper can check a profile. Its Xray refuses
// plain XHTTP to a public address, as new apps do.
func BuiltInCheck(profile string) bool { return profile != model.TransportProfilePlainXHTTP }

func ValidateCheckUser(srv model.Server, user model.User) error {
	if !srv.Enabled || !user.Enabled || model.IsExpiredAt(user.ExpiryDate, time.Now().UTC()) || user.QuotaBlocked {
		return fmt.Errorf("client checks require an enabled server and an active user")
	}
	return nil
}

func ConfigForUser(srv model.Server, user model.User, profile string, opts Options) (clientcfg.Config, error) {
	if err := ValidateCheckUser(srv, user); err != nil {
		return clientcfg.Config{}, err
	}
	link, err := Link(srv, user, profile, opts)
	if err != nil {
		return clientcfg.Config{}, err
	}
	return clientcfg.FromLink(link)
}

func unsupportedProfile(raw string) error {
	return fmt.Errorf("unsupported transport profile %q; supported profiles: %s", raw, model.SupportedTransportProfilesText())
}
func firstShortID(csv string) string {
	items := util.ParseCSV(csv)
	if len(items) == 0 {
		return ""
	}
	return items[0]
}

func Link(srv model.Server, u model.User, profile string, opts ...Options) (string, error) {
	options := Options{}
	if len(opts) > 0 {
		options = opts[0]
	}
	rawProfile := strings.TrimSpace(profile)
	requestedProfile := rawProfile != ""
	if requestedProfile {
		profile = model.NormalizeTransportProfile(rawProfile)
		if profile == "" {
			return "", unsupportedProfile(rawProfile)
		}
	} else {
		profile = srv.NormalizedPrimaryProfile()
	}
	meta, ok := model.LookupTransportProfile(profile)
	if !ok {
		return "", unsupportedProfile(profile)
	}
	if !srv.IsTransportProfileEnabled(profile) {
		return "", fmt.Errorf("profile %s is not enabled on server %s; enable and deploy it first with `xraykeeper server profile enable %s %s` and `xraykeeper deploy %s`, or choose an enabled profile from `xraykeeper server profile list %s`", profile, srv.Name, srv.Name, profile, srv.Name, srv.Name)
	}
	if options.LegacyReality {
		if profile != model.TransportProfileRealityTCPVision {
			return "", fmt.Errorf("--legacy-reality is only supported for REALITY profiles with Vision; profile %s does not use it", profile)
		}
		if strings.TrimSpace(options.Fingerprint) != "" || strings.TrimSpace(options.SpiderX) != "" || options.NoSpiderX {
			return "", fmt.Errorf("--legacy-reality already sets --fingerprint chrome and omits spiderX; do not combine it with --fingerprint, --spider-x, or --no-spider-x")
		}
		options.Fingerprint = "chrome"
		options.NoSpiderX = true
	}
	fingerprint := ""
	if UsesClientFingerprint(profile) {
		var err error
		if fingerprint, err = Fingerprint(profile, options.Fingerprint); err != nil {
			return "", err
		}
	} else if strings.TrimSpace(options.Fingerprint) != "" {
		return "", fmt.Errorf("--fingerprint is only supported for REALITY/TLS profiles; profile %s does not use it", profile)
	}
	address := srv.Domain
	if address == "" {
		address = srv.Host
	}
	var shortID string
	var spiderX string
	if meta.Kind == "reality" {
		shortID = firstShortID(srv.RealityShortIDs)
		if shortID == "" {
			return "", fmt.Errorf("server %s has no REALITY short-id configured for profile %s; check `xraykeeper server profile list %s` and try a non-REALITY profile such as %s if it is enabled", srv.Name, profile, srv.Name, model.TransportProfileVLESSEncXHTTP)
		}
		if options.NoSpiderX && strings.TrimSpace(options.SpiderX) != "" {
			return "", fmt.Errorf("use only one of --spider-x or --no-spider-x")
		}
		var err error
		spiderX, err = NormalizeSpiderX(options.SpiderX)
		if err != nil {
			return "", err
		}
		if spiderX == "" && !options.NoSpiderX {
			spiderX = DefaultSpiderX(srv, u, profile)
		}
	} else if strings.TrimSpace(options.SpiderX) != "" {
		return "", fmt.Errorf("--spider-x is only supported for REALITY profiles; profile %s does not use it", profile)
	} else if options.NoSpiderX {
		return "", fmt.Errorf("--no-spider-x is only supported for REALITY profiles; profile %s does not use it", profile)
	}
	serverName := srv.RealityServerName
	switch meta.Kind {
	case "tls-selfsni-web", "xhttp-tls":
		serverName = address
	case "hysteria2":
		if srv.Domain == "" {
			return "", fmt.Errorf("profile %s needs a domain on server %s", profile, srv.Name)
		}
		serverName = srv.Domain
	}
	encryption := ""
	if profile == model.TransportProfileVLESSEncXHTTP {
		encryption = strings.TrimSpace(srv.VLESSClientEncryption)
		if !model.IsValidVLESSEncryptionClientValue(encryption) {
			return "", fmt.Errorf("profile %s has no valid client encryption value on server %s; disable and re-enable the profile to provision its cluster key pair", profile, srv.Name)
		}
	}
	label := "xraykeeper-" + u.Username
	if requestedProfile || profile != model.TransportProfileRealityTCPVision {
		label += "-" + profile
	}
	return xraycfg.BuildVLESSLink(xraycfg.LinkInput{
		Address:     address,
		Port:        srv.TransportProfilePort(profile),
		UUID:        u.UUID,
		ServerName:  serverName,
		Password:    srv.RealityPublicKey,
		ShortID:     shortID,
		Profile:     profile,
		Label:       WithFlag(srv, label),
		Fingerprint: fingerprint,
		SpiderX:     spiderX,
		Encryption:  encryption,
	}), nil
}

// WithFlag puts the flag of the server's country, if known, before a profile name.
func WithFlag(srv model.Server, name string) string {
	if flag := model.CountryFlag(srv.Country); flag != "" {
		return flag + " " + name
	}
	return name
}

// Fingerprint checks a client TLS fingerprint for a profile; an empty one gives the default.
func Fingerprint(profile, raw string) (string, error) {
	fingerprint, supported := xraycfg.NormalizeClientFingerprint(raw), xraycfg.SupportedClientFingerprintsText()
	if meta, _ := model.LookupTransportProfile(profile); meta.Kind == "reality" {
		supported = xraycfg.RealityClientFingerprintsText()
		if fingerprint != "" && !xraycfg.WorksWithReality(fingerprint) {
			return "", fmt.Errorf("unsupported --fingerprint %q for REALITY: Xray 26.9.8 and later refuses it; use one of: %s", fingerprint, supported)
		}
	}
	if fingerprint == "" {
		return "", fmt.Errorf("unsupported --fingerprint %q; supported values: %s", strings.TrimSpace(raw), supported)
	}
	return fingerprint, nil
}

func UsesClientFingerprint(profile string) bool {
	meta, ok := model.LookupTransportProfile(model.NormalizeTransportProfile(profile))
	if !ok {
		return false
	}
	return meta.Kind == "reality" || meta.Kind == "tls-selfsni-web" || meta.Kind == "xhttp-tls"
}

func NormalizeSpiderX(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if !strings.HasPrefix(v, "/") {
		return "", fmt.Errorf("--spider-x must start with /")
	}
	if strings.ContainsAny(v, " \t\r\n") {
		return "", fmt.Errorf("--spider-x must not contain spaces")
	}
	for _, r := range v {
		if r > 127 {
			return "", fmt.Errorf("--spider-x must be URL-safe ASCII")
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			continue
		}
		switch r {
		case '/', '.', '_', '-', '~':
			continue
		default:
			return "", fmt.Errorf("--spider-x must be URL-safe ASCII path characters")
		}
	}
	return v, nil
}

func DefaultSpiderX(srv model.Server, u model.User, profile string) string {
	sum := sha256.Sum256([]byte(srv.Name + "\x00" + u.Username + "\x00" + model.NormalizeTransportProfile(profile)))
	return "/assets/" + hex.EncodeToString(sum[:])[:12] + ".js"
}
