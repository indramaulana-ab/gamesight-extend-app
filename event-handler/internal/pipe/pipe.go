// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package pipe decides whether an AGS event goes to Gamesight, and sends it.
//
// An event is sent only when every rule passes, checked in this order:
//
//  1. the AGS event kind has a Gamesight event type in the mapping
//  2. the namespace is in GAMESIGHT_NAMESPACES
//  3. the player's platform is not disabled
//  4. the player has accepted the consent policy
//
// When consent cannot be checked (AGS Legal is down), the event is not sent.
package pipe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

// AGS event kinds the event handler subscribes to. They are the keys of the
// GAMESIGHT_EVENT_MAPPING setting.
const (
	KindUserAccountCreated     = "userAccountCreated"
	KindGameUserAccountCreated = "gameUserAccountCreated"
	KindUserLoggedIn           = "userLoggedIn"
	KindUserThirdPartyLoggedIn = "userThirdPartyLoggedIn"
)

// KnownKinds lists the kinds this app can receive.
var KnownKinds = []string{KindUserAccountCreated, KindGameUserAccountCreated, KindUserLoggedIn, KindUserThirdPartyLoggedIn}

// Outcomes, used as the metric label.
const (
	OutcomeSent           = "sent"
	OutcomeUnmappedKind   = "skipped_unmapped_event"
	OutcomeUnmappedNS     = "skipped_unmapped_namespace"
	OutcomePlatformOff    = "skipped_platform_disabled"
	OutcomeNoPlatform     = "skipped_no_platform"
	OutcomeNoConsent      = "skipped_no_consent"
	OutcomeConsentUnknown = "skipped_consent_unknown"
	OutcomeDropped        = "dropped_rejected"
	OutcomeRetry          = "failed_retryable"
)

// Incoming is an AGS event reduced to what the rules need.
type Incoming struct {
	Kind string
	// EventID is the AGS event ID. It is sent as Gamesight's transaction_id, so
	// a redelivered event is processed once.
	EventID   string
	Namespace string
	UserID    string
	Timestamp string
	// PlatformID is the login platform (steam, epicgames, ps5, …), empty when
	// the event does not carry one.
	PlatformID string
	Country    string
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
	// Mapping maps an AGS event kind to a Gamesight event type.
	Mapping map[string]string
	// DisabledPlatforms are platform IDs whose events are never sent.
	DisabledPlatforms map[string]bool
	// SendWithoutPlatform decides events that carry no platform (registration).
	SendWithoutPlatform bool
}

// ParseSettings reads the forwarding rules from their raw setting values.
func ParseSettings(mappingJSON, disabledPlatforms string, sendWithoutPlatform bool) (Settings, error) {
	s := Settings{DisabledPlatforms: map[string]bool{}, SendWithoutPlatform: sendWithoutPlatform}
	if strings.TrimSpace(mappingJSON) == "" {
		return s, errors.New("GAMESIGHT_EVENT_MAPPING is empty: map at least one AGS event to a Gamesight event type")
	}
	if err := json.Unmarshal([]byte(mappingJSON), &s.Mapping); err != nil {
		return s, fmt.Errorf("GAMESIGHT_EVENT_MAPPING is not a JSON object of strings: %w", err)
	}
	known := map[string]bool{}
	for _, k := range KnownKinds {
		known[k] = true
	}
	var errs []error
	for kind, typ := range s.Mapping {
		if !known[kind] {
			errs = append(errs, fmt.Errorf("GAMESIGHT_EVENT_MAPPING: unknown AGS event %q (known: %s)", kind, strings.Join(KnownKinds, ", ")))
		}
		if strings.TrimSpace(typ) == "" {
			errs = append(errs, fmt.Errorf("GAMESIGHT_EVENT_MAPPING: %q maps to an empty Gamesight event type", kind))
		}
	}
	if len(s.Mapping) == 0 {
		errs = append(errs, errors.New("GAMESIGHT_EVENT_MAPPING maps no events"))
	}
	for _, p := range strings.Split(disabledPlatforms, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			s.DisabledPlatforms[p] = true
		}
	}
	return s, errors.Join(errs...)
}

// Forwarder applies the rules and sends.
type Forwarder struct {
	settings   Settings
	namespaces config.Namespaces
	consent    Consent
	sender     Sender
	log        *slog.Logger
	// Observe is called with every outcome, for metrics. Optional.
	Observe func(kind, outcome string)
}

// NewForwarder returns a Forwarder.
func NewForwarder(s Settings, ns config.Namespaces, consent Consent, sender Sender, log *slog.Logger) *Forwarder {
	return &Forwarder{settings: s, namespaces: ns, consent: consent, sender: sender, log: log}
}

// Handle applies the rules to one event. It returns an error only when trying
// again may succeed (Gamesight rate limiting or unavailable); every other
// outcome, including a rejected event, returns nil so it is not redelivered.
func (f *Forwarder) Handle(ctx context.Context, in Incoming) error {
	outcome, err := f.handle(ctx, in)
	if f.Observe != nil {
		f.Observe(in.Kind, outcome)
	}
	return err
}

func (f *Forwarder) handle(ctx context.Context, in Incoming) (string, error) {
	gsType, ok := f.settings.Mapping[in.Kind]
	if !ok {
		return OutcomeUnmappedKind, nil
	}
	game, ok := f.namespaces.Lookup(in.Namespace)
	if !ok {
		return OutcomeUnmappedNS, nil
	}
	platform := strings.ToLower(in.PlatformID)
	switch {
	case platform == "" && !f.settings.SendWithoutPlatform:
		return OutcomeNoPlatform, nil
	case platform != "" && f.settings.DisabledPlatforms[platform]:
		return OutcomePlatformOff, nil
	}

	allowed, err := f.consent.Allowed(ctx, in.Namespace, in.UserID)
	if err != nil {
		f.log.Warn("consent unknown, event not sent", "kind", in.Kind, "namespace", in.Namespace, "error", err)
		return OutcomeConsentUnknown, nil
	}
	if !allowed {
		return OutcomeNoConsent, nil
	}

	ev := gamesight.Event{
		Type:          gsType,
		UserID:        in.UserID,
		Timestamp:     in.Timestamp,
		TransactionID: in.EventID,
		// AGS IAM events carry no IP address, which Gamesight marks as required.
		Identifiers: gamesight.Identifiers{Platform: platform, Country: in.Country},
	}
	if err := f.sender.SendEvent(ctx, game.IngestKey, ev); err != nil {
		var apiErr *gamesight.APIError
		status := 0
		if errors.As(err, &apiErr) {
			status = apiErr.Status
		}
		if gamesight.IsRetryable(err) {
			f.log.Warn("Gamesight unavailable, event will be retried", "kind", in.Kind, "namespace", in.Namespace, "status", status)
			return OutcomeRetry, fmt.Errorf("gamesight send failed (HTTP %d), retryable", status)
		}
		f.log.Error("Gamesight rejected event, dropped", "kind", in.Kind, "namespace", in.Namespace, "status", status)
		if apiErr != nil {
			f.log.Debug("Gamesight error body", "kind", in.Kind, "body", apiErr.Body)
		}
		return OutcomeDropped, nil
	}
	return OutcomeSent, nil
}
