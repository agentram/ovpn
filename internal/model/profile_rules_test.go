package model

import (
	"slices"
	"strings"
	"testing"
)

func TestProfileReasons(t *testing.T) {
	const reality, tls, plain, enc = TransportProfileRealityTCPVision, TransportProfileTLSSelfSNIWeb, TransportProfilePlainXHTTP, TransportProfileVLESSEncXHTTP
	domain := ProfileFacts{HasDomain: true}
	for name, tc := range map[string]struct {
		role, xray, primary, enabled string
		facts                        ProfileFacts
		change                       ProfileChange
		profile                      string
		want                         []string // codes; a leading "-" marks one that does not block
		param                        string   // name=value of the first one
	}{
		"nothing in the way":       {enabled: reality, change: ProfileEnable, profile: TransportProfileXHTTPReality},
		"already on":               {enabled: reality, change: ProfileEnable, profile: reality},
		"already off":              {enabled: reality, change: ProfileDisable, profile: tls},
		"default already":          {enabled: reality, change: ProfileMakeDefault, profile: reality},
		"old Xray":                 {xray: "26.7.28", enabled: tls, facts: domain, change: ProfileEnable, profile: "hy2", want: []string{ReasonXrayTooOld}, param: "needs=26.12.22"},
		"own tag":                  {xray: "latest", enabled: tls, facts: domain, change: ProfileEnable, profile: "hy2"},
		"443 is taken":             {enabled: reality, facts: domain, change: ProfileEnable, profile: tls, want: []string{ReasonPortConflict, "-" + ReasonCertificate}, param: "profile=" + reality},
		"443 is replaced":          {enabled: reality, facts: domain, change: ProfileMakeDefault, profile: tls, want: []string{"-" + ReasonCertificate}},
		"entry server":             {role: ServerRoleProxy, enabled: reality, change: ProfileEnable, profile: enc, want: []string{ReasonRoleUnsupported}, param: "role=proxy"},
		"no domain":                {enabled: reality, change: ProfileEnable, profile: "hy2", want: []string{ReasonDomainRequired, "-" + ReasonCertificate}},
		"without TLS":              {enabled: reality, facts: domain, change: ProfileEnable, profile: "xhttp-tls", want: []string{ReasonProfileRequired}, param: "profile=" + tls},
		"TLS in use":               {primary: plain, enabled: tls + ",xhttp-tls," + plain, change: ProfileDisable, profile: tls, want: []string{ReasonProfileInUse}, param: "profile=" + TransportProfileXHTTPTLS},
		"the last one":             {enabled: reality, change: ProfileDisable, profile: reality, want: []string{ReasonDefaultProfile, ReasonLastProfile}},
		"the default one":          {enabled: reality + "," + plain, change: ProfileDisable, profile: reality, want: []string{ReasonDefaultProfile}},
		"attached to an entry":     {primary: plain, enabled: reality + "," + plain, facts: ProfileFacts{Entry: "front", Attached: true}, change: ProfileDisable, profile: reality, want: []string{ReasonEntryNeeds}, param: "state=attached"},
		"an entry still routes":    {enabled: reality, facts: ProfileFacts{HasDomain: true, Entry: "front"}, change: ProfileMakeDefault, profile: tls, want: []string{"-" + ReasonCertificate, ReasonEntryNeeds}},
		"entry keeps REALITY":      {enabled: reality, facts: ProfileFacts{Entry: "front", Attached: true}, change: ProfileEnable, profile: plain},
		"delivery loses TLS":       {enabled: tls, facts: ProfileFacts{HasDomain: true, Delivery: true}, change: ProfileMakeDefault, profile: reality, want: []string{"-" + ReasonDeliveryRequires}, param: "profile=" + tls},
		"certificate already used": {enabled: tls, facts: domain, change: ProfileEnable, profile: "hy2"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := Server{Name: "main", Role: tc.role, XrayVersion: tc.xray, PrimaryProfile: tc.primary, EnabledProfiles: tc.enabled}
			if srv.XrayVersion == "" {
				srv.XrayVersion = "26.12.22"
			}
			if srv.PrimaryProfile == "" {
				srv.PrimaryProfile = tc.enabled
			}
			if i := strings.Index(srv.PrimaryProfile, ","); i > 0 {
				srv.PrimaryProfile = srv.PrimaryProfile[:i]
			}
			var got []string
			blocks := false
			reasons := srv.ProfileReasons(tc.change, tc.profile, tc.facts)
			for _, r := range reasons {
				if r.Text == "" || r.Next == "" {
					t.Errorf("%s has no text", r.Code)
				}
				code := r.Code
				if !r.Blocks {
					code = "-" + code
				}
				blocks = blocks || r.Blocks
				got = append(got, code)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			if key, value, ok := strings.Cut(tc.param, "="); ok && reasons[0].Params[key] != value {
				t.Errorf("params %v, want %s", reasons[0].Params, tc.param)
			}
			if err := srv.CheckProfileChange(tc.change, tc.profile, tc.facts); (err != nil) != blocks {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestOnlyNewProfilesNeedTheRelease(t *testing.T) {
	var got []string
	for _, p := range SupportedTransportProfiles() {
		if p.NeedsRelease == NewProfilesRelease {
			got = append(got, p.Name)
		}
	}
	if want := []string{TransportProfileXHTTPReality, TransportProfileXHTTPTLS, TransportProfileHysteria2}; !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}
