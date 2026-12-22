// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package service receives AGS IAM login events and AGS purchase events from
// Extend and hands them to the pipe.
package service

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/pipe"
	integrationpb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/ecommerce/integration/v1"
	orderpb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/ecommerce/order/v1"
	pb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/iam/account/v1"
)

// Handler is the pipe entry point.
type Handler interface {
	Handle(ctx context.Context, in pipe.Incoming) error
	HandlePurchase(ctx context.Context, p pipe.Purchase) error
}

// Register registers the gRPC services for the two IAM login events and, when
// purchases is true, the two purchase events. Extend subscribes the app to the
// topics of the registered services, so no other AGS event is received.
func Register(s *grpc.Server, h Handler, purchases bool) {
	pb.RegisterUserAuthenticationUserLoggedInServiceServer(s, &loggedIn{h})
	pb.RegisterUserAuthenticationUserThirdPartyLoggedInServiceServer(s, &thirdPartyLoggedIn{h})
	if purchases {
		orderpb.RegisterOrderProcessingOrderFulfilledServiceServer(s, &orderFulfilled{h})
		integrationpb.RegisterIapProcessingIapProcessedServiceServer(s, &iapProcessed{h})
	}
}

func reply(err error) (*emptypb.Empty, error) {
	if err != nil {
		return &emptypb.Empty{}, status.Error(codes.Unavailable, err.Error())
	}
	return &emptypb.Empty{}, nil
}

// country prefers the country IAM resolved from the login IP, and falls back
// to the country on the player's account.
func country(loc *pb.LoginLocation, acc *pb.UserAccount) string {
	if c := loc.GetCountry(); c != "" {
		return c
	}
	return acc.GetCountry()
}

type loggedIn struct{ h Handler }

func (l *loggedIn) OnMessage(ctx context.Context, m *pb.UserLoggedIn) (*emptypb.Empty, error) {
	p := m.GetPayload()
	return reply(l.h.Handle(ctx, pipe.Incoming{
		Kind: pipe.KindUserLoggedIn, EventID: m.GetId(), Namespace: m.GetNamespace(),
		UserID: m.GetUserId(), Timestamp: m.GetTimestamp(),
		Refresh:    p.GetUserAuthentication().GetRefresh(),
		PlatformID: p.GetUserAuthentication().GetPlatformId(),
		Country:    country(p.GetLoginLocation(), p.GetUserAccount()),
	}))
}

type thirdPartyLoggedIn struct{ h Handler }

func (l *thirdPartyLoggedIn) OnMessage(ctx context.Context, m *pb.UserThirdPartyLoggedIn) (*emptypb.Empty, error) {
	p := m.GetPayload()
	return reply(l.h.Handle(ctx, pipe.Incoming{
		Kind: pipe.KindUserThirdPartyLoggedIn, EventID: m.GetId(), Namespace: m.GetNamespace(),
		UserID: m.GetUserId(), Timestamp: m.GetTimestamp(),
		Refresh:    p.GetUserAuthentication().GetRefresh(),
		PlatformID: p.GetUserAuthentication().GetPlatformId(),
		Country:    country(p.GetLoginLocation(), p.GetUserAccount()),
	}))
}
