// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Command gdpr-app is an AGS Extend app that AGS GDPR calls to export and
// delete a player's Gamesight data.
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
	"syscall"
	"time"

	gdprsdk "github.com/AccelByte/accelbyte-gdpr-go-sdk"
	prometheusGrpc "github.com/grpc-ecosystem/go-grpc-prometheus"
	"github.com/prometheus/client_golang/prometheus"
	prometheusCollectors "github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"github.com/AccelByte/gamesight-extend-app/gdpr-app/internal/handler"
	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

// Extend runs the app with gRPC on 6565 and Prometheus on 8080. GRPC_PORT and
// METRICS_PORT override them for a local run next to other services.
const (
	defaultGRPCPort    = "6565"
	defaultMetricsPort = "8080"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel(config.Env("LOG_LEVEL", "info"))}))
	slog.SetDefault(log)
	quietSDKLogs()

	if err := run(log); err != nil {
		log.Error("gdpr-app stopped", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	namespaces, err := config.LoadNamespaces(config.NeedGDPRKey)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	timeout, err := time.ParseDuration(config.Env("GDPR_CALL_TIMEOUT", "2m"))
	if err != nil || timeout <= 0 {
		return fmt.Errorf("GDPR_CALL_TIMEOUT must be a positive duration such as 2m")
	}
	log.Info("starting gdpr-app", "namespaces", namespaces.Names(), "callTimeout", timeout.String())

	client := gamesight.New(gamesight.Options{
		ReportingURL: config.Env("GAMESIGHT_REPORTING_URL", ""),
		IngestURL:    config.Env("GAMESIGHT_INGEST_URL", ""),
	})
	srv := newGRPCServer(handler.New(client, namespaces, timeout, log))

	registry := prometheus.NewRegistry()
	registry.MustRegister(
		prometheusCollectors.NewGoCollector(),
		prometheusCollectors.NewProcessCollector(prometheusCollectors.ProcessCollectorOpts{}),
		prometheusGrpc.DefaultServerMetrics,
	)
	prometheusGrpc.Register(srv)
	grpcPort := config.Env("GRPC_PORT", defaultGRPCPort)
	metricsPort := config.Env("METRICS_PORT", defaultMetricsPort)
	metrics := &http.Server{
		Addr:              ":" + metricsPort,
		Handler:           promhttp.HandlerFor(registry, promhttp.HandlerOpts{}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := metrics.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server failed", "error", err)
		}
	}()

	lis, err := net.Listen("tcp", ":"+grpcPort)
	if err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(lis) }()
	log.Info("gdpr-app started", "grpcPort", grpcPort, "metricsPort", metricsPort)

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

// newGRPCServer wires the handlers into the GDPR SDK's gRPC service, plus the
// health and reflection services Extend expects.
//
// No auth interceptor yet. For an EXTEND registration, AGS GDPR sends a
// delegate token for the app's namespace in the "authorization" metadata; for a
// SERVICE registration it sends none. The app does not check that token: it
// relies on the Extend platform's network isolation, so it must never be
// exposed outside the cluster.
func newGRPCServer(h *handler.Handler) *grpc.Server {
	srv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(prometheusGrpc.UnaryServerInterceptor),
	)
	sdk := gdprsdk.NewGdprGrpc()
	sdk.SetDataDeletionHandler(h.DataDeletion)
	sdk.SetDataGenerationHandler(h.DataGeneration)
	sdk.SetDataRestrictionHandler(h.DataRestriction)
	sdk.SetPlatformAccountClosureHandler(h.PlatformAccountClosure)
	sdk.RegisterGRPC(srv)

	grpc_health_v1.RegisterHealthServer(srv, health.NewServer())
	reflection.Register(srv)
	return srv
}

// quietSDKLogs keeps the GDPR SDK's own logrus output to warnings and errors,
// as JSON. At INFO the SDK logs every call with the player's user ID, which this
// app keeps out of its logs. Its error lines carry this app's messages, which
// name the namespace only.
func quietSDKLogs() {
	logrus.SetLevel(logrus.WarnLevel)
	logrus.SetFormatter(&logrus.JSONFormatter{})
	logrus.SetOutput(os.Stdout)
}

func logLevel(s string) slog.Level {
	var l slog.Level
	if err := l.UnmarshalText([]byte(s)); err != nil {
		return slog.LevelInfo
	}
	return l
}
