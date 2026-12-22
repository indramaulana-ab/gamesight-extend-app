// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package pipe

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

func purchaseSettings(t *testing.T, disabled string, includeVirtual, includeSandbox bool) Settings {
	t.Helper()
	s := settings(t, disabled, false)
	if err := s.SetPurchase("purchase", includeVirtual, includeSandbox); err != nil {
		t.Fatal(err)
	}
	return s
}

func storeOrder() Purchase {
	return Purchase{Kind: KindOrderFulfilled, TransactionID: "order:O1", Namespace: "studioa-game1", UserID: "u1",
		Timestamp: "2026-12-22T00:00:00Z", Country: "US", Language: "en", Currency: "usd", Amount: 4.99, Fulfilled: true}
}

func TestHandlePurchase_SendsRevenue(t *testing.T) {
	r := newRun(t, purchaseSettings(t, "", false, false))
	if err := r.f.HandlePurchase(context.Background(), storeOrder()); err != nil {
		t.Fatal(err)
	}
	if len(r.sender.sent) != 1 {
		t.Fatalf("want 1 event, got %+v", r.sender.sent)
	}
	ev := r.sender.sent[0]
	if ev.Type != "purchase" || ev.TransactionID != "order:O1" || ev.UserID != "u1" || ev.Timestamp != "2026-12-22T00:00:00Z" ||
		ev.RevenueAmount != 4.99 || ev.RevenueCurrency != "USD" ||
		ev.Identifiers != (gamesight.Identifiers{Country: "US", Language: "en"}) {
		t.Fatalf("unexpected event %+v", ev)
	}
	if r.sender.keys[0] != "ingest-game1" || r.seen[0] != (observed{KindOrderFulfilled, "purchase", OutcomeSent}) {
		t.Fatalf("keys=%v observed=%+v", r.sender.keys, r.seen)
	}
}

func TestHandlePurchase_WithoutRevenue(t *testing.T) {
	cases := map[string]func(p *Purchase){
		"free":             func(p *Purchase) { p.Amount = 0 },
		"no currency":      func(p *Purchase) { p.Currency = "" },
		"virtual included": func(p *Purchase) { p.Virtual = true; p.Currency = "COIN"; p.Amount = 100 },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRun(t, purchaseSettings(t, "", true, false))
			p := storeOrder()
			change(&p)
			if err := r.f.HandlePurchase(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			if len(r.sender.sent) != 1 || r.sender.sent[0].RevenueAmount != 0 || r.sender.sent[0].RevenueCurrency != "" {
				t.Fatalf("want a purchase without revenue, got %+v", r.sender.sent)
			}
		})
	}
}

func TestHandlePurchase_Skips(t *testing.T) {
	notFulfilled := storeOrder()
	notFulfilled.Fulfilled = false
	sandbox := storeOrder()
	sandbox.Sandbox = true
	virtual := storeOrder()
	virtual.Virtual = true
	unmapped := storeOrder()
	unmapped.Namespace = "studioa"
	steam := storeOrder()
	steam.Kind, steam.Platform = KindIapProcessed, "steam"

	cases := []struct {
		name    string
		s       Settings
		in      Purchase
		consent fakeConsent
		want    string
	}{
		{"not fulfilled", purchaseSettings(t, "", true, true), notFulfilled, fakeConsent{allowed: true}, OutcomeNotFulfilled},
		{"sandbox", purchaseSettings(t, "", false, false), sandbox, fakeConsent{allowed: true}, OutcomeSandbox},
		{"virtual currency", purchaseSettings(t, "", false, false), virtual, fakeConsent{allowed: true}, OutcomeVirtual},
		{"unmapped namespace", purchaseSettings(t, "", false, false), unmapped, fakeConsent{allowed: true}, OutcomeUnmappedNS},
		{"platform disabled", purchaseSettings(t, "steam", false, false), steam, fakeConsent{allowed: true}, OutcomePlatformOff},
		{"no consent", purchaseSettings(t, "", false, false), storeOrder(), fakeConsent{allowed: false}, OutcomeNoConsent},
		{"consent unknown", purchaseSettings(t, "", false, false), storeOrder(), fakeConsent{err: errors.New("legal down")}, OutcomeConsentUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, tc.s)
			*r.consent = tc.consent
			if err := r.f.HandlePurchase(context.Background(), tc.in); err != nil {
				t.Fatalf("a skipped purchase must not be redelivered, got %v", err)
			}
			if len(r.sender.sent) != 0 || len(r.seen) != 1 || r.seen[0] != (observed{tc.in.Kind, EventNone, tc.want}) {
				t.Fatalf("sent=%d observed=%+v, want %s", len(r.sender.sent), r.seen, tc.want)
			}
		})
	}
}

func TestHandlePurchase_IncludedSandboxAndStoreOrderIgnoresSendWithoutPlatform(t *testing.T) {
	// settings() sets SendWithoutPlatform false: that rule is about logins only.
	r := newRun(t, purchaseSettings(t, "", false, true))
	p := storeOrder()
	p.Sandbox = true
	if err := r.f.HandlePurchase(context.Background(), p); err != nil || len(r.sender.sent) != 1 {
		t.Fatalf("err=%v sent=%+v", err, r.sender.sent)
	}
}

func TestHandlePurchase_ConsentCheckedLast(t *testing.T) {
	r := newRun(t, purchaseSettings(t, "steam", false, false))
	p := storeOrder()
	p.Sandbox = true
	_ = r.f.HandlePurchase(context.Background(), p)
	p = storeOrder()
	p.Platform = "steam"
	_ = r.f.HandlePurchase(context.Background(), p)
	if r.consent.calls != 0 {
		t.Fatalf("consent checked %d times", r.consent.calls)
	}
}

func TestHandlePurchase_GamesightFailures(t *testing.T) {
	t.Run("retryable is returned", func(t *testing.T) {
		r := newRun(t, purchaseSettings(t, "", false, false))
		r.sender.errFor["purchase"] = &gamesight.APIError{Status: 503}
		if err := r.f.HandlePurchase(context.Background(), storeOrder()); err == nil {
			t.Fatal("want an error so the purchase is redelivered")
		}
		if r.seen[0] != (observed{KindOrderFulfilled, "purchase", OutcomeRetry}) {
			t.Fatalf("observed %+v", r.seen)
		}
	})
	t.Run("rejected is dropped at ERROR", func(t *testing.T) {
		r := newRun(t, purchaseSettings(t, "", false, false))
		r.sender.errFor["purchase"] = &gamesight.APIError{Status: 422}
		if err := r.f.HandlePurchase(context.Background(), storeOrder()); err != nil {
			t.Fatal(err)
		}
		if r.seen[0].outcome != OutcomeDropped || !strings.Contains(r.logs.String(), `"level":"ERROR"`) {
			t.Fatalf("observed=%+v logs=%s", r.seen, r.logs.String())
		}
	})
}

func TestSetPurchase(t *testing.T) {
	s := settings(t, "", false)
	if err := s.SetPurchase(" login ", false, false); err == nil || !strings.Contains(err.Error(), "GAMESIGHT_PURCHASE_EVENT_TYPE") {
		t.Fatalf("want a clash with the login type, got %v", err)
	}
	if err := s.SetPurchase("", false, false); err != nil || s.PurchaseType != "" {
		t.Fatalf("empty turns purchases off: err=%v type=%q", err, s.PurchaseType)
	}
}
