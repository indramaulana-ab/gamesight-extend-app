// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package pipe decides whether an AGS login or purchase event goes to
// Gamesight, and sends it. Purchases are handled in purchase.go.
//
// A login is sent only when every rule passes, checked in this order:
//
//  1. it is a real login, not a token refresh
//  2. the namespace is in GAMESIGHT_NAMESPACES
//  3. the player's platform is not disabled
//  4. the player has accepted the consent policy
//
// When consent cannot be checked (AGS Legal is down), nothing is sent.
//
// A login that passes also sends a registration event with the transaction ID
// "registration:<userId>". Gamesight processes one event per transaction ID, so
// only a player's first consented login registers them. IAM's account-created
// events are not used: a headless platform login never publishes
// userAccountCreated, thirdPartyAccountCreated also fires on a platform link,
// gameUserAccountCreated also fires on links and user-mapping lookups, and all
// three carry the publisher user ID instead of the game user ID.
package pipe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

// AGS event kinds the event handler subscribes to.
const (
	KindUserLoggedIn           = "userLoggedIn"
	KindUserThirdPartyLoggedIn = "userThirdPartyLoggedIn"
)

// RegistrationTransactionPrefix starts the transaction ID of a registration event.
const RegistrationTransactionPrefix = "registration:"

// EventNone is the event label of an outcome decided before anything was sent.
const EventNone = "none"

// Outcomes, used as the metric label.
const (
	OutcomeSent           = "sent"
	OutcomeRefresh        = "skipped_refresh"
	OutcomeUnmappedNS     = "skipped_unmapped_namespace"
	OutcomePlatformOff    = "skipped_platform_disabled"
	OutcomeNoPlatform     = "skipped_no_platform"
	OutcomeNoConsent      = "skipped_no_consent"
	OutcomeConsentUnknown = "skipped_consent_unknown"
	OutcomeDropped        = "dropped_rejected"
	// OutcomeRegistrationRejected is a registration Gamesight answered with a
	// 4xx other than 401/403. It is most likely a repeat of a registration
	// Gamesight already has, so it is logged at DEBUG only.
	OutcomeRegistrationRejected = "registration_rejected"
	OutcomeRetry                = "failed_retryable"
)

// Incoming is an AGS login event reduced to what the rules need.
type Incoming struct {
	Kind string
	// EventID is the AGS event ID. It is sent as the login's transaction_id, so
	// a redelivered event is processed once.
	EventID string
	// Namespace and UserID come from the event envelope. For login events they
	// are the game namespace and the player's user ID in it, the same ID the
	// GDPR app deletes.
	Namespace string
	UserID    string
	Timestamp string
	// Refresh is true when IAM published the event for a token refresh.
	Refresh bool
	// PlatformID is the login platform (steam, epicgames, ps5, …), empty when
	// the event does not carry one (a username or email password login).
	PlatformID string
	// Country is the login country resolved by IAM, or the account country.
	Country string
}

// Consent checks the consent policy.
type Consent interface {
	Allowed(ctx context.Context, namespace, userID string) (bool, error)
}

// Sender sends an event to Gamesight.
type Sender interface {
	SendEvent(ctx context.Context, ingestKey string, ev gamesight.Event) error
}

// Settings are the forwarding rules.
type Settings struct {
	// LoginType is the Gamesight event type sent for a login.
	LoginType string
	// RegistrationType is the Gamesight event type sent alongside a login.
	// Empty turns registration off.
	RegistrationType string
	// DisabledPlatforms are platform IDs whose events are never sent.
	DisabledPlatforms map[string]bool
	// SendWithoutPlatform decides logins that carry no platform.
	SendWithoutPlatform bool
	// PurchaseType is the Gamesight event type sent for a purchase. Empty
	// turns purchases off.
	PurchaseType string
	// PurchaseIncludeVirtual also sends store orders paid in virtual currency,
	// without revenue.
	PurchaseIncludeVirtual bool
	// PurchaseIncludeSandbox also sends sandbox (test) purchases.
	PurchaseIncludeSandbox bool
}

// SetPurchase adds the purchase rules to settings made by ParseSettings.
func (s *Settings) SetPurchase(eventType string, includeVirtual, includeSandbox bool) error {
	s.PurchaseType = strings.TrimSpace(eventType)
	s.PurchaseIncludeVirtual = includeVirtual
	s.PurchaseIncludeSandbox = includeSandbox
	if s.PurchaseType != "" && (s.PurchaseType == s.LoginType || s.PurchaseType == s.RegistrationType) {
		return fmt.Errorf("GAMESIGHT_PURCHASE_EVENT_TYPE %q is also the login or registration event type", s.PurchaseType)
	}
	return nil
}

// ParseSettings reads the forwarding rules from their raw setting values.
func ParseSettings(loginType, registrationType, disabledPlatforms string, sendWithoutPlatform bool) (Settings, error) {
	s := Settings{
		LoginType:           strings.TrimSpace(loginType),
		RegistrationType:    strings.TrimSpace(registrationType),
		DisabledPlatforms:   map[string]bool{},
		SendWithoutPlatform: sendWithoutPlatform,
	}
	if s.LoginType == "" {
		return s, errors.New("GAMESIGHT_LOGIN_EVENT_TYPE is empty: set the Gamesight event type for a login")
	}
	if s.LoginType == s.RegistrationType {
		return s, fmt.Errorf("GAMESIGHT_LOGIN_EVENT_TYPE and GAMESIGHT_REGISTRATION_EVENT_TYPE are both %q", s.LoginType)
	}
	for _, p := range strings.Split(disabledPlatforms, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			s.DisabledPlatforms[p] = true
		}
	}
	return s, nil
}

