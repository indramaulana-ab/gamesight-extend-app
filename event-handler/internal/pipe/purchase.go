// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package pipe

import (
	"context"
	"strings"

	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

// AGS purchase event kinds the event handler subscribes to.
const (
	// KindOrderFulfilled is an AGS store order that was paid and granted.
	KindOrderFulfilled = "orderFulfilled"
	// KindIapProcessed is a purchase made on a platform store (Steam, Xbox,
	// PlayStation, Apple, Google, Epic Games, Twitch) and synced to AGS.
	KindIapProcessed = "iapProcessed"
)

// Purchase outcomes, in addition to the shared ones.
const (
	// OutcomeNotFulfilled is an IAP event for a purchase that was only
	// verified, or that failed.
	OutcomeNotFulfilled = "skipped_not_fulfilled"
	OutcomeSandbox      = "skipped_sandbox"
	OutcomeVirtual      = "skipped_virtual_currency"
)

// Transaction ID prefixes. Gamesight processes one event per transaction ID,
// so a purchase reported twice (a redelivery, or a second fulfilled IAP event
// for the same order) is counted once.
const (
	OrderTransactionPrefix = "order:"
	IapTransactionPrefix   = "iap:"
)

// Purchase is an AGS purchase reduced to what the rules need.
type Purchase struct {
	Kind string
	// TransactionID is OrderTransactionPrefix + the order number, or
	// IapTransactionPrefix + the IAP order number.
	TransactionID string
	// Namespace and UserID are the game namespace and the buyer's user ID in
	// it, the same ID the GDPR app deletes.
	Namespace string
	UserID    string
	Timestamp string
	// Platform is the lower-cased IAP store (steam, xbox, playstation, apple,
	// google, epicgames, twitch). Empty for an AGS store order.
	Platform string
	Country  string
	Language string
	// Currency is the ISO 4217 code of a real-money purchase.
	Currency string
	// Amount is what the player paid, in major units (4.99, not 499). Zero
	// when the price is unknown or the purchase was free.
	Amount float64
	// Virtual is true for a store order paid in virtual currency.
	Virtual bool
	// Sandbox is true for a test purchase.
	Sandbox bool
	// Fulfilled is false for an IAP that was only verified, or that failed.
	Fulfilled bool
}

// HandlePurchase applies the rules to one purchase and sends it. Like Handle,
// it returns an error only when trying again may succeed.
func (f *Forwarder) HandlePurchase(ctx context.Context, p Purchase) error {
	game, outcome, ok := f.checkPurchase(ctx, p)
	if !ok {
		f.observe(p.Kind, EventNone, outcome)
		return nil
	}
	ev := gamesight.Event{
		Type:          f.settings.PurchaseType,
		UserID:        p.UserID,
		Timestamp:     p.Timestamp,
		TransactionID: p.TransactionID,
		// AGS purchase events carry no IP either: Gamesight records the
		// cluster's egress IP, as for logins.
		Identifiers: gamesight.Identifiers{Platform: p.Platform, Country: p.Country, Language: p.Language},
	}
	if !p.Virtual && p.Amount > 0 && p.Currency != "" {
		ev.RevenueAmount = p.Amount
		ev.RevenueCurrency = strings.ToUpper(p.Currency)
	}
	return f.send(ctx, p.Kind, p.Namespace, game.IngestKey, ev, false)
}

// checkPurchase runs the purchase rules, local ones first:
//
//  1. the purchase was fulfilled
//  2. it is not a sandbox purchase, unless sandbox purchases are included
//  3. it was not paid in virtual currency, unless those are included
//  4. the namespace is in GAMESIGHT_NAMESPACES
//  5. the IAP platform is not disabled (an AGS store order has none, and is
//     not subject to GAMESIGHT_SEND_WITHOUT_PLATFORM, which is about logins)
//  6. the buyer has accepted the consent policy
func (f *Forwarder) checkPurchase(ctx context.Context, p Purchase) (game config.Game, outcome string, ok bool) {
	switch {
	case !p.Fulfilled:
		return game, OutcomeNotFulfilled, false
	case p.Sandbox && !f.settings.PurchaseIncludeSandbox:
		return game, OutcomeSandbox, false
	case p.Virtual && !f.settings.PurchaseIncludeVirtual:
		return game, OutcomeVirtual, false
	}
	game, found := f.namespaces.Lookup(p.Namespace)
	if !found {
		return game, OutcomeUnmappedNS, false
	}
	if p.Platform != "" && f.settings.DisabledPlatforms[p.Platform] {
		return game, OutcomePlatformOff, false
	}
	outcome, ok = f.consented(ctx, p.Kind, p.Namespace, p.UserID)
	return game, outcome, ok
}
