package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/store/remote"
)

func TestProfileUsageRouteReportsAggregatesForEachDiagnosticsMode(t *testing.T) {
	for _, mode := range []string{"basic", "off"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			store, err := remote.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			now := time.Now().UTC()
			if err := store.AddInboundDeltaAndAdvanceCounter(ctx, "vless-xhttp-vlessenc", 30, 70, now, "inbound>>>vless-xhttp-vlessenc>>>traffic>>>uplink", 30); err != nil {
				t.Fatal(err)
			}
			if mode != "off" {
				if err := store.RecordConnectionEvents(ctx, []model.ConnectionEvent{{Timestamp: now, Email: "alice@global", Result: "accepted", InboundTag: "vless-xhttp-vlessenc", SourceNetwork: "198.51.100.0/24"}}, 0, 0, now); err != nil {
					t.Fatal(err)
				}
			}
			mux := http.NewServeMux()
			registerHTTPRoutes(ctx, mux, routeDeps{store: store, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), refreshOnce: func(context.Context) {}, connectionDiagnostics: mode})

			assertAgentStatus(t, mux, http.MethodGet, "/stats/profiles?date=12-14-2026", nil, http.StatusBadRequest, "YYYY-MM-DD")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stats/profiles", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "alice") || strings.Contains(rec.Body.String(), "198.51.100") {
				t.Fatalf("per-profile usage exposes private data: %s", rec.Body)
			}
			var report model.ProfileUsageReport
			if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if report.Date != now.Format("2006-01-02") || len(report.Profiles) != 1 {
				t.Fatalf("report = %+v", report)
			}
			usage := report.Profiles[0]
			if usage.Profile != model.TransportProfileVLESSEncXHTTP || usage.UplinkBytes != 30 || usage.DownlinkBytes != 70 {
				t.Fatalf("bytes = %+v", usage)
			}
			if mode == "off" {
				if report.ConnectionsAvailable || usage.AcceptedConnections != nil || usage.ActiveUsers != nil {
					t.Fatalf("connection counts reported with diagnostics off: %+v", report)
				}
				return
			}
			if !report.ConnectionsAvailable || usage.AcceptedConnections == nil || *usage.AcceptedConnections != 1 || *usage.ActiveUsers != 1 {
				t.Fatalf("connection counts = %+v", report)
			}
		})
	}
}
