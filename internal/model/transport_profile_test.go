package model

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeTransportProfileAliases(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"":               TransportProfileRealityTCPVision,
		"default":        TransportProfileRealityTCPVision,
		"tcp":            TransportProfileRealityTCPVision,
		"vless-reality":  TransportProfileRealityTCPVision,
		"xhttp":          "",
		"plain-xhttp":    TransportProfilePlainXHTTP,
		"self-sni":       TransportProfileTLSSelfSNIWeb,
		"vless-tls":      TransportProfileTLSSelfSNIWeb,
		"vlessenc":       TransportProfileVLESSEncXHTTP,
		"xhttp-vlessenc": TransportProfileVLESSEncXHTTP,
		"xhttp-reality":  TransportProfileXHTTPReality,
		"reality-xhttp":  TransportProfileXHTTPReality,
		"xhttp-tls":      TransportProfileXHTTPTLS,
		"hy2":            TransportProfileHysteria2,
		"unknown":        "",
	}
	for raw, want := range cases {
		if got := NormalizeTransportProfile(raw); got != want {
			t.Fatalf("NormalizeTransportProfile(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestNormalizeEnabledProfilesDropsRemovedNamesAndKeepsKnownOrder(t *testing.T) {
	t.Parallel()

	got := NormalizeEnabledProfiles(TransportProfilePlainXHTTP, "vless-reality-xhttp,tcp,plain-xhttp,xhttp,vlessenc")
	want := []string{
		TransportProfileRealityTCPVision,
		TransportProfilePlainXHTTP,
		TransportProfileVLESSEncXHTTP,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeEnabledProfiles = %#v, want %#v", got, want)
	}
}

func TestNewProfilesComeAfterThePresentOnes(t *testing.T) {
	t.Parallel()

	got := ClientOrderedProfiles(NormalizeEnabledProfiles("tcp", "hy2,xhttp-reality,plain-xhttp"))
	want := []string{TransportProfileRealityTCPVision, TransportProfilePlainXHTTP, TransportProfileXHTTPReality, TransportProfileHysteria2}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ClientOrderedProfiles = %q, want %q", got, want)
	}
}

func TestTransportProfilePort(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		enabled, profile, network string
		want                      int
	}{
		{"tcp,xhttp-reality", "xhttp-reality", "tcp", 443},
		{"xhttp-reality", "xhttp-reality", "tcp", 443},
		{"tls,xhttp-reality", "xhttp-reality", "tcp", 8443},
		{"tls,xhttp-reality,hy2", "hy2", "udp", 443},
		{"tls,xhttp-reality", "tls", "tcp", 443},
		{"tls,xhttp-tls", "xhttp-tls", "tcp", 443},
		{"tcp,vlessenc", "vlessenc", "tcp", 13180},
	} {
		srv := Server{PrimaryProfile: strings.Split(tc.enabled, ",")[0], EnabledProfiles: tc.enabled}
		meta, _ := LookupTransportProfile(tc.profile)
		if got := srv.TransportProfilePort(tc.profile); got != tc.want || meta.Network() != tc.network {
			t.Errorf("%s of %q = %d/%s, want %d/%s", tc.profile, tc.enabled, got, meta.Network(), tc.want, tc.network)
		}
	}
}

func TestClientOrderedProfilesPutPlainXHTTPLast(t *testing.T) {
	t.Parallel()

	enabled := NormalizeEnabledProfiles(TransportProfileTLSSelfSNIWeb, "plain-xhttp,vlessenc")
	got := ClientOrderedProfiles(append(enabled, "unknown"))
	want := []string{TransportProfileTLSSelfSNIWeb, TransportProfileVLESSEncXHTTP, TransportProfilePlainXHTTP, "unknown"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ClientOrderedProfiles = %q, want %q", got, want)
	}
	if !reflect.DeepEqual(enabled, []string{TransportProfilePlainXHTTP, TransportProfileTLSSelfSNIWeb, TransportProfileVLESSEncXHTTP}) {
		t.Fatalf("server order changed: %q", enabled)
	}
	labels := map[string]string{}
	for _, profile := range SupportedTransportProfiles() {
		labels[profile.Name] = profile.Label
	}
	wantLabels := map[string]string{
		TransportProfileRealityTCPVision: "REALITY",
		TransportProfileTLSSelfSNIWeb:    "TLS",
		TransportProfileVLESSEncXHTTP:    "Encrypted XHTTP",
		TransportProfilePlainXHTTP:       "Plain XHTTP",
		TransportProfileXHTTPReality:     "XHTTP + REALITY",
		TransportProfileXHTTPTLS:         "XHTTP + TLS",
		TransportProfileHysteria2:        "Hysteria2",
	}
	if !reflect.DeepEqual(labels, wantLabels) {
		t.Fatalf("labels = %q, want %q", labels, wantLabels)
	}
	if profile, _ := LookupTransportProfile(TransportProfileVLESSEncXHTTP); profile.Status != TransportProfileStatusFallback {
		t.Fatalf("encrypted XHTTP status = %q, want %q", profile.Status, TransportProfileStatusFallback)
	}
}

func TestRemovedTransportProfilesAreNotSupported(t *testing.T) {
	t.Parallel()

	for _, removed := range []string{
		"vless-reality-xhttp",
		"vless-ws-tls-web",
	} {
		if got := NormalizeTransportProfile(removed); got != "" {
			t.Fatalf("removed profile %q normalized to %q", removed, got)
		}
		if _, ok := LookupTransportProfile(removed); ok {
			t.Fatalf("removed profile %q is still supported", removed)
		}
	}
}

func TestServerTransportProfileDefaults(t *testing.T) {
	t.Parallel()

	var srv Server
	if got := srv.NormalizedPrimaryProfile(); got != TransportProfileRealityTCPVision {
		t.Fatalf("default primary = %q", got)
	}
	if !srv.IsTransportProfileEnabled(TransportProfileRealityTCPVision) {
		t.Fatalf("default server should enable tcp reality profile")
	}
}

func TestVLESSEncryptionValueValidation(t *testing.T) {
	t.Parallel()

	if !IsValidVLESSEncryptionClientValue(VLESSEncryptionClientPrefix + "client-value") {
		t.Fatal("expected valid client VLESS Encryption value")
	}
	if !IsValidVLESSEncryptionServerValue(VLESSEncryptionServerPrefix + "server-value") {
		t.Fatal("expected valid server VLESS Encryption value")
	}
	for _, value := range []string{"", "mlkem768x25519plus.native.600s.", VLESSEncryptionServerPrefix + "server-value", VLESSEncryptionClientPrefix + "contains space"} {
		if IsValidVLESSEncryptionClientValue(value) {
			t.Fatalf("unexpected valid client value %q", value)
		}
	}
	for _, value := range []string{"", "mlkem768x25519plus.native.600s.", VLESSEncryptionClientPrefix + "client-value", VLESSEncryptionServerPrefix + "contains space"} {
		if IsValidVLESSEncryptionServerValue(value) {
			t.Fatalf("unexpected valid server value %q", value)
		}
	}
}
