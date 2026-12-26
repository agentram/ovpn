package subscription

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"xraykeeper/internal/clientcfg"
)

// Values of the "format" parameter of a subscription link. Every other value gets the list.
const (
	formatList   = "base64"
	formatMihomo = "mihomo"
	formatXray   = "xray"
	formatPage   = "page"
)

// probeURL answers 204 with an empty body. Apps measure through each server how long it takes.
const probeURL = "https://www.gstatic.com/generate_204"

// requestFormat chooses the answer for a subscription link. In doubt it is the list of links that
// every app got before there were other formats.
func requestFormat(r *http.Request) string {
	switch format := r.URL.Query().Get("format"); format {
	case formatList, formatMihomo, formatXray, formatPage:
		return format
	case "":
	default:
		return formatList
	}
	if opensPage(r) {
		return formatPage
	}
	// These apps import only a complete Mihomo profile and refuse the list. FlClash names itself
	// clash-verge too. The core ("clash.meta/...") reads the list as a provider, so it keeps it.
	agent := r.UserAgent()
	if strings.HasPrefix(agent, "ClashMetaForAndroid/") || strings.Contains(agent, "clash-verge") {
		return formatMihomo
	}
	return formatList
}

// opensPage reports whether a person opened the link in a browser. Browsers add the Sec-Fetch
// headers to every page that they open over HTTPS. "Accept: text/html" or a browser's
// User-Agent proves nothing: HTTP libraries and apps send them too.
func opensPage(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" &&
		strings.HasPrefix(r.UserAgent(), "Mozilla/") && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// profile is an active entry in the terms of a client configuration.
type profile struct {
	name   string
	plain  bool // plain XHTTP, which newer apps refuse
	link   *url.URL
	config clientcfg.Config
}

func activeProfiles(entries []Entry, now time.Time) []profile {
	var out []profile
	for _, entry := range entries {
		if entry.ExpiresAt != nil && !now.Before(*entry.ExpiresAt) {
			continue
		}
		link, err := url.Parse(entry.Link)
		if err != nil {
			continue
		}
		config, err := clientcfg.FromLink(entry.Link)
		if err != nil {
			continue
		}
		out = append(out, profile{name: printable(link.Fragment), plain: plainXHTTP(entry.Link), link: link, config: config})
	}
	return out
}

// printable drops characters that YAML refuses, such as DEL and other control characters.
func printable(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar || r == '\ufeff' {
			return -1
		}
		return r
	}, name))
	if name == "" {
		return "VPN"
	}
	return name
}

// uniqueNames numbers repeated names. Mihomo refuses a profile with two proxies of one name.
func uniqueNames(profiles []profile, reserved ...string) []string {
	used := map[string]bool{}
	for _, name := range reserved {
		used[name] = true
	}
	names := make([]string, len(profiles))
	for i, p := range profiles {
		name := p.name
		for n := 2; used[name]; n++ {
			name = p.name + " " + strconv.Itoa(n)
		}
		used[name], names[i] = true, name
	}
	return names
}

const (
	mihomoSelect = "VPN"
	mihomoAuto   = "Auto"
)

// mihomoProfile is a complete profile for apps on Mihomo: the fastest server is chosen by itself,
// and a person can choose another one. All profiles of the server work in Mihomo 1.19.35.
func mihomoProfile(entries []Entry, now time.Time) ([]byte, error) {
	profiles := activeProfiles(entries, now)
	if len(profiles) == 0 {
		return nil, ErrNotFound
	}
	names := uniqueNames(profiles, mihomoSelect, mihomoAuto, "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE", "GLOBAL")
	proxies := make([]any, len(profiles))
	var protected, plain []string
	for i, p := range profiles {
		proxies[i] = mihomoProxy(names[i], p.link)
		if p.plain {
			plain = append(plain, names[i])
		} else {
			protected = append(protected, names[i])
		}
	}
	// Plain XHTTP has no encryption of its own. It is never chosen without the person while there
	// is another profile, and the first choice of the group is the one in use after the import.
	measured := protected
	if len(protected) == 0 {
		measured = plain
	}
	choices, groups := slices.Concat(protected, plain), []any{}
	if len(measured) > 1 {
		choices = append([]string{mihomoAuto}, choices...)
		groups = append(groups, map[string]any{"name": mihomoAuto, "type": "url-test", "proxies": measured,
			"url": probeURL, "interval": 300, "tolerance": 50})
	}
	groups = append([]any{map[string]any{"name": mihomoSelect, "type": "select", "proxies": choices}}, groups...)
	rules := []any{}
	for _, network := range []string{"10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"} {
		rules = append(rules, "IP-CIDR,"+network+",DIRECT,no-resolve")
	}
	for _, network := range []string{"::1/128", "fc00::/7", "fe80::/10"} {
		rules = append(rules, "IP-CIDR6,"+network+",DIRECT,no-resolve")
	}
	rules = append(rules, "MATCH,"+mihomoSelect)

	var out bytes.Buffer
	out.WriteString("mode: rule\n")
	for _, section := range []struct {
		name  string
		items []any
	}{{"proxies", proxies}, {"proxy-groups", groups}, {"rules", rules}} {
		out.WriteString(section.name + ":\n")
		for _, item := range section.items {
			// A line of JSON is also YAML, so every name is quoted correctly.
			line, err := plainJSON(item, "")
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&out, "  - %s\n", line)
		}
	}
	return out.Bytes(), nil
}

