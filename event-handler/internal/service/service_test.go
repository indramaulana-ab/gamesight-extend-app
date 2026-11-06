// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package service

import (
	"context"
	"errors"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/iam/account/v1"
	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/pipe"
)

type recorder struct {
	got []pipe.Incoming
	err error
}

func (r *recorder) Handle(_ context.Context, in pipe.Incoming) error {
	r.got = append(r.got, in)
	return r.err
}

func dial(t *testing.T, h Handler, mapping map[string]string) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	Register(s, h, mapping)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestLoggedIn_MapsFields(t *testing.T) {
	r := &recorder{}
	conn := dial(t, r, map[string]string{pipe.KindUserLoggedIn: "login"})

	_, err := pb.NewUserAuthenticationUserLoggedInServiceClient(conn).OnMessage(context.Background(), &pb.UserLoggedIn{
		Id: "evt-1", Namespace: "studioa-game1", UserId: "u1", Timestamp: "2026-11-06T00:00:00Z",
		Payload: &pb.AnonymousSchema19{
			UserAccount:        &pb.UserAccount{Country: "ID"},
			UserAuthentication: &pb.UserAuthentication{PlatformId: "steam"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := pipe.Incoming{Kind: pipe.KindUserLoggedIn, EventID: "evt-1", Namespace: "studioa-game1", UserID: "u1",
		Timestamp: "2026-11-06T00:00:00Z", PlatformID: "steam", Country: "ID"}
	if len(r.got) != 1 || r.got[0] != want {
		t.Fatalf("got %+v, want %+v", r.got, want)
	}
}

func TestOnlyMappedKindsAreRegistered(t *testing.T) {
	conn := dial(t, &recorder{}, map[string]string{pipe.KindUserLoggedIn: "login"})
	_, err := pb.NewUserAccountUserAccountCreatedServiceClient(conn).OnMessage(context.Background(), &pb.UserAccountCreated{})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("an unmapped event kind must not be served, got %v", err)
	}
}

func TestRetryableErrorBecomesUnavailable(t *testing.T) {
	conn := dial(t, &recorder{err: errors.New("gamesight 503")}, map[string]string{pipe.KindUserAccountCreated: "registration"})
	_, err := pb.NewUserAccountUserAccountCreatedServiceClient(conn).OnMessage(context.Background(), &pb.UserAccountCreated{Id: "e"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v", err)
	}
}
