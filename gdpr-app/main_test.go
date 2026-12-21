// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/AccelByte/accelbyte-gdpr-go-sdk/pkg/pb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/AccelByte/gamesight-extend-app/gdpr-app/internal/handler"
	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

// End to end through gRPC: GDPR's request → SDK → handler → Gamesight (stub),
// checking the success/message contract GDPR reads.
func TestGRPC_DataDeletionContract(t *testing.T) {
	var gamesightStatus atomic.Int32
	gamesightStatus.Store(http.StatusNoContent)
	var removals atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/reporting/users/remove" {
			removals.Add(1)
		}
		w.WriteHeader(int(gamesightStatus.Load()))
	}))
	defer stub.Close()

	client := gamesight.New(gamesight.Options{ReportingURL: stub.URL, IngestURL: stub.URL, MaxAttempts: 1})
	h := handler.New(client, config.Namespaces{"studioa-game1": {GameID: 101, GDPRKey: "k"}}, 5*time.Second,
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	lis := bufconn.Listen(1 << 20)
	srv := newGRPCServer(h)
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	gdpr := pb.NewGDPRClient(conn)
	ctx := context.Background()

	// The ticket's example: three calls for one player, one reaches Gamesight.
	for _, req := range []*pb.DataDeletionRequest{
		{Namespace: "studioa-game1", UserId: "g1-user"},
		{Namespace: "studioa-game2", UserId: "g2-user"},
		{Namespace: "studioa", UserId: "studio-user", IsPublisherNamespace: true},
	} {
		resp, err := gdpr.DataDeletion(ctx, req)
		if err != nil || !resp.Success {
			t.Fatalf("%s: resp=%v err=%v", req.Namespace, resp, err)
		}
	}
	if removals.Load() != 1 {
		t.Fatalf("want 1 Gamesight removal, got %d", removals.Load())
	}

	// Gamesight unavailable: GDPR must see success=false so it retries.
	gamesightStatus.Store(http.StatusServiceUnavailable)
	resp, err := gdpr.DataDeletion(ctx, &pb.DataDeletionRequest{Namespace: "studioa-game1", UserId: "g1-user"})
	if err != nil || resp.Success || resp.Message == "" {
		t.Fatalf("want success=false with a message, got resp=%v err=%v", resp, err)
	}
}
