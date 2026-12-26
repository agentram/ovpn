package xraycfg

import (
	"encoding/json"
	"strings"
	"testing"

	"xraykeeper/internal/model"
)

func newProfilesSpec(profiles ...string) Spec {
	return Spec{
		Domain: "vpn.example.net", RealityPrivateKey: "private", RealityPublicKey: "public",
		RealityServerName: "target.example.net", RealityTarget: "target.example.net:443", ShortIDs: []string{"abcd"},
		EnabledProfiles: profiles,
		Users:           []model.User{{Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@example.net", Enabled: true}},
	}
}

func renderInbounds(t *testing.T, spec Spec) map[string]map[string]any {
	t.Helper()
	raw, err := RenderServerJSON(spec)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct{ Inbounds []map[string]any }
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, inbound := range cfg.Inbounds {
		out[inbound["tag"].(string)] = inbound
	}
	return out
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestXHTTPRealitySharesPort443WithReality(t *testing.T) {
	got := renderInbounds(t, newProfilesSpec("tcp", "xhttp-reality"))
	if text := jsonText(t, got["vless-reality"]["settings"]); !strings.Contains(text, `"fallbacks":[{"dest":"@xraykeeper-xhttp","xver":2}]`) {
		t.Fatalf("REALITY inbound has no way to XHTTP: %s", text)
	}
	inbound := got["vless-xhttp-reality"]
	if _, port := inbound["port"]; port || inbound["listen"] != "@xraykeeper-xhttp" {
		t.Fatalf("XHTTP inbound listens on %v:%v", inbound["listen"], inbound["port"])
	}
	stream := jsonText(t, inbound["streamSettings"])
	if !strings.Contains(stream, `"acceptProxyProtocol":true`) || strings.Contains(stream, "realitySettings") {
		t.Fatalf("stream = %s", stream)
	}
	if strings.Contains(jsonText(t, inbound["settings"]), "flow") {
		t.Fatal("XHTTP users must have no flow")
	}

	alone := renderInbounds(t, newProfilesSpec("tcp"))["vless-reality"]
	if _, ok := alone["settings"].(map[string]any)["fallbacks"]; ok {
		t.Fatal("REALITY inbound changed while XHTTP is off")
	}
}

func TestXHTTPRealityHasItsOwnPort(t *testing.T) {
	for port, profiles := range map[float64][]string{443: {"xhttp-reality"}, 8443: {"tls", "xhttp-reality"}} {
		inbound := renderInbounds(t, newProfilesSpec(profiles...))["vless-xhttp-reality"]
		stream := inbound["streamSettings"].(map[string]any)
		if inbound["port"] != port || inbound["listen"] != "0.0.0.0" || stream["security"] != "reality" || stream["network"] != "xhttp" {
			t.Errorf("%v: inbound = %v", profiles, inbound)
		}
	}
	spec := newProfilesSpec("xhttp-reality")
	spec.RealityPublicKey = ""
	if _, err := RenderServerJSON(spec); err == nil {
		t.Fatal("rendered a path without the public key")
	}
}

func TestXHTTPRealityOfAnEntryGoesToThePool(t *testing.T) {
	spec := newProfilesSpec("tcp", "xhttp-reality")
	spec.Role, spec.ProxyPreset, spec.ProxyRelay = model.ServerRoleProxy, model.ProxyPresetRU, &ProxyRelay{Closed: true}
	raw, err := RenderServerJSON(spec)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Routing struct{ Rules []map[string]any }
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	last := cfg.Routing.Rules[len(cfg.Routing.Rules)-1]
	if text := jsonText(t, last); !strings.Contains(text, `"inboundTag":["vless-reality","vless-xhttp-reality"]`) || last["outboundTag"] != "foreign-pool" {
		t.Fatalf("pool rule = %s", text)
	}
}

func TestXHTTPRealityPathIsStable(t *testing.T) {
	path := XHTTPPath(model.TransportProfileXHTTPReality, "public")
	if len(path) != 17 || path != XHTTPPath(model.TransportProfileXHTTPReality, " public ") || path == XHTTPPath(model.TransportProfileXHTTPReality, "other") {
		t.Fatalf("path = %q", path)
	}
	standard, urlSafe := strings.Repeat("+/+/", 10)+"+/8=", strings.Repeat("-_-_", 10)+"-_8"
	if XHTTPPath(model.TransportProfileXHTTPReality, standard) != XHTTPPath(model.TransportProfileXHTTPReality, urlSafe) {
		t.Fatal("the spelling of the key changes the path")
	}
}

func TestXHTTPTLSBehindTheTLSProfile(t *testing.T) {
	got := renderInbounds(t, newProfilesSpec("tls", "xhttp-tls"))
	outer := got["vless-tcp-tls-selfsni-web"]
	if text := jsonText(t, outer); !strings.Contains(text, `"fallbacks":[{"dest":"xraykeeper-web:8081","xver":1}]`) || !strings.Contains(text, `"alpn":["h2","http/1.1"]`) {
		t.Fatalf("outer inbound = %s", text)
	}
	inbound := got["vless-xhttp-tls"]
	text := jsonText(t, inbound)
	path := XHTTPPath(model.TransportProfileXHTTPTLS, "public")
	if inbound["port"] != float64(XHTTPTLSPort) || !strings.Contains(text, path) || !strings.Contains(text, `"trustedXForwardedFor":["X-Forwarded-For"]`) || strings.Contains(text, "flow") {
		t.Fatalf("inbound = %s", text)
	}
	if path == XHTTPPath(model.TransportProfileXHTTPReality, "public") {
		t.Fatal("both XHTTP profiles have the same path")
	}
	alone := jsonText(t, renderInbounds(t, newProfilesSpec("tls"))["vless-tcp-tls-selfsni-web"])
	if !strings.Contains(alone, `"fallbacks":[{"dest":"xraykeeper-web:8080"}]`) || !strings.Contains(alone, `"alpn":["http/1.1"]`) {
		t.Fatalf("the TLS profile changed while XHTTP is off: %s", alone)
	}
	if _, err := RenderServerJSON(newProfilesSpec("tcp", "xhttp-tls")); err == nil || !strings.Contains(err.Error(), "works only next to") {
		t.Fatalf("without the TLS profile: %v", err)
	}
}

func TestHysteria2Inbound(t *testing.T) {
	inbound := renderInbounds(t, newProfilesSpec("tcp", "hy2"))["hysteria2"]
	if got := jsonText(t, inbound["settings"]); got != `{"clients":[{"auth":"11111111-1111-1111-1111-111111111111","email":"alice@example.net"}],"version":2}` {
		t.Fatalf("settings = %s", got)
	}
	stream := jsonText(t, inbound["streamSettings"])
	for _, want := range []string{`"alpn":["h3"]`, DefaultTLSSelfSNICertFile, DefaultTLSSelfSNIKeyFile, `"type":"string"`, `"statusCode":200`} {
		if !strings.Contains(stream, want) {
			t.Errorf("stream has no %s: %s", want, stream)
		}
	}
	stream = jsonText(t, renderInbounds(t, newProfilesSpec("tls", "hy2"))["hysteria2"]["streamSettings"])
	if !strings.Contains(stream, `"masquerade":{"type":"proxy","url":"http://xraykeeper-web:8080"}`) {
		t.Fatalf("stream = %s", stream)
	}
}

func TestHysteria2Refusals(t *testing.T) {
	spec := newProfilesSpec("tcp", "hy2")
	spec.Domain = ""
	if _, err := RenderServerJSON(spec); err == nil || !strings.Contains(err.Error(), "requires server domain") {
		t.Fatalf("without a domain: %v", err)
	}
	spec = newProfilesSpec("tcp", "hy2")
	spec.Role, spec.ProxyPreset, spec.ProxyRelay = model.ServerRoleProxy, model.ProxyPresetRU, &ProxyRelay{Closed: true}
	if _, err := RenderServerJSON(spec); err == nil || !strings.Contains(err.Error(), "only supported on vpn servers") {
		t.Fatalf("on a proxy: %v", err)
	}
}

func TestLinksOfNewProfiles(t *testing.T) {
	in := LinkInput{Address: "vpn.example.net", UUID: "11111111-1111-1111-1111-111111111111", ServerName: "target.example.net", Password: "public", ShortID: "abcd", Label: "alice", SpiderX: "/a"}
	in.Profile = model.TransportProfileXHTTPReality
	want := "vless://11111111-1111-1111-1111-111111111111@vpn.example.net:443?security=reality&encryption=none&pbk=public&fp=firefox&type=xhttp&path=%2F" +
		XHTTPPath(model.TransportProfileXHTTPReality, "public")[1:] + "&mode=auto&sni=target.example.net&sid=abcd&spx=%2Fa&support-x25519mlkem768=true#alice"
	if got := BuildVLESSLink(in); got != want {
		t.Fatalf("link = %s, want %s", got, want)
	}
	in.Profile, in.ServerName = model.TransportProfileXHTTPTLS, "vpn.example.net"
	want = "vless://11111111-1111-1111-1111-111111111111@vpn.example.net:443?security=tls&encryption=none&fp=firefox&type=xhttp&path=%2F" +
		XHTTPPath(model.TransportProfileXHTTPTLS, "public")[1:] + "&mode=auto&sni=vpn.example.net&alpn=h2#alice"
	if got := BuildVLESSLink(in); got != want {
		t.Fatalf("link = %s, want %s", got, want)
	}
	in.Profile, in.ServerName = model.TransportProfileHysteria2, "vpn.example.net"
	want = "hysteria2://11111111-1111-1111-1111-111111111111@vpn.example.net:443/?sni=vpn.example.net&alpn=h3#alice"
	if got := BuildVLESSLink(in); got != want {
		t.Fatalf("link = %s, want %s", got, want)
	}
}

func TestHysteria2IsRefusedWithAnXrayThatKeepsRemovedPeople(t *testing.T) {
	spec := newProfilesSpec("tcp", "hy2")
	for version, refused := range map[string]bool{"26.12.21": true, "26.7.28": true, "26.12.22": false, "27.1.0": false, "latest": false, "": false} {
		spec.XrayVersion = version
		if _, err := RenderServerJSON(spec); (err != nil) != refused || refused && !strings.Contains(err.Error(), "xraykeeper update apply") {
			t.Errorf("Xray %q: %v", version, err)
		}
	}
	spec.XrayVersion, spec.EnabledProfiles = "26.7.28", []string{"tcp", "xhttp-reality"}
	if _, err := RenderServerJSON(spec); err != nil {
		t.Errorf("another profile: %v", err)
	}
}