func mihomoProxy(name string, link *url.URL) map[string]any {
	q := link.Query()
	port, _ := strconv.Atoi(link.Port())
	if link.Scheme != "vless" {
		return map[string]any{"name": name, "type": "hysteria2", "server": link.Hostname(), "port": port,
			"password": link.User.Username(), "sni": q.Get("sni"), "alpn": strings.Split(q.Get("alpn"), ",")}
	}
	proxy := map[string]any{"name": name, "type": "vless", "server": link.Hostname(), "port": port,
		"uuid": link.User.Username(), "udp": true, "network": q.Get("type")}
	if flow := q.Get("flow"); flow != "" {
		proxy["flow"] = flow
	}
	if encryption := q.Get("encryption"); encryption != "none" {
		proxy["encryption"] = encryption
	}
	if q.Get("type") == "xhttp" {
		proxy["xhttp-opts"] = map[string]any{"path": q.Get("path"), "mode": q.Get("mode")}
	}
	if security := q.Get("security"); security == "tls" || security == "reality" {
		proxy["tls"], proxy["servername"], proxy["client-fingerprint"] = true, q.Get("sni"), q.Get("fp")
		if alpn := q.Get("alpn"); alpn != "" {
			proxy["alpn"] = strings.Split(alpn, ",")
		}
		if security == "reality" {
			// Xray since 26.9.8 refuses a REALITY client without the post-quantum key.
			proxy["reality-opts"] = map[string]any{"public-key": q.Get("pbk"), "short-id": q.Get("sid"), "support-x25519mlkem768": true}
		}
	}
	return proxy
}

// xrayProfiles leaves plain XHTTP out: Xray refuses a whole configuration with plain XHTTP to a
// public address.
func xrayProfiles(entries []Entry, now time.Time) []profile {
	return slices.DeleteFunc(activeProfiles(entries, now), func(p profile) bool { return p.plain })
}

// xrayConfigs is a list of complete Xray configurations, one for each profile. With several
// profiles the first one measures all of them and uses the fastest.
func xrayConfigs(entries []Entry, now time.Time) ([]byte, error) {
	profiles := xrayProfiles(entries, now)
	if len(profiles) == 0 {
		return nil, ErrNotFound
	}
	names := uniqueNames(profiles, mihomoAuto)
	var configs []any
	if len(profiles) > 1 {
		var outbounds []map[string]any
		for i, p := range profiles {
			outbound := p.config.Outbounds[0]
			tagged := map[string]any{}
			for key, value := range outbound {
				tagged[key] = value
			}
			tagged["tag"] = fmt.Sprintf("vpn-%03d", i+1)
			outbounds = append(outbounds, tagged)
		}
		config := xrayConfig(mihomoAuto, outbounds, map[string]any{
			"domainStrategy": "AsIs",
			"balancers": []any{map[string]any{"tag": "auto", "selector": []string{"vpn-"},
				"strategy": map[string]any{"type": "leastPing"}, "fallbackTag": outbounds[0]["tag"]}},
			"rules": []any{map[string]any{"type": "field", "network": "tcp,udp", "balancerTag": "auto"}},
		})
		config["observatory"] = map[string]any{"subjectSelector": []string{"vpn-"}, "probeURL": probeURL,
			"probeInterval": "5m", "enableConcurrency": true}
		configs = append(configs, config)
	}
	for i, p := range profiles {
		configs = append(configs, xrayConfig(names[i], p.config.Outbounds, map[string]any{
			"domainStrategy": "AsIs",
			"rules":          []any{map[string]any{"type": "field", "network": "tcp,udp", "outboundTag": "vpn"}},
		}))
	}
	return plainJSON(configs, "  ")
}

// xrayConfig adds the local ports that apps use by default. v2rayNG takes a configuration only
// with inbounds, outbounds and routing.
func xrayConfig(name string, outbounds []map[string]any, routing map[string]any) map[string]any {
	return map[string]any{
		"remarks": name,
		"log":     map[string]any{"loglevel": "none", "access": "none", "error": "none"},
		"inbounds": []any{
			map[string]any{"tag": "socks", "listen": "127.0.0.1", "port": 10808, "protocol": "socks",
				"settings": map[string]any{"auth": "noauth", "udp": true}},
			map[string]any{"tag": "http", "listen": "127.0.0.1", "port": 10809, "protocol": "http"},
		},
		"outbounds": outbounds,
		"routing":   routing,
	}
}

func plainJSON(value any, indent string) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", indent)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(out.Bytes()), nil
}
