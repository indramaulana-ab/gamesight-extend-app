// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package service

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/AccelByte/gamesight-extend-app/event-handler/internal/pipe"
	integrationpb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/ecommerce/integration/v1"
	orderpb "github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/ecommerce/order/v1"
)

func TestOrderFulfilled_MapsRealMoney(t *testing.T) {
	r := &recorder{}
	conn := dial(t, r)
	_, err := orderpb.NewOrderProcessingOrderFulfilledServiceClient(conn).OnMessage(context.Background(), &orderpb.OrderFulfilled{
		Id: "evt-9", Namespace: "studioa-game1", UserId: "game-u1", Timestamp: "2026-12-22T00:00:00Z",
		Payload: &orderpb.OrderFulfilledPayloadData{Order: &orderpb.Order{
			OrderNo: "O123", Namespace: "studioa-game1", UserId: "game-u1", Region: "US", Language: "en",
			Price: 999, DiscountedPrice: 499, ActualPaid: 499, Sandbox: false,
			Currency: &orderpb.CurrencySummary{CurrencyCode: "USD", CurrencyType: "REAL", Decimals: 2},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := pipe.Purchase{Kind: pipe.KindOrderFulfilled, TransactionID: "order:O123", Namespace: "studioa-game1",
		UserID: "game-u1", Timestamp: "2026-12-22T00:00:00Z", Country: "US", Language: "en",
		Currency: "USD", Amount: 4.99, Fulfilled: true}
	if len(r.purchases) != 1 || r.purchases[0] != want {
		t.Fatalf("got %+v, want %+v", r.purchases, want)
	}
}

func TestOrderFulfilled_VirtualCurrencyHasNoRevenue(t *testing.T) {
	r := &recorder{}
	conn := dial(t, r)
	_, err := orderpb.NewOrderProcessingOrderFulfilledServiceClient(conn).OnMessage(context.Background(), &orderpb.OrderFulfilled{
		Id: "evt-10", Namespace: "studioa-game1", UserId: "game-u1",
		Payload: &orderpb.OrderFulfilledPayloadData{Order: &orderpb.Order{
			OrderNo: "O124", ActualPaid: 100,
			Currency: &orderpb.CurrencySummary{CurrencyCode: "COIN", CurrencyType: "VIRTUAL"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := r.purchases[0]
	// The order's own namespace and user ID are empty here: the envelope's are used.
	if !got.Virtual || got.Amount != 0 || got.Currency != "" || got.Namespace != "studioa-game1" || got.UserID != "game-u1" {
		t.Fatalf("got %+v", got)
	}
}

func TestIapProcessed_Maps(t *testing.T) {
	cases := []struct {
		name, typ, status string
		price             float64
		wantPlatform      string
		wantAmount        float64
		wantFulfilled     bool
	}{
		{"steam fulfilled", "STEAM", "FULFILLED", 4.99, "steam", 4.99, true},
		{"apple milliunits", "APPLE", "FULFILLED", 4990, "apple", 4.99, true},
		{"google without price", "GOOGLE", "FULFILLED", 0, "google", 0, true},
		{"only verified", "XBOX", "VERIFIED", 9.99, "xbox", 9.99, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &recorder{}
			conn := dial(t, r)
			_, err := integrationpb.NewIapProcessingIapProcessedServiceClient(conn).OnMessage(context.Background(), &integrationpb.IapProcessed{
				Id: "evt-11", Namespace: "studioa-game2", UserId: "game-u2", Timestamp: "2026-12-22T00:00:00Z",
				Payload: &integrationpb.IapProcessedPayloadData{Iap: &integrationpb.Iap{
					IapOrderNo: "I77", Namespace: "studioa-game2", UserId: "game-u2", Type: tc.typ, Status: tc.status,
					Price: tc.price, Currency: "EUR", Region: "DE", Language: "de", Sandbox: true,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			want := pipe.Purchase{Kind: pipe.KindIapProcessed, TransactionID: "iap:I77", Namespace: "studioa-game2",
				UserID: "game-u2", Timestamp: "2026-12-22T00:00:00Z", Platform: tc.wantPlatform, Country: "DE",
				Language: "de", Currency: "EUR", Amount: tc.wantAmount, Sandbox: true, Fulfilled: tc.wantFulfilled}
			if len(r.purchases) != 1 || r.purchases[0] != want {
				t.Fatalf("got %+v, want %+v", r.purchases, want)
			}
		})
	}
}

func TestPurchasesOff_NotServed(t *testing.T) {
	// With GAMESIGHT_PURCHASE_EVENT_TYPE empty the purchase services are not
	// registered, so Extend does not subscribe the app to those topics.
	conn := dialWith(t, &recorder{}, false)
	_, err := orderpb.NewOrderProcessingOrderFulfilledServiceClient(conn).OnMessage(context.Background(), &orderpb.OrderFulfilled{})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("orderFulfilled must not be served, got %v", err)
	}
	_, err = integrationpb.NewIapProcessingIapProcessedServiceClient(conn).OnMessage(context.Background(), &integrationpb.IapProcessed{})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("iapProcessed must not be served, got %v", err)
	}
}
