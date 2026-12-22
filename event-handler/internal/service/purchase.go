// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package service

import (
	"context"
	"math"
	"strings"

	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/pipe"
	integrationpb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/ecommerce/integration/v1"
	orderpb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/ecommerce/order/v1"
)

type orderFulfilled struct{ h Handler }

// OnMessage maps an AGS store order. Prices are in the currency's minor units
// (499 with 2 decimals is 4.99); actualPaid is the total after discounts.
func (o *orderFulfilled) OnMessage(ctx context.Context, m *orderpb.OrderFulfilled) (*emptypb.Empty, error) {
	ord := m.GetPayload().GetOrder()
	cur := ord.GetCurrency()
	p := pipe.Purchase{
		Kind:          pipe.KindOrderFulfilled,
		TransactionID: pipe.OrderTransactionPrefix + first(ord.GetOrderNo(), m.GetId()),
		Namespace:     first(ord.GetNamespace(), m.GetNamespace()),
		UserID:        first(ord.GetUserId(), m.GetUserId()),
		Timestamp:     m.GetTimestamp(),
		Country:       ord.GetRegion(),
		Language:      ord.GetLanguage(),
		Virtual:       strings.EqualFold(cur.GetCurrencyType(), "VIRTUAL"),
		Sandbox:       ord.GetSandbox(),
		Fulfilled:     true,
	}
	if !p.Virtual {
		p.Currency = cur.GetCurrencyCode()
		p.Amount = float64(ord.GetActualPaid()) / math.Pow10(int(cur.GetDecimals()))
	}
	return reply(o.h.HandlePurchase(ctx, p))
}

type iapProcessed struct{ h Handler }

// OnMessage maps a platform-store purchase synced to AGS.
func (i *iapProcessed) OnMessage(ctx context.Context, m *integrationpb.IapProcessed) (*emptypb.Empty, error) {
	iap := m.GetPayload().GetIap()
	platform := strings.ToLower(iap.GetType())
	return reply(i.h.HandlePurchase(ctx, pipe.Purchase{
		Kind:          pipe.KindIapProcessed,
		TransactionID: pipe.IapTransactionPrefix + first(iap.GetIapOrderNo(), m.GetId()),
		Namespace:     first(iap.GetNamespace(), m.GetNamespace()),
		UserID:        first(iap.GetUserId(), m.GetUserId()),
		Timestamp:     m.GetTimestamp(),
		Platform:      platform,
		Country:       iap.GetRegion(),
		Language:      iap.GetLanguage(),
		Currency:      iap.GetCurrency(),
		Amount:        iapAmount(platform, iap.GetPrice()),
		Sandbox:       iap.GetSandbox(),
		Fulfilled:     strings.EqualFold(iap.GetStatus(), "FULFILLED"),
	}))
}

// iapAmount converts an IAP price to major units. AGS copies Apple's price as
// Apple reports it, in milliunits (4990 is 4.99). For Steam, Xbox and
// PlayStation it is the price the game sent when syncing, which AGS documents
// only as "product price" and is taken as major units. The other stores leave
// it empty, and the purchase is sent without revenue.
func iapAmount(platform string, price float64) float64 {
	if price <= 0 {
		return 0
	}
	if platform == "apple" {
		return price / 1000
	}
	return price
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
