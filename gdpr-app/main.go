// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Command gdpr-app is an AGS Extend app that AGS GDPR calls to export, delete
// and restrict a player's Gamesight data.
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
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"github.com/AccelByte/gamesight-extend-app/gdpr-app/internal/handler"
	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

const (
	grpcPort    = 6565 // Extend app gRPC port
	metricsPort = 8080 // Extend app Prometheus port
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel(config.Env("LOG_LEVEL", "info"))}))
	slog.SetDefault(log)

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
// No auth interceptor: AGS GDPR does not send a token to registered services.
// Per the GDPR dynamic service registration spec, an Extend app is protected by
// the Extend platform's network isolation and mTLS instead.
func newGRPCServer(h *handler.Handler) *grpc.Server {
	srv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(prometheusGrpc.UnaryServerInterceptor),
	)
	sdk := gdprsdk.NewGdprGrpc()
	sdk.SetDataDeletionHandler(h.DataDeletion)
	sdk.SetDataGenerationHandler(h.DataGeneration)
	sdk.SetDataRestrictionHandler(h.DataRestriction)
	sdk.RegisterGRPC(srv)

	grpc_health_v1.RegisterHealthServer(srv, health.NewServer())
	reflection.Register(srv)
	return srv
}

func logLevel(s string) slog.Level {
	var l slog.Level
	if err := l.UnmarshalText([]byte(s)); err != nil {
		return slog.LevelInfo
	}
	return l
}
