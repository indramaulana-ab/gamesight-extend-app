// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package service receives AGS IAM events from Extend and hands them to the pipe.
package service

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	pb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/iam/account/v1"
	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/pipe"
)

// Handler is the pipe entry point.
type Handler interface {
	Handle(ctx context.Context, in pipe.Incoming) error
}

// Register registers a gRPC service for every AGS event kind the mapping uses.
// Extend subscribes the app to the topics of the registered services, so an
// event kind that is not mapped is never received.
func Register(s *grpc.Server, h Handler, mapping map[string]string) {
	if _, ok := mapping[pipe.KindUserAccountCreated]; ok {
		pb.RegisterUserAccountUserAccountCreatedServiceServer(s, &accountCreated{h})
	}
	if _, ok := mapping[pipe.KindGameUserAccountCreated]; ok {
		pb.RegisterUserAccountGameUserAccountCreatedServiceServer(s, &gameAccountCreated{h})
	}
	if _, ok := mapping[pipe.KindUserLoggedIn]; ok {
		pb.RegisterUserAuthenticationUserLoggedInServiceServer(s, &loggedIn{h})
	}
	if _, ok := mapping[pipe.KindUserThirdPartyLoggedIn]; ok {
		pb.RegisterUserAuthenticationUserThirdPartyLoggedInServiceServer(s, &thirdPartyLoggedIn{h})
	}
}

func reply(err error) (*emptypb.Empty, error) {
	if err != nil {
		return &emptypb.Empty{}, status.Error(codes.Unavailable, err.Error())
	}
	return &emptypb.Empty{}, nil
}

type accountCreated struct{ h Handler }

func (a *accountCreated) OnMessage(ctx context.Context, m *pb.UserAccountCreated) (*emptypb.Empty, error) {
	return reply(a.h.Handle(ctx, pipe.Incoming{
		Kind: pipe.KindUserAccountCreated, EventID: m.GetId(), Namespace: m.GetNamespace(),
		UserID: m.GetUserId(), Timestamp: m.GetTimestamp(),
		Country: m.GetPayload().GetUserAccount().GetCountry(),
	}))
}

type gameAccountCreated struct{ h Handler }

func (a *gameAccountCreated) OnMessage(ctx context.Context, m *pb.GameUserAccountCreated) (*emptypb.Empty, error) {
	return reply(a.h.Handle(ctx, pipe.Incoming{
		Kind: pipe.KindGameUserAccountCreated, EventID: m.GetId(), Namespace: m.GetNamespace(),
		UserID: m.GetUserId(), Timestamp: m.GetTimestamp(),
	}))
}

type loggedIn struct{ h Handler }

func (l *loggedIn) OnMessage(ctx context.Context, m *pb.UserLoggedIn) (*emptypb.Empty, error) {
	return reply(l.h.Handle(ctx, pipe.Incoming{
		Kind: pipe.KindUserLoggedIn, EventID: m.GetId(), Namespace: m.GetNamespace(),
		UserID: m.GetUserId(), Timestamp: m.GetTimestamp(),
		PlatformID: m.GetPayload().GetUserAuthentication().GetPlatformId(),
		Country:    m.GetPayload().GetUserAccount().GetCountry(),
	}))
}

type thirdPartyLoggedIn struct{ h Handler }

func (l *thirdPartyLoggedIn) OnMessage(ctx context.Context, m *pb.UserThirdPartyLoggedIn) (*emptypb.Empty, error) {
	return reply(l.h.Handle(ctx, pipe.Incoming{
		Kind: pipe.KindUserThirdPartyLoggedIn, EventID: m.GetId(), Namespace: m.GetNamespace(),
		UserID: m.GetUserId(), Timestamp: m.GetTimestamp(),
		PlatformID: m.GetPayload().GetUserAuthentication().GetPlatformId(),
		Country:    m.GetPayload().GetUserAccount().GetCountry(),
	}))
}
