package main

import "testing"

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
