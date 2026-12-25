package remote

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/model"
)

func TestProfileUsageAggregatesTrafficConnectionsAndDistinctUsers(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	day := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	if err := s.AddInboundDeltaAndAdvanceCounter(ctx, "vless-reality", 100, 200, day, "inbound>>>vless-reality>>>traffic>>>uplink", 100); err != nil {
		t.Fatal(err)
	}
	if err := s.AddInboundDeltaAndAdvanceCounter(ctx, "vless-reality", 10, 0, day.Add(-24*time.Hour), "inbound>>>vless-reality>>>traffic>>>uplink", 110); err != nil {
		t.Fatal(err)
	}
	events := []model.ConnectionEvent{
		{Timestamp: day, Email: "alice@global", Result: "accepted", InboundTag: "vless-reality", SourceNetwork: "198.51.100.0/24", Destination: "example.org"},
		{Timestamp: day, Email: "alice@global", Result: "accepted", InboundTag: "vless-reality"},
		{Timestamp: day, Email: "bob@global", Result: "accepted", InboundTag: "vless-reality"},
		{Timestamp: day, Email: "bob@global", Result: "accepted", InboundTag: "vless-xhttp-plain", Blocked: true},
		{Timestamp: day, Email: "carol@global", Result: "rejected", InboundTag: "vless-xhttp-plain", Blocked: true},
		{Timestamp: day, Email: "dave@global", Result: "accepted"},
	}
	if err := s.RecordConnectionEvents(ctx, events, 0, 0, day); err != nil {
		t.Fatal(err)
	}

	usage, err := s.ListProfileUsage(ctx, day, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(usage) != 2 {
		t.Fatalf("profiles = %+v", usage)
	}
	reality, plain := usage[0], usage[1]
	if reality.Profile != model.TransportProfileRealityTCPVision || reality.UplinkBytes != 100 || reality.DownlinkBytes != 200 || reality.TotalUplinkBytes != 110 {
		t.Fatalf("reality traffic = %+v", reality)
	}
	if *reality.AcceptedConnections != 3 || *reality.BlockedConnections != 0 || *reality.ActiveUsers != 2 {
		t.Fatalf("reality connections = %d/%d users %d", *reality.AcceptedConnections, *reality.BlockedConnections, *reality.ActiveUsers)
	}
	if plain.Profile != model.TransportProfilePlainXHTTP || *plain.AcceptedConnections != 0 || *plain.BlockedConnections != 2 || *plain.ActiveUsers != 0 || plain.TotalUplinkBytes != 0 {
		t.Fatalf("plain = %+v", plain)
	}
	wire, _ := json.Marshal(usage)
	for _, private := range []string{"alice", "bob", "carol", "198.51.100", "example.org"} {
		if strings.Contains(string(wire), private) {
			t.Fatalf("per-profile usage exposes %q: %s", private, wire)
		}
	}

	without, err := s.ListProfileUsage(ctx, day, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range without {
		if u.AcceptedConnections != nil || u.BlockedConnections != nil || u.ActiveUsers != nil {
			t.Fatalf("connection counts reported without connection diagnostics: %+v", u)
		}
	}
	if without[0].UplinkBytes != 100 {
		t.Fatal("bytes are not reported without connection diagnostics")
	}

	if err := s.CleanupProfileConnections(ctx, day.Add(8*24*time.Hour), 0); err != nil {
		t.Fatal(err)
	}
	if usage, err = s.ListProfileUsage(ctx, day, true); err != nil || *usage[0].ActiveUsers != 0 || *usage[0].AcceptedConnections != 0 {
		t.Fatalf("old per-profile connection data kept after cleanup: %+v %v", usage, err)
	}
}

func TestProfileUsageTablesAreAddedToAnExistingStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	// A store written by an older agent: drop the new tables and keep user data.
	for _, table := range []string{"inbound_traffic_daily", "inbound_traffic_total", "profile_connection_daily", "profile_user_daily"} {
		if _, err := s.db.ExecContext(ctx, `DROP TABLE `+table); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddDeltaAndAdvanceCounter(ctx, "alice@global", 5, 6, time.Now().UTC(), "user>>>alice@global>>>traffic>>>uplink", 5); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	totals, err := s.ListTotals(ctx)
	if err != nil || len(totals) != 1 || totals[0].UplinkBytes != 5 || totals[0].DownlinkBytes != 6 {
		t.Fatalf("user totals after upgrade = %+v, %v", totals, err)
	}
	if counter, ok, err := s.GetCounter(ctx, "user>>>alice@global>>>traffic>>>uplink"); err != nil || !ok || counter.Value != 5 {
		t.Fatalf("user counter after upgrade = %+v %v %v", counter, ok, err)
	}
	if usage, err := s.ListProfileUsage(ctx, time.Now(), true); err != nil || len(usage) != 0 {
		t.Fatalf("profile usage after upgrade = %+v, %v", usage, err)
	}
}
