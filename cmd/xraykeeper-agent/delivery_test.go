package main

import (
	"testing"

	"xraykeeper/internal/subscription"
)

func TestDeliveryFlagsRequireLoopback(t *testing.T) {
	opts, err := parseDeliveryFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.Listen != "127.0.0.1:8088" || opts.Dir == "" || opts.InviteDir == "" {
		t.Fatalf("defaults = %+v", opts)
	}
	if _, err := parseDeliveryFlags([]string{"--listen", "0.0.0.0:8088"}); err == nil {
		t.Fatal("plain HTTP on a public address was accepted")
	}
}

func TestDeliveryTakesPublicAddress(t *testing.T) {
	for value, want := range map[string]string{"https://VPN.example.test": "https://vpn.example.test", "": "", "vpn.example.test": ""} {
		t.Setenv(subscription.PublicOriginEnv, value)
		// A wrong address must not stop the delivery.
		if opts, err := parseDeliveryFlags(nil); err != nil || opts.PublicURL != want {
			t.Errorf("%q: %q, %v", value, opts.PublicURL, err)
		}
	}
}
