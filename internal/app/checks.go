package app

import (
	"context"
	"errors"
	"math"
	"time"

	"xraykeeper/internal/clientprofile"
	"xraykeeper/internal/model"
	"xraykeeper/internal/probe"
)

// CheckClient is shared by the human CLI and machine worker; it never mutates user state.
func CheckClient(ctx context.Context, srv model.Server, user model.User, profile string, opts probe.Options) (probe.Result, error) {
	if err := opts.Validate(); err != nil {
		return probe.Result{}, err
	}
	config, err := clientprofile.ConfigForUser(srv, user, profile, clientprofile.Options{})
	if err != nil {
		return probe.Result{}, err
	}
	return probe.CheckConfig(ctx, config, opts)
}

// SpeedURL is a public file for measuring the speed of a download.
const SpeedURL = "https://speed.cloudflare.com/__down?bytes=10000000"

// ProfileCheck is the result of one profile. It holds no address and no key.
type ProfileCheck struct {
	Profile string `json:"profile"`
	Label   string `json:"label"`
	Port    int    `json:"port"`
	Network string `json:"network"`
	// Checked is false when the built-in client cannot use the profile; it can still work in other apps.
	Checked bool `json:"checked"`
	probe.Result
	// SpeedMbps is the speed of a download; 0 means that it was not measured.
	SpeedMbps float64 `json:"speed_mbps,omitempty"`
}

// checkClient is replaced in tests, which must not open connections to other computers.
var checkClient = CheckClient

// CompareProfiles checks the enabled profiles of a server one after another, so that they do not take
// the network from each other. speedURL can be empty.
func CompareProfiles(ctx context.Context, srv model.Server, user model.User, opts probe.Options, speedURL string) ([]ProfileCheck, error) {
	var checks []ProfileCheck
	for _, name := range model.ClientOrderedProfiles(srv.NormalizedEnabledProfiles()) {
		profile, ok := model.LookupTransportProfile(name)
		if !ok {
			continue
		}
		check := ProfileCheck{Profile: name, Label: profile.Label, Port: srv.TransportProfilePort(name), Network: profile.Network(), Checked: true}
		var err error
		check.Result, err = checkClient(ctx, srv, user, name, opts)
		switch {
		case ctx.Err() != nil:
			return checks, ctx.Err()
		case errors.Is(err, probe.ErrRefused):
			check.Checked = false
		case err != nil && check.ErrorCode == "":
			return checks, err
		case err == nil && speedURL != "":
			speed := opts
			speed.URL, speed.ExpectedStatus, speed.MaxBodyBytes = speedURL, 200, 16<<20
			download, _ := checkClient(ctx, srv, user, name, speed)
			check.SpeedMbps = speedOf(download)
		}
		checks = append(checks, check)
	}
	return checks, nil
}

// speedOf also uses a download that the time limit cut off. Small answers say nothing about the speed.
func speedOf(r probe.Result) float64 {
	took := time.Duration(r.DurationMS-r.TTFBMS) * time.Millisecond
	if r.Bytes < 100_000 || took <= 0 {
		return 0
	}
	return math.Round(float64(r.Bytes)*8/took.Seconds()/1e5) / 10
}
