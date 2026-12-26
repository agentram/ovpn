package subscription

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/xtls/xray-core/app/dispatcher"
	_ "github.com/xtls/xray-core/app/log"
	_ "github.com/xtls/xray-core/app/observatory"
	_ "github.com/xtls/xray-core/app/proxyman/inbound"
	_ "github.com/xtls/xray-core/app/proxyman/outbound"
	_ "github.com/xtls/xray-core/app/router"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf"
	_ "github.com/xtls/xray-core/proxy/http"
	_ "github.com/xtls/xray-core/proxy/hysteria"
	_ "github.com/xtls/xray-core/proxy/socks"
	_ "github.com/xtls/xray-core/proxy/vless/outbound"
	_ "github.com/xtls/xray-core/transport/internet/hysteria"
	_ "github.com/xtls/xray-core/transport/internet/reality"
	_ "github.com/xtls/xray-core/transport/internet/splithttp"
	_ "github.com/xtls/xray-core/transport/internet/tls"
)

// fixtureKey has the form of an X25519 public key: the bytes 1 to 32.
var fixtureKey = func() string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 1)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}()

var (
	visionLink   = "vless://11111111-1111-1111-1111-111111111111@192.0.2.10:443?security=reality&encryption=none&pbk=" + fixtureKey + "&fp=firefox&type=tcp&flow=xtls-rprx-vision&sni=www.example.test&sid=0123456789abcdef&spx=%2Fassets%2Fa.js#VPN"
	tlsLink      = "vless://11111111-1111-1111-1111-111111111111@vpn.example.test:443?security=tls&encryption=none&fp=firefox&type=tcp&flow=xtls-rprx-vision&sni=vpn.example.test&alpn=http%2F1.1&headerType=none#%F0%9F%87%A9%F0%9F%87%AA%20Berlin%20%22A%22"
	encXHTTPLink = "vless://11111111-1111-1111-1111-111111111111@192.0.2.10:13180?security=none&encryption=mlkem768x25519plus.native.0rtt." + fixtureKey + "&type=xhttp&path=%2F&mode=auto&flow=xtls-rprx-vision#VPN"
	bareLink     = "vless://11111111-1111-1111-1111-111111111111@192.0.2.10:13179?security=none&encryption=none&type=xhttp&path=%2F&mode=auto#Plain"
)

const xhttpRealityPath = "/0123456789abcdef"

var (
	xhttpRealityLink = strings.NewReplacer("type=tcp&flow=xtls-rprx-vision", "type=xhttp&path=%2F0123456789abcdef&mode=auto", "#VPN", "#XHTTP").Replace(visionLink)
	hysteria2Link    = "hysteria2://11111111-1111-1111-1111-111111111111@vpn.example.test:443/?sni=vpn.example.test&alpn=h3#Hysteria2"
)

var allProfiles = []Entry{{Link: visionLink, NodeID: 1}, {Link: tlsLink, NodeID: 2}, {Link: encXHTTPLink, NodeID: 1}, {Link: bareLink, NodeID: 1}}

