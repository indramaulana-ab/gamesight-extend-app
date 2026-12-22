// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Command event-handler is an AGS Extend Event Handler that forwards AGS IAM
// events to the Gamesight Measurement API, with player consent.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	prometheusGrpc "github.com/grpc-ecosystem/go-grpc-prometheus"
	"github.com/prometheus/client_golang/prometheus"
	prometheusCollectors "github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/ags"
	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/pipe"
	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/service"
	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

const (
	grpcPort    = 6565
	metricsPort = 8080
)

func main() {
	var level slog.Level
	if err := level.UnmarshalText([]byte(config.Env("LOG_LEVEL", "info"))); err != nil {
		level = slog.LevelInfo
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	if err := run(log); err != nil {
		log.Error("event-handler stopped", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	namespaces, err := config.LoadNamespaces(config.NeedIngestKey)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	sendWithoutPlatform, err := strconv.ParseBool(config.Env("GAMESIGHT_SEND_WITHOUT_PLATFORM", "true"))
	if err != nil {
		return errors.New("GAMESIGHT_SEND_WITHOUT_PLATFORM must be true or false")
	}
	if _, set := os.LookupEnv("GAMESIGHT_EVENT_MAPPING"); set {
		return errors.New("GAMESIGHT_EVENT_MAPPING is no longer used: set GAMESIGHT_LOGIN_EVENT_TYPE, GAMESIGHT_REGISTRATION_EVENT_TYPE and GAMESIGHT_PURCHASE_EVENT_TYPE instead")
	}
	settings, err := pipe.ParseSettings(
		config.Env("GAMESIGHT_LOGIN_EVENT_TYPE", "login"),
		optionalType("GAMESIGHT_REGISTRATION_EVENT_TYPE", "registration"),
		os.Getenv("GAMESIGHT_DISABLED_PLATFORMS"),
		sendWithoutPlatform,
	)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	includeVirtual, err := strconv.ParseBool(config.Env("GAMESIGHT_PURCHASE_INCLUDE_VIRTUAL", "false"))
	if err != nil {
		return errors.New("GAMESIGHT_PURCHASE_INCLUDE_VIRTUAL must be true or false")
	}
	includeSandbox, err := strconv.ParseBool(config.Env("GAMESIGHT_PURCHASE_INCLUDE_SANDBOX", "false"))
	if err != nil {
		return errors.New("GAMESIGHT_PURCHASE_INCLUDE_SANDBOX must be true or false")
	}
	if err := settings.SetPurchase(optionalType("GAMESIGHT_PURCHASE_EVENT_TYPE", "purchase"), includeVirtual, includeSandbox); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	cacheTTL, err := time.ParseDuration(config.Env("GAMESIGHT_CONSENT_CACHE_TTL", "1m"))
	if err != nil {
		return errors.New("GAMESIGHT_CONSENT_CACHE_TTL must be a duration such as 1m")
	}
	consent, err := ags.NewLegalConsent(ags.Options{
		BaseURL:      os.Getenv("AB_BASE_URL"),
		ClientID:     os.Getenv("AB_CLIENT_ID"),
		ClientSecret: os.Getenv("AB_CLIENT_SECRET"),
		PolicyID:     os.Getenv("GAMESIGHT_CONSENT_POLICY_ID"),
		CacheTTL:     cacheTTL,
	})
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	events := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "gamesight_events_total",
		Help: "AGS login and purchase events handled, by AGS event kind, Gamesight event (none when nothing was sent) and outcome (sent, skipped_*, registration_rejected, dropped_rejected, failed_retryable).",
	}, []string{"kind", "event", "outcome"})

	client := gamesight.New(gamesight.Options{
		ReportingURL: config.Env("GAMESIGHT_REPORTING_URL", ""),
		IngestURL:    config.Env("GAMESIGHT_INGEST_URL", ""),
	})
	forwarder := pipe.NewForwarder(settings, namespaces, consent, client, log)
	forwarder.Observe = func(kind, event, outcome string) { events.WithLabelValues(kind, event, outcome).Inc() }

	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(prometheusGrpc.UnaryServerInterceptor))
	service.Register(srv, forwarder, settings.PurchaseType != "")
	grpc_health_v1.RegisterHealthServer(srv, health.NewServer())
	reflection.Register(srv)
	prometheusGrpc.Register(srv)

	registry := prometheus.NewRegistry()
	registry.MustRegister(
		prometheusCollectors.NewGoCollector(),
		prometheusCollectors.NewProcessCollector(prometheusCollectors.ProcessCollectorOpts{}),
		prometheusGrpc.DefaultServerMetrics,
		events,
	)
	metrics := &http.Server{
		Addr:              fmt.Sprintf(":%d", metricsPort),
		Handler:           promhttp.HandlerFor(registry, promhttp.HandlerOpts{}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := metrics.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server failed", "error", err)
		}
	}()

	lis, err := net.Listen("tcp", fmt.Sprintf(":%d", grpcPort))
	if err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(lis) }()
	log.Info("event-handler started", "namespaces", namespaces.Names(),
		"loginEvent", settings.LoginType, "registrationEvent", settings.RegistrationType,
		"purchaseEvent", settings.PurchaseType, "grpcPort", grpcPort)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-errCh:
		return err
	}
	srv.GracefulStop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return metrics.Shutdown(shutdownCtx)
}

// optionalType reads an event type that can be turned off. Unset means def.
// An empty value or "none" turns that event off: the Extend CLI and API refuse
// an empty variable, so "none" is the way to turn it off there.
func optionalType(name, def string) string {
	v, ok := os.LookupEnv(name)
	if !ok {
		return def
	}
	if strings.EqualFold(strings.TrimSpace(v), "none") {
		return ""
	}
	return v
}