// Forwarder applies the rules and sends.
type Forwarder struct {
	settings   Settings
	namespaces config.Namespaces
	consent    Consent
	sender     Sender
	log        *slog.Logger
	// Observe is called with every outcome, for metrics. kind is the AGS event
	// kind; event is the Gamesight event type, or EventNone when the outcome
	// was decided before sending. Optional.
	Observe func(kind, event, outcome string)
}

// NewForwarder returns a Forwarder.
func NewForwarder(s Settings, ns config.Namespaces, consent Consent, sender Sender, log *slog.Logger) *Forwarder {
	return &Forwarder{settings: s, namespaces: ns, consent: consent, sender: sender, log: log}
}

// Handle applies the rules to one login event. It returns an error only when
// trying again may succeed (Gamesight rate limiting or unavailable); every
// other outcome, including a rejected event, returns nil so it is not
// redelivered.
//
// The registration is sent before the login. If either send fails with a
// retryable error, Handle stops and returns the error, and the whole event is
// redelivered. Both events have stable transaction IDs, so whatever Gamesight
// already accepted is not counted twice.
func (f *Forwarder) Handle(ctx context.Context, in Incoming) error {
	game, outcome, ok := f.check(ctx, in)
	if !ok {
		f.observe(in.Kind, EventNone, outcome)
		return nil
	}

	base := gamesight.Event{
		UserID:    in.UserID,
		Timestamp: in.Timestamp,
		// AGS IAM events reach Extend without the IP address. The ip field is
		// left out (Gamesight then records the request's source address, the
		// cluster's egress IP) and the login country is sent instead.
		Identifiers: gamesight.Identifiers{Platform: strings.ToLower(in.PlatformID), Country: in.Country},
	}

	if f.settings.RegistrationType != "" {
		reg := base
		reg.Type = f.settings.RegistrationType
		reg.TransactionID = RegistrationTransactionPrefix + in.UserID
		if err := f.send(ctx, in.Kind, in.Namespace, game.IngestKey, reg, true); err != nil {
			return err
		}
	}

	login := base
	login.Type = f.settings.LoginType
	login.TransactionID = in.EventID
	return f.send(ctx, in.Kind, in.Namespace, game.IngestKey, login, false)
}

// check runs the rules. ok is false when the event must not be sent, with the
// reason in outcome.
func (f *Forwarder) check(ctx context.Context, in Incoming) (game config.Game, outcome string, ok bool) {
	if in.Refresh {
		return game, OutcomeRefresh, false
	}
	game, found := f.namespaces.Lookup(in.Namespace)
	if !found {
		return game, OutcomeUnmappedNS, false
	}
	platform := strings.ToLower(in.PlatformID)
	switch {
	case platform == "" && !f.settings.SendWithoutPlatform:
		return game, OutcomeNoPlatform, false
	case platform != "" && f.settings.DisabledPlatforms[platform]:
		return game, OutcomePlatformOff, false
	}

	outcome, ok = f.consented(ctx, in.Kind, in.Namespace, in.UserID)
	return game, outcome, ok
}

// consented checks the consent policy, the last and only remote rule.
func (f *Forwarder) consented(ctx context.Context, kind, namespace, userID string) (outcome string, ok bool) {
	allowed, err := f.consent.Allowed(ctx, namespace, userID)
	if err != nil {
		f.log.Warn("consent unknown, event not sent", "kind", kind, "namespace", namespace, "error", err)
		return OutcomeConsentUnknown, false
	}
	if !allowed {
		return OutcomeNoConsent, false
	}
	return "", true
}

// send posts one event. It returns an error only when the send is worth retrying.
func (f *Forwarder) send(ctx context.Context, kind, namespace, key string, ev gamesight.Event, registration bool) error {
	err := f.sender.SendEvent(ctx, key, ev)
	if err == nil {
		f.observe(kind, ev.Type, OutcomeSent)
		return nil
	}

	var apiErr *gamesight.APIError
	status := 0
	if errors.As(err, &apiErr) {
		status = apiErr.Status
	}
	if gamesight.IsRetryable(err) {
		f.log.Warn("Gamesight unavailable, event will be retried", "kind", kind, "event", ev.Type, "namespace", namespace, "status", status)
		f.observe(kind, ev.Type, OutcomeRetry)
		return fmt.Errorf("gamesight %s send failed (HTTP %d), retryable", ev.Type, status)
	}

	authFailed := status == http.StatusUnauthorized || status == http.StatusForbidden
	if registration && apiErr != nil && !authFailed {
		// Every forwarded login sends a registration, so after the first one
		// Gamesight may refuse the repeats. Logging those at ERROR would flood
		// the logs; a bad key still shows up at ERROR through the 401/403 path.
		f.log.Debug("Gamesight rejected registration, most likely already registered", "kind", kind, "namespace", namespace, "status", status)
		f.observe(kind, ev.Type, OutcomeRegistrationRejected)
		return nil
	}

	f.log.Error("Gamesight rejected event, dropped", "kind", kind, "event", ev.Type, "namespace", namespace, "status", status)
	if apiErr != nil {
		f.log.Debug("Gamesight error body", "kind", kind, "event", ev.Type, "body", apiErr.Body)
	}
	f.observe(kind, ev.Type, OutcomeDropped)
	return nil
}

func (f *Forwarder) observe(kind, event, outcome string) {
	// Every outcome, skips and successful sends included, is otherwise only a
	// metric. At DEBUG it is logged too, so a deployment can be checked from
	// its logs. No user ID: the logs must not identify the player.
	f.log.Debug("event handled", "kind", kind, "event", event, "outcome", outcome)
	if f.Observe != nil {
		f.Observe(kind, event, outcome)
	}
}
