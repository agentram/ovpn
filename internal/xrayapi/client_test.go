package xrayapi

import "testing"

func TestParseUserCounters(t *testing.T) {
	t.Parallel()

	in := map[string]int64{
		"user>>>alice@example.com>>>traffic>>>uplink":   100,
		"user>>>alice@example.com>>>traffic>>>downlink": 200,
		"user>>>bob@example.com>>>traffic>>>uplink":     50,
		"outbound>>>foo>>>traffic>>>uplink":             999,
	}
	got := ParseUserCounters(in)
	if len(got) != 2 {
		t.Fatalf("expected 2 users, got %d", len(got))
	}
	if got["alice@example.com"].Uplink != 100 || got["alice@example.com"].Downlink != 200 {
		t.Fatalf("unexpected alice counters: %+v", got["alice@example.com"])
	}
	if got["bob@example.com"].Uplink != 50 || got["bob@example.com"].Downlink != 0 {
		t.Fatalf("unexpected bob counters: %+v", got["bob@example.com"])
	}
}

func TestAccountForInboundSetsVisionFlowForVLESSReality(t *testing.T) {
	t.Parallel()

	acc := accountForInbound("vless-reality", "u-1")
	if acc.Id != "u-1" {
		t.Fatalf("unexpected id: %q", acc.Id)
	}
	if acc.Flow != defaultVLESSFlow {
		t.Fatalf("unexpected flow: %q", acc.Flow)
	}
}

func TestAccountForInboundSetsVisionFlowWhenTagEmpty(t *testing.T) {
	t.Parallel()

	acc := accountForInbound("", "u-2")
	if acc.Flow != defaultVLESSFlow {
		t.Fatalf("unexpected flow for empty tag: %q", acc.Flow)
	}
}

func TestAccountForInboundPreservesTransportFlow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tag  string
		flow string
	}{
		{"vless-tcp-tls-selfsni-web", defaultVLESSFlow},
		{" VLESS-TCP-TLS-SELFSNI-WEB ", defaultVLESSFlow},
		{"vless-xhttp-plain", ""},
		{"vless-xhttp-vlessenc", defaultVLESSFlow},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			acc := accountForInbound(tc.tag, "test-uuid")
			if acc.Id != "test-uuid" || acc.Flow != tc.flow {
				t.Fatalf("runtime account = %+v, want id=test-uuid flow=%q", acc, tc.flow)
			}
		})
	}
}

func TestParseInboundCountersSkipsTheAPIAndUserCounters(t *testing.T) {
	got := ParseInboundCounters(map[string]int64{
		"inbound>>>vless-reality>>>traffic>>>uplink":          10,
		"inbound>>>vless-reality>>>traffic>>>downlink":        20,
		"inbound>>>vless-xhttp-plain>>>traffic>>>downlink":    5,
		"inbound>>>api>>>traffic>>>uplink":                    99,
		"user>>>alice@global>>>traffic>>>uplink":              7,
		"outbound>>>direct>>>traffic>>>uplink":                8,
		"inbound>>>vless-reality>>>traffic>>>uplink>>>broken": 1,
	})
	if len(got) != 2 {
		t.Fatalf("counters = %+v", got)
	}
	if c := got["vless-reality"]; c.Uplink != 10 || c.Downlink != 20 {
		t.Fatalf("reality = %+v", c)
	}
	if c := got["vless-xhttp-plain"]; c.Uplink != 0 || c.Downlink != 5 {
		t.Fatalf("plain = %+v", c)
	}
}
