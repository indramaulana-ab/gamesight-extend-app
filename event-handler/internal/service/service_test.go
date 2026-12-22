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

	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/pipe"
	pb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/iam/account/v1"
)

type recorder struct {
	got       []pipe.Incoming
	purchases []pipe.Purchase
	err       error
}

func (r *recorder) HandlePurchase(_ context.Context, p pipe.Purchase) error {
	r.purchases = append(r.purchases, p)
	return r.err
}

func (r *recorder) Handle(_ context.Context, in pipe.Incoming) error {
	r.got = append(r.got, in)
	return r.err
}

func dial(t *testing.T, h Handler) *grpc.ClientConn {
	t.Helper()
	return dialWith(t, h, true)
}

func dialWith(t *testing.T, h Handler, purchases bool) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	Register(s, h, purchases)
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
	conn := dial(t, r)

	_, err := pb.NewUserAuthenticationUserLoggedInServiceClient(conn).OnMessage(context.Background(), &pb.UserLoggedIn{
		Id: "evt-1", Namespace: "studioa-game1", UserId: "game-u1", Timestamp: "2026-11-06T00:00:00Z",
		Payload: &pb.AnonymousSchema19{
			UserAccount:        &pb.UserAccount{UserId: "game-u1", Country: "US"},
			UserAuthentication: &pb.UserAuthentication{PlatformId: "steam"},
			LoginLocation:      &pb.LoginLocation{Country: "ID", City: "Jakarta"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := pipe.Incoming{Kind: pipe.KindUserLoggedIn, EventID: "evt-1", Namespace: "studioa-game1", UserID: "game-u1",
		Timestamp: "2026-11-06T00:00:00Z", PlatformID: "steam", Country: "ID"}
	if len(r.got) != 1 || r.got[0] != want {
		t.Fatalf("got %+v, want %+v", r.got, want)
	}
}

func TestLoggedIn_RefreshAndCountryFallback(t *testing.T) {
	r := &recorder{}
	conn := dial(t, r)

	_, err := pb.NewUserAuthenticationUserLoggedInServiceClient(conn).OnMessage(context.Background(), &pb.UserLoggedIn{
		Id: "evt-2", Namespace: "studioa-game1", UserId: "game-u1",
		Payload: &pb.AnonymousSchema19{
			UserAccount:        &pb.UserAccount{Country: "US"},
			UserAuthentication: &pb.UserAuthentication{Refresh: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.got) != 1 || !r.got[0].Refresh || r.got[0].Country != "US" {
		t.Fatalf("got %+v", r.got)
	}
}

func TestThirdPartyLoggedIn_MapsFields(t *testing.T) {
	r := &recorder{}
	conn := dial(t, r)

	_, err := pb.NewUserAuthenticationUserThirdPartyLoggedInServiceClient(conn).OnMessage(context.Background(), &pb.UserThirdPartyLoggedIn{
		Id: "evt-3", Namespace: "studioa-game2", UserId: "game-u2", Timestamp: "2026-11-06T00:00:00Z",
		Payload: &pb.AnonymousSchema21{
			UserAuthentication: &pb.UserAuthentication{PlatformId: "epicgames"},
			LoginLocation:      &pb.LoginLocation{Country: "SG"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := pipe.Incoming{Kind: pipe.KindUserThirdPartyLoggedIn, EventID: "evt-3", Namespace: "studioa-game2", UserID: "game-u2",
		Timestamp: "2026-11-06T00:00:00Z", PlatformID: "epicgames", Country: "SG"}
	if len(r.got) != 1 || r.got[0] != want {
		t.Fatalf("got %+v, want %+v", r.got, want)
	}
}

func TestAccountCreatedIsNotServed(t *testing.T) {
	// D8: registration comes from logins, so the account-created topics are not subscribed.
	conn := dial(t, &recorder{})
	_, err := pb.NewUserAccountUserAccountCreatedServiceClient(conn).OnMessage(context.Background(), &pb.UserAccountCreated{})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("userAccountCreated must not be served, got %v", err)
	}
	_, err = pb.NewUserAccountGameUserAccountCreatedServiceClient(conn).OnMessage(context.Background(), &pb.GameUserAccountCreated{})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("gameUserAccountCreated must not be served, got %v", err)
	}
}

func TestRetryableErrorBecomesUnavailable(t *testing.T) {
	conn := dial(t, &recorder{err: errors.New("gamesight 503")})
	_, err := pb.NewUserAuthenticationUserLoggedInServiceClient(conn).OnMessage(context.Background(), &pb.UserLoggedIn{Id: "e"})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v", err)
	}
}