func TestMihomoProfile(t *testing.T) {
	raw, err := mihomoProfile(allProfiles, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sections, section := map[string][]json.RawMessage{}, ""
	for i, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if item, ok := strings.CutPrefix(line, "  - "); ok {
			if !json.Valid([]byte(item)) {
				t.Fatalf("line %d is not JSON: %s", i, item)
			}
			sections[section] = append(sections[section], json.RawMessage(item))
		} else {
			section = strings.TrimSuffix(line, ":")
		}
	}
	type proxy struct {
		Name, Type, Server, UUID, Network, Flow, Servername, Encryption string
		Port                                                            int
		TLS                                                             bool
		Fingerprint                                                     string            `json:"client-fingerprint"`
		Reality                                                         map[string]any    `json:"reality-opts"`
		XHTTP                                                           map[string]string `json:"xhttp-opts"`
		ALPN                                                            []string
	}
	var proxies []proxy
	var names []string
	for _, item := range sections["proxies"] {
		var p proxy
		if err := json.Unmarshal(item, &p); err != nil {
			t.Fatal(err)
		}
		proxies, names = append(proxies, p), append(names, p.Name)
	}
	// "VPN" is the name of the group, and Mihomo refuses two proxies of one name.
	if want := []string{"VPN 2", `🇩🇪 Berlin "A"`, "VPN 3", "Plain"}; !slices.Equal(names, want) {
		t.Fatalf("names = %q", names)
	}
	if p := proxies[0]; !p.TLS || p.Servername != "www.example.test" || p.Fingerprint != "firefox" || p.Flow != "xtls-rprx-vision" ||
		p.Reality["public-key"] != fixtureKey || p.Reality["short-id"] != "0123456789abcdef" || p.Reality["support-x25519mlkem768"] != true {
		t.Errorf("REALITY: %+v", p)
	}
	if p := proxies[1]; !p.TLS || p.Reality != nil || p.Server != "vpn.example.test" || !slices.Equal(p.ALPN, []string{"http/1.1"}) || p.Encryption != "" {
		t.Errorf("TLS: %+v", p)
	}
	if p := proxies[2]; p.TLS || p.Network != "xhttp" || p.Port != 13180 || p.XHTTP["path"] != "/" || !strings.HasPrefix(p.Encryption, "mlkem768x25519plus.") {
		t.Errorf("XHTTP: %+v", p)
	}
	var groups []struct {
		Name, Type, URL string
		Proxies         []string
	}
	for _, item := range sections["proxy-groups"] {
		groups = append(groups, struct {
			Name, Type, URL string
			Proxies         []string
		}{})
		if err := json.Unmarshal(item, &groups[len(groups)-1]); err != nil {
			t.Fatal(err)
		}
	}
	// Plain XHTTP is offered, but only a person can choose it.
	if len(groups) != 2 || groups[0].Type != "select" || !slices.Equal(groups[0].Proxies, append([]string{"Auto"}, names...)) ||
		groups[1].Name != "Auto" || groups[1].Type != "url-test" || groups[1].URL != probeURL || !slices.Equal(groups[1].Proxies, names[:3]) {
		t.Fatalf("groups = %+v", groups)
	}
	if rules := sections["rules"]; string(rules[len(rules)-1]) != `"MATCH,VPN"` {
		t.Fatalf("rules = %s", rules)
	}
	for _, network := range []string{"::1/128", "fc00::/7", "fe80::/10"} {
		if !slices.ContainsFunc(sections["rules"], func(rule json.RawMessage) bool {
			return string(rule) == `"IP-CIDR6,`+network+`,DIRECT,no-resolve"`
		}) {
			t.Errorf("%s goes through the VPN", network)
		}
	}
	for name, tc := range map[string]struct {
		entries []Entry
		want    string
	}{
		"one server":                      {allProfiles[:1], `"proxies":["VPN 2"]`},
		"plain XHTTP is not a choice":     {[]Entry{{Link: bareLink}, {Link: visionLink}}, `"proxies":["VPN 2","Plain"]`},
		"plain XHTTP of a server is late": {[]Entry{{Link: bareLink}, {Link: visionLink}, {Link: tlsLink}}, `"proxies":["Auto","VPN 2","🇩🇪 Berlin \"A\"","Plain"]`},
	} {
		raw, err := mihomoProfile(tc.entries, time.Now())
		if err != nil || !strings.Contains(string(raw), tc.want) || strings.Contains(string(raw), "url-test") != strings.Contains(tc.want, "Auto") {
			t.Errorf("%s: %v\n%s", name, err, raw)
		}
	}
	// Nothing else is left to choose from.
	raw, err = mihomoProfile([]Entry{{Link: bareLink}, {Link: bareLink}}, time.Now())
	if err != nil || !strings.Contains(string(raw), `"proxies":["Plain","Plain 2"],"tolerance"`) {
		t.Errorf("only plain XHTTP: %v\n%s", err, raw)
	}
}

