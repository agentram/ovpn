package clientcfg

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// Config contains client credentials only, without listeners or a direct fallback.
type Config struct {
	Remarks   string           `json:"remarks,omitempty"`
	Log       map[string]any   `json:"log"`
	Outbounds []map[string]any `json:"outbounds"`
}

// FromLink translates an xraykeeper link into the Xray JSON accepted by checker.
func FromLink(link string) (Config, error) {
	u, err := url.Parse(link)
	hysteria := err == nil && (u.Scheme == "hysteria2" || u.Scheme == "hy2")
	if err != nil || (u.Scheme != "vless" && !hysteria) || u.Hostname() == "" || u.User == nil {
		return Config{}, fmt.Errorf("invalid client link")
	}
	if _, err := uuid.Parse(u.User.Username()); err != nil {
		return Config{}, fmt.Errorf("invalid client UUID")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return Config{}, fmt.Errorf("invalid client port")
	}
	q := u.Query()
	if hysteria {
		return fromHysteria2(u, port, q)
	}
	network, security := q.Get("type"), q.Get("security")
	if network != "tcp" && network != "xhttp" {
		return Config{}, fmt.Errorf("unsupported client transport")
	}
	stream := map[string]any{"network": network, "security": security}
	switch security {
	case "reality":
		if q.Get("sni") == "" || q.Get("pbk") == "" || q.Get("sid") == "" || q.Get("fp") == "" {
			return Config{}, fmt.Errorf("incomplete REALITY client parameters")
		}
		stream["realitySettings"] = map[string]any{
			"serverName": q.Get("sni"), "password": q.Get("pbk"),
			"shortId": q.Get("sid"), "fingerprint": q.Get("fp"), "spiderX": q.Get("spx"),
		}
	case "tls":
		if q.Get("sni") == "" || q.Get("fp") == "" {
			return Config{}, fmt.Errorf("incomplete TLS client parameters")
		}
		tls := map[string]any{"serverName": q.Get("sni"), "fingerprint": q.Get("fp")}
		if alpn := q.Get("alpn"); alpn != "" {
			tls["alpn"] = strings.Split(alpn, ",")
		}
		stream["tlsSettings"] = tls
	case "none":
		if network != "xhttp" {
			return Config{}, fmt.Errorf("unprotected client transport is not supported")
		}
	default:
		return Config{}, fmt.Errorf("unsupported client security")
	}
	if network == "xhttp" {
		stream["xhttpSettings"] = map[string]any{"path": q.Get("path"), "mode": q.Get("mode")}
	}
	encryption := q.Get("encryption")
	if encryption == "" {
		return Config{}, fmt.Errorf("client encryption setting is required")
	}
	// Xray 26.12.22 removed the nested "vnext" form; the flat one works since 25.9.
	settings := map[string]any{"address": u.Hostname(), "port": port, "id": u.User.Username(), "encryption": encryption}
	if flow := q.Get("flow"); flow != "" {
		settings["flow"] = flow
	}
	return newConfig(u.Fragment, "vless", settings, stream), nil
}

// fromHysteria2 accepts only the links that xraykeeper makes: a checked certificate and no obfuscation.
func fromHysteria2(u *url.URL, port int, q url.Values) (Config, error) {
	if q.Get("sni") == "" || q.Get("alpn") != "h3" {
		return Config{}, fmt.Errorf("incomplete Hysteria2 client parameters")
	}
	if q.Get("obfs") != "" || q.Get("insecure") != "" || q.Get("pinSHA256") != "" {
		return Config{}, fmt.Errorf("unsupported Hysteria2 client parameters")
	}
	return newConfig(u.Fragment, "hysteria", map[string]any{"version": 2, "address": u.Hostname(), "port": port}, map[string]any{
		"network": "hysteria", "security": "tls",
		"tlsSettings":      map[string]any{"serverName": q.Get("sni"), "alpn": []string{"h3"}},
		"hysteriaSettings": map[string]any{"version": 2, "auth": u.User.Username()},
	}), nil
}

func newConfig(remarks, protocol string, settings, stream map[string]any) Config {
	return Config{
		Remarks: remarks,
		Log:     map[string]any{"loglevel": "none", "access": "none", "error": "none"},
		Outbounds: []map[string]any{{
			"tag": "vpn", "protocol": protocol,
			"settings":       settings,
			"streamSettings": stream,
		}},
	}
}

func (c Config) JSON() ([]byte, error) { return json.MarshalIndent(c, "", "  ") }
