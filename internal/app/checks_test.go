package app

import (
	"context"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/probe"
)

func TestCompareProfilesNamesEveryProfile(t *testing.T) {
	srv := model.Server{Name: "main", Host: "192.0.2.1", Domain: "192.0.2.1", Enabled: true, RealityPublicKey: "HE_LRXZuZUL8SjWSVWNvK2vNGmPcVOoVY2WmGOnUhxg", RealityShortIDs: "abcd1234", RealityServerName: "example.com",
		EnabledProfiles: "vless-reality-tcp-vision,vless-xhttp-plain,vless-xhttp-reality"}
	user := model.User{Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Enabled: true}
	opts := probe.Options{URL: "https://example.com/", ExpectedStatus: 200, Timeout: 200 * time.Millisecond, MaxBodyBytes: 1024}
	checks, err := CompareProfiles(context.Background(), srv, user, opts, SpeedURL)
	if err != nil || len(checks) != 3 {
		t.Fatalf("%+v, %v", checks, err)
	}
	for _, check := range checks {
		if check.Success || check.Checked == (check.Profile == model.TransportProfilePlainXHTTP) || check.Checked && check.ErrorCode != "timeout" || check.Port == 0 {
			t.Errorf("%+v", check)
		}
	}
	user.Enabled = false
	if _, err := CompareProfiles(context.Background(), srv, user, opts, ""); err == nil {
		t.Error("checked a user without access")
	}
}

func TestSpeedOfADownload(t *testing.T) {
	for want, r := range map[float64]probe.Result{
		80: {Bytes: 10_000_000, TTFBMS: 200, DurationMS: 1200},
		4:  {Bytes: 5_000_000, TTFBMS: 1000, DurationMS: 11_000, ErrorCode: "timeout"},
		0:  {Bytes: 500, TTFBMS: 10, DurationMS: 11},
	} {
		if got := speedOf(r); got != want {
			t.Errorf("%+v: %v, want %v", r, got, want)
		}
	}
}