func TestXrayConfigsLoadInPinnedCore(t *testing.T) {
	raw, err := xrayConfigs(allProfiles, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var configs []json.RawMessage
	if err := json.Unmarshal(raw, &configs); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range configs {
		var name struct{ Remarks string }
		var config conf.Config
		if json.Unmarshal(item, &name) != nil || json.Unmarshal(item, &config) != nil {
			t.Fatalf("not an Xray configuration: %s", item)
		}
		names = append(names, name.Remarks)
		built, err := config.Build()
		if err != nil {
			t.Fatalf("%s: %v", name.Remarks, err)
		}
		// New checks the balancer and the measurements together; nothing is started.
		instance, err := core.New(built)
		if err != nil {
			t.Fatalf("%s: %v", name.Remarks, err)
		}
		_ = instance.Close()
	}
	if want := []string{"Auto", "VPN", `🇩🇪 Berlin "A"`, "VPN 2"}; !slices.Equal(names, want) {
		t.Fatalf("names = %q", names)
	}
	for _, want := range []string{`"type": "leastPing"`, `"fallbackTag": "vpn-001"`, `"inbounds"`, `"routing"`} {
		if !strings.Contains(string(configs[0]), want) {
			t.Errorf("the automatic choice lacks %s", want)
		}
	}
	if strings.Contains(string(raw), "13179") {
		t.Error("plain XHTTP makes Xray refuse the configuration")
	}
	if single, err := xrayConfigs(allProfiles[:1], time.Now()); err != nil || strings.Contains(string(single), "leastPing") {
		t.Fatal("one server needs no automatic choice")
	}
}

func TestSubscriptionFormats(t *testing.T) {
	_, store, handler := openFixture(t)
	_, path := managedFixture(t, store, allProfiles, nil)
	for _, tc := range []struct{ query, agent, contentType, contains string }{
		{"?format=mihomo", "", "text/yaml; charset=utf-8", "proxy-groups:"},
		{"", "clash-verge/v2.4.0", "text/yaml; charset=utf-8", "proxy-groups:"},
		{"", "FlClash/v0.8.90 clash-verge Platform/android", "text/yaml; charset=utf-8", "proxy-groups:"},
		{"", "ClashMetaForAndroid/2.11.20", "text/yaml; charset=utf-8", "proxy-groups:"},
		{"?format=xray", "", "application/json; charset=utf-8", `"leastPing"`},
	} {
		got := requestAs(handler, http.MethodGet, path+tc.query, map[string]string{"User-Agent": tc.agent})
		if got.Code != 200 || got.Header().Get("Content-Type") != tc.contentType || !strings.Contains(got.Body.String(), tc.contains) ||
			got.Header().Get("Profile-Update-Interval") != "6" || got.Header().Get("Ovpn-Subscription-Revision") == "" {
			t.Errorf("%s %s: %d %v", tc.query, tc.agent, got.Code, got.Header())
		}
		// The link of a new subscription leaves plain XHTTP out in every format.
		if strings.Contains(got.Body.String(), "13179") {
			t.Errorf("%s lists plain XHTTP", tc.query)
		}
	}

	_, plain := managedFixture(t, store, []Entry{{Link: bareLink}}, nil)
	if got := requestAs(handler, http.MethodGet, plain+"?format=xray", nil); got.Code != http.StatusNotAcceptable || got.Body.Len() != 0 {
		t.Errorf("only plain XHTTP for Xray: %d %s", got.Code, got.Body)
	}
	_, empty := managedFixture(t, store, []Entry{{Link: visionLink, ExpiresAt: new(time.Time)}}, nil)
	for _, format := range []string{"mihomo", "xray"} {
		if got := requestAs(handler, http.MethodGet, empty+"?format="+format, nil); got.Code != http.StatusNoContent {
			t.Errorf("%s without profiles: %d", format, got.Code)
		}
	}
}

func TestTitleCannotAddParameters(t *testing.T) {
	_, store, handler := openFixture(t)
	id, token, err := store.Publish("", "alice", `a;filename=b.exe, =:@"é`, []Entry{{Link: visionLink}}, false)
	if err != nil {
		t.Fatal(err)
	}
	got := requestAs(handler, http.MethodGet, "/sub/"+id+"/"+token+"?format=mihomo", nil).Header().Get("Content-Disposition")
	if want := "attachment; filename*=UTF-8''a%3Bfilename%3Db.exe%2C%20%3D%3A%40%22%C3%A9"; got != want {
		t.Fatalf("Content-Disposition = %s", got)
	}
}

func TestInfoHeaders(t *testing.T) {
	dir, store, handler := openFixture(t)
	id, path := managedFixture(t, store, []Entry{{Link: fixtureLink}}, nil)
	info := Info{SupportURL: "https://t.me/example", PageURL: "https://example.test/vpn", Announce: "Работы в воскресенье"}
	if changed, err := store.SetInfo(id, info); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, err := store.SetInfo(id, info); err != nil || changed {
		t.Fatal("the same values count as a change")
	}
	// A refresh keeps them.
	if _, _, err := store.PublishManaged(id, "fixture", tokenHash("managed-identity"), []Entry{{Link: fixtureLink}}, nil, false, false); err != nil {
		t.Fatal(err)
	}
	got := request(handler, http.MethodGet, path).Header()
	if got.Get("Support-Url") != info.SupportURL || got.Get("Profile-Web-Page-Url") != info.PageURL ||
		got.Get("Announce") != "base64:0KDQsNCx0L7RgtGLINCyINCy0L7RgdC60YDQtdGB0LXQvdGM0LU=" {
		t.Fatalf("headers = %v", got)
	}
	bundle, err := store.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	// A damaged value must not take the profiles away.
	bundle.Info = &Info{SupportURL: "javascript:alert(1)"}
	if err := store.write(bundle); err != nil {
		t.Fatal(err, dir)
	}
	if answer := request(handler, http.MethodGet, path); answer.Code != 200 || answer.Header().Get("Support-Url") != "" {
		t.Fatal("a damaged contact changed more than itself")
	}
	if _, err := store.SetInfo(id, Info{}); err != nil {
		t.Fatal(err)
	}
	if bundle, _ := store.Read(id); bundle.Info != nil {
		t.Fatal("removed values stay in the bundle")
	}
}

func TestInfoLimits(t *testing.T) {
	for _, address := range []string{"http://example.test", "t.me/example", "https://", "https://user:pass@example.test/", "https://пример.test/",
		"https://example.test/a b", "https://example.test/\r\nX: y", "javascript:alert(1)", "https://example.test/" + strings.Repeat("a", 512)} {
		if ValidateInfoURL(address) == nil {
			t.Errorf("accepted %q", address)
		}
	}
	if err := ValidateAnnounce(strings.Repeat("я", MaxAnnounceLength)); err != nil {
		t.Error(err)
	}
	for _, text := range []string{" ", "two\nlines", "\xff", strings.Repeat("я", MaxAnnounceLength+1)} {
		if ValidateAnnounce(text) == nil {
			t.Errorf("accepted %q", text)
		}
	}
}

func TestNewProfilesInEveryFormat(t *testing.T) {
	entries := []Entry{{Link: visionLink}, {Link: xhttpRealityLink}, {Link: hysteria2Link}}
	profiles := activeProfiles(entries, time.Now())
	if len(profiles) != 3 {
		t.Fatalf("%d profiles", len(profiles))
	}
	xhttp := mihomoProxy("XHTTP", profiles[1].link)
	if opts := xhttp["xhttp-opts"].(map[string]any); xhttp["network"] != "xhttp" || xhttp["reality-opts"] == nil || xhttp["flow"] != nil || opts["path"] != xhttpRealityPath {
		t.Errorf("XHTTP + REALITY: %v", xhttp)
	}
	got, err := plainJSON(mihomoProxy("Hysteria2", profiles[2].link), "")
	want := `{"alpn":["h3"],"name":"Hysteria2","password":"11111111-1111-1111-1111-111111111111","port":443,"server":"vpn.example.test","sni":"vpn.example.test","type":"hysteria2"}`
	if err != nil || string(got) != want {
		t.Errorf("Hysteria2: %s, %v", got, err)
	}

	raw, err := xrayConfigs(entries, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var configs []conf.Config
	if err := json.Unmarshal(raw, &configs); err != nil || len(configs) != 4 {
		t.Fatalf("%d configurations, %v", len(configs), err)
	}
	for i, config := range configs {
		built, err := config.Build()
		if err != nil {
			t.Fatalf("configuration %d: %v", i, err)
		}
		instance, err := core.New(built)
		if err != nil {
			t.Fatalf("configuration %d: %v", i, err)
		}
		_ = instance.Close()
	}
}

func TestTunnelAppGetsOnlyKnownLinks(t *testing.T) {
	_, store, handler := openFixture(t)
	decode := func(path string, headers map[string]string) (int, string, http.Header) {
		w := requestAs(handler, http.MethodGet, path, headers)
		raw, err := base64.StdEncoding.DecodeString(w.Body.String())
		if err != nil {
			t.Fatal(err)
		}
		return w.Code, string(raw), w.Header()
	}
	tunnel := map[string]string{"Accept": "text/plain"}
	newTunnel := map[string]string{"Accept": "text/plain; links=hysteria2"}
	_, path := managedFixture(t, store, []Entry{{Link: visionLink}, {Link: hysteria2Link}}, nil)
	_, all, header := decode(path, nil)
	if all != visionLink+"\n"+hysteria2Link+"\n" {
		t.Fatalf("other apps get %q", all)
	}
	_, known, tunnelHeader := decode(path, tunnel)
	if known != visionLink+"\n" || tunnelHeader.Get("Ovpn-Subscription-Revision") != header.Get("Ovpn-Subscription-Revision") {
		t.Fatalf("XrayKeeper Tunnel gets %q", known)
	}
	if _, known, _ := decode(path, newTunnel); known != all {
		t.Fatalf("a version that knows Hysteria2 gets %q", known)
	}
	_, only := managedFixture(t, store, []Entry{{Link: hysteria2Link}}, nil)
	if code, _, header := decode(only, tunnel); code != http.StatusNoContent || header.Get("Ovpn-Subscription-State") != "empty" {
		t.Fatalf("no known link: %d", code)
	}

	invites, err := OpenInvites(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer invites.Close()
	handler.invites = invites
	id, _, err := store.PublishManaged("", "bob", managedKey, []Entry{{Link: visionLink}, {Link: hysteria2Link}}, nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := store.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	invite, err := invites.Issue(bundle, "https://vpn.example.test", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, code, _ := strings.Cut(invite, "#")
	session := newToken()
	if err := invites.redeem(store, code, session, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, known, _ := decode("/device/"+tokenHash(code)+"/"+session, nil); known != visionLink+"\n" {
		t.Fatalf("a device with a code gets %q", known)
	}
	if _, known, _ := decode("/device/"+tokenHash(code)+"/"+session, newTunnel); known != all {
		t.Fatalf("a new version with a code gets %q", known)
	}
	bundle.Entries = []Entry{{Link: hysteria2Link}}
	if _, err := invites.Issue(bundle, "https://vpn.example.test", time.Now(), time.Hour); err == nil {
		t.Fatal("made a code for a list that the app cannot use")
	}
}
