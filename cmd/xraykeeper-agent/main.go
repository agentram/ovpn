package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"xraykeeper/internal/diagnostics"
	"xraykeeper/internal/logx"
	"xraykeeper/internal/stats"
	"xraykeeper/internal/store/remote"
	"xraykeeper/internal/telegrambot"
)

// main wires dependencies, starts workers, and blocks until shutdown.
func main() {
	if len(os.Args) > 1 && os.Args[1] == "delivery" {
		if err := runDelivery(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "xraykeeper-agent delivery:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "certificate" {
		if err := runCertificate(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "xraykeeper-agent certificate:", err)
			os.Exit(1)
		}
		return
	}
	var listen string
	var xrayAPI string
	var dbPath string
	var poll string
	var logLevelRaw string
	var certFile string
	var spikeDeltaBytes int64
	var connectionDiagnostics string
	var xrayAccessLogPath string
	var accessLogMaxBytes int64
	var debug bool

	flag.StringVar(&listen, "listen", ":9090", "HTTP listen address")
	flag.StringVar(&xrayAPI, "xray-api", "xray:10085", "Xray API address")
	flag.StringVar(&dbPath, "db-path", "/var/lib/xraykeeper-agent", "database directory")
	flag.StringVar(&poll, "poll-interval", "30s", "stats polling interval")
	flag.StringVar(&logLevelRaw, "log-level", strings.TrimSpace(os.Getenv("XRAYKEEPER_AGENT_LOG_LEVEL")), "Log level: debug|info|warn|error (default: env XRAYKEEPER_AGENT_LOG_LEVEL or info)")
	flag.StringVar(&certFile, "cert-file", strings.TrimSpace(os.Getenv("XRAYKEEPER_AGENT_CERT_FILE")), "Optional path to fullchain certificate file for expiry monitoring")
	flag.Int64Var(&spikeDeltaBytes, "spike-delta-bytes", envInt64("XRAYKEEPER_AGENT_SPIKE_DELTA_BYTES", stats.DefaultUserSpikeDeltaBytes), "Per-user delta threshold for spike events")
	flag.StringVar(&connectionDiagnostics, "connection-diagnostics", strings.TrimSpace(os.Getenv("XRAYKEEPER_CONNECTION_DIAGNOSTICS")), "Connection diagnostics mode: off|basic|debug")
	flag.StringVar(&xrayAccessLogPath, "xray-access-log", envOr("XRAYKEEPER_XRAY_ACCESS_LOG", diagnostics.DefaultAccessLogPath), "Xray access log path for connection diagnostics")
	flag.Int64Var(&accessLogMaxBytes, "access-log-max-bytes", envInt64("XRAYKEEPER_XRAY_ACCESS_LOG_MAX_BYTES", 30*1024*1024), "Maximum raw Xray access log size before truncation")
	flag.BoolVar(&debug, "debug", false, "Enable debug logging (shorthand for --log-level=debug)")
	flag.Parse()

	if debug {
		logLevelRaw = "debug"
	}
	level, err := logx.ParseLevel(logLevelRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid log level: %v\n", err)
		os.Exit(2)
	}
	logger := logx.NewTextLogger(level).With("component", "xraykeeper-agent")
	slog.SetDefault(logger)

	// Resolve the bearer token after dbPath is known so it can be persisted: an explicit
	// XRAYKEEPER_AGENT_TOKEN wins and is saved, otherwise a previously saved token is reused. This keeps
	// auth from being silently disabled by a deploy that renders an empty token (e.g. an older CLI).
	authToken := resolveAgentToken(strings.TrimSpace(os.Getenv("XRAYKEEPER_AGENT_TOKEN")), dbPath, logger)

	interval, err := time.ParseDuration(poll)
	if err != nil {
		logger.Error("invalid poll interval", "poll_interval", poll, "error", err)
		os.Exit(2)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store, err := remote.Open(ctx, dbPath)
	if err != nil {
		logger.Error("open remote store failed", "db_path", dbPath, "error", err)
		os.Exit(1)
	}
	defer store.Close()

	metrics := newAgentMetrics(prometheus.DefaultRegisterer)
	connectionDiagnostics = diagnostics.NormalizeMode(connectionDiagnostics)
	var runtimeMu sync.Mutex
	runtime := &runtimeGateway{
		apiAddr:  xrayAPI,
		mu:       &runtimeMu,
		logger:   logger,
		observer: metrics,
	}

	quotaEnforcer := &stats.QuotaEnforcer{
		Store:                     store,
		Runtime:                   runtime,
		DefaultWindow30DQuotaByte: stats.DefaultWindow30DQuotaBytes,
		Window:                    stats.DefaultQuotaWindow,
		Logger:                    logger,
		OnEvent:                   metrics.observeQuotaEvent,
		OnBlockedUsers:            metrics.setQuotaBlockedUsers,
		OnUsageBands:              metrics.setQuotaUsageBands,
		OnNotify: func(event, message string) {
			payload := telegrambot.NotifyEvent{
				Event:    event,
				Status:   "success",
				Severity: "warning",
				Source:   "xraykeeper-agent",
				Message:  message,
			}
			if err := postNotifyEvent(context.Background(), payload); err != nil {
				logger.Debug("telegram quota notify skipped", "event", event, "error", err)
			}
		},
	}
	expiryEnforcer := &stats.ExpiryEnforcer{
		Store:   store,
		Runtime: runtime,
		Logger:  logger,
	}

	collector := &stats.Collector{
		Store:           store,
		APIAddr:         xrayAPI,
		Interval:        interval,
		InboundTag:      "vless-reality",
		SpikeDeltaBytes: spikeDeltaBytes,
		Logger:          logger,
		Observer:        metrics,
		Quota:           quotaEnforcer,
		Expiry:          expiryEnforcer,
	}
	go func() {
		if err := collector.Run(ctx); err != nil && err != context.Canceled {
			logger.Warn("collector stopped with error", "error", err)
		}
	}()

	if diagnostics.DiagnosticsEnabled(connectionDiagnostics) {
		tailer := &diagnostics.Tailer{
			Store:         store,
			Path:          xrayAccessLogPath,
			Mode:          connectionDiagnostics,
			MaxBytes:      accessLogMaxBytes,
			Logger:        logger,
			Observer:      metrics,
			DebugEventCap: remote.DefaultDebugEventCap,
		}
		go func() {
			if err := tailer.Run(ctx); err != nil && err != context.Canceled {
				logger.Warn("connection diagnostics tailer stopped with error", "error", err)
			}
		}()
	} else {
		logger.Info("connection diagnostics disabled")
	}

	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		metrics.observeCertExpiry(certFile, logger)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				metrics.observeCertExpiry(certFile, logger)
			}
		}
	}()

	refreshMetrics := newMetricsRefreshFunc(store, logger, metrics)
	refreshMetrics(ctx)
	if err := expiryEnforcer.Enforce(ctx, time.Now().UTC()); err != nil {
		logger.Warn("initial expiry enforcement failed", "error", err)
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refreshMetrics(ctx)
			}
		}
	}()

	mux := http.NewServeMux()
	registerHTTPRoutes(ctx, mux, routeDeps{
		haMetricsURL: strings.TrimSpace(os.Getenv("XRAYKEEPER_HAPROXY_METRICS_URL")),
		store:        store,
		collector:    collector,
		quota:        quotaEnforcer,
		expiry:       expiryEnforcer,
		runtime:      runtime,
		metrics:      metrics,
		logger:       logger,
		xrayAPI:      xrayAPI,
		dbPath:       dbPath,
		refreshOnce:  refreshMetrics,

		connectionDiagnostics: connectionDiagnostics,
	})

	srv := &http.Server{
		Addr:              listen,
		Handler:           withRequestLogging(logger, requireAgentToken(authToken, mux)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		logger.Info("xraykeeper-agent listening", "listen", listen, "xray_api", xrayAPI, "poll_interval", interval.String(), "db_path", dbPath, "cert_file", certFile, "log_level", level.String(), "auth", authToken != "", "connection_diagnostics", connectionDiagnostics)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("http server failed", "error", err)
			os.Exit(1)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	logger.Info("shutdown signal received")
	cancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("graceful shutdown failed", "error", err)
	}
}
