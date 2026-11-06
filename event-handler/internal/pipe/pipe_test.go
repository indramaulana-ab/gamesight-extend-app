// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package pipe

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/AccelByte/gamesight-extend-app/pkg/config"
	"github.com/AccelByte/gamesight-extend-app/pkg/gamesight"
)

type fakeConsent struct {
	allowed bool
	err     error
	calls   int
}

func (c *fakeConsent) Allowed(context.Context, string, string) (bool, error) {
	c.calls++
	return c.allowed, c.err
}

type fakeSender struct {
	sent []gamesight.Event
	keys []string
	err  error
}

func (s *fakeSender) SendEvent(_ context.Context, key string, ev gamesight.Event) error {
	if s.err != nil {
		return s.err
	}
	s.sent = append(s.sent, ev)
	s.keys = append(s.keys, key)
	return nil
}

func settings(t *testing.T, disabled string, sendWithoutPlatform bool) Settings {
	t.Helper()
	s, err := ParseSettings(`{"userLoggedIn":"login","userAccountCreated":"registration"}`, disabled, sendWithoutPlatform)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var namespaces = config.Namespaces{
	"studioa-game1": {GameID: 101, IngestKey: "ingest-game1"},
	"studioa-game2": {GameID: 202, IngestKey: "ingest-game2"},
}

func login(ns, platform string) Incoming {
	return Incoming{Kind: KindUserLoggedIn, EventID: "evt-1", Namespace: ns, UserID: "u1", PlatformID: platform, Timestamp: "2026-11-06T00:00:00Z"}
}

type run struct {
	f       *Forwarder
	consent *fakeConsent
	sender  *fakeSender
	logs    *bytes.Buffer
	seen    []string
}

func newRun(t *testing.T, s Settings) *run {
	r := &run{consent: &fakeConsent{allowed: true}, sender: &fakeSender{}, logs: &bytes.Buffer{}}
	r.f = NewForwarder(s, namespaces, r.consent, r.sender, slog.New(slog.NewJSONHandler(r.logs, nil)))
	r.f.Observe = func(_, outcome string) { r.seen = append(r.seen, outcome) }
	return r
}

func TestHandle_Sends(t *testing.T) {
	r := newRun(t, settings(t, "", false))
	if err := r.f.Handle(context.Background(), login("studioa-game2", "Steam")); err != nil {
		t.Fatal(err)
	}
	if len(r.sender.sent) != 1 {
		t.Fatalf("want 1 event, got %d", len(r.sender.sent))
	}
	ev := r.sender.sent[0]
	if ev.Type != "login" || ev.UserID != "u1" || ev.TransactionID != "evt-1" || ev.Identifiers.Platform != "steam" {
		t.Fatalf("unexpected event %+v", ev)
	}
	if r.sender.keys[0] != "ingest-game2" {
		t.Fatalf("want the game2 key, got %s", r.sender.keys[0])
	}
	if r.seen[0] != OutcomeSent {
		t.Fatalf("outcome %s", r.seen[0])
	}
}

func TestHandle_Skips(t *testing.T) {
	cases := []struct {
		name    string
		s       Settings
		in      Incoming
		consent fakeConsent
		want    string
	}{
		{"unmapped kind", settings(t, "", true), Incoming{Kind: KindUserThirdPartyLoggedIn, Namespace: "studioa-game1"}, fakeConsent{allowed: true}, OutcomeUnmappedKind},
		{"unmapped namespace", settings(t, "", true), login("studioa-game3", "steam"), fakeConsent{allowed: true}, OutcomeUnmappedNS},
		{"studio namespace", settings(t, "", true), login("studioa", "steam"), fakeConsent{allowed: true}, OutcomeUnmappedNS},
		{"platform disabled", settings(t, "ps5, Steam", true), login("studioa-game1", "STEAM"), fakeConsent{allowed: true}, OutcomePlatformOff},
		{"no platform, policy off", settings(t, "", false), login("studioa-game1", ""), fakeConsent{allowed: true}, OutcomeNoPlatform},
		{"no consent", settings(t, "", true), login("studioa-game1", "steam"), fakeConsent{allowed: false}, OutcomeNoConsent},
		{"consent unknown", settings(t, "", true), login("studioa-game1", "steam"), fakeConsent{err: errors.New("legal down")}, OutcomeConsentUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, tc.s)
			*r.consent = tc.consent
			if err := r.f.Handle(context.Background(), tc.in); err != nil {
				t.Fatalf("a skipped event must not be redelivered, got %v", err)
			}
			if len(r.sender.sent) != 0 || r.seen[0] != tc.want {
				t.Fatalf("sent=%d outcome=%s, want %s", len(r.sender.sent), r.seen[0], tc.want)
			}
		})
	}
}

func TestHandle_ConsentCheckedLast(t *testing.T) {
	// Cheap local rules run first, so Legal is not called for events that are skipped anyway.
	r := newRun(t, settings(t, "steam", true))
	_ = r.f.Handle(context.Background(), login("studioa-game1", "steam"))
	_ = r.f.Handle(context.Background(), login("unmapped", "epicgames"))
	if r.consent.calls != 0 {
		t.Fatalf("consent checked %d times", r.consent.calls)
	}
}

func TestHandle_NoPlatformAllowed(t *testing.T) {
	r := newRun(t, settings(t, "", true))
	in := Incoming{Kind: KindUserAccountCreated, EventID: "e", Namespace: "studioa-game1", UserID: "u1"}
	if err := r.f.Handle(context.Background(), in); err != nil || len(r.sender.sent) != 1 {
		t.Fatalf("err=%v sent=%d", err, len(r.sender.sent))
	}
	if r.sender.sent[0].Type != "registration" {
		t.Fatalf("got %s", r.sender.sent[0].Type)
	}
}

func TestHandle_GamesightFailures(t *testing.T) {
	t.Run("retryable is returned", func(t *testing.T) {
		r := newRun(t, settings(t, "", true))
		r.sender.err = &gamesight.APIError{Status: 503}
		if err := r.f.Handle(context.Background(), login("studioa-game1", "steam")); err == nil {
			t.Fatal("want an error so the event is redelivered")
		}
		if r.seen[0] != OutcomeRetry {
			t.Fatalf("outcome %s", r.seen[0])
		}
	})
	t.Run("rejected is dropped and logged without the user ID", func(t *testing.T) {
		r := newRun(t, settings(t, "", true))
		r.sender.err = &gamesight.APIError{Status: 422, Body: `{"extra":{"identifiers.ip":"required"},"user_id":"u1"}`}
		if err := r.f.Handle(context.Background(), login("studioa-game1", "steam")); err != nil {
			t.Fatalf("a rejected event must not be redelivered, got %v", err)
		}
		if r.seen[0] != OutcomeDropped || !strings.Contains(r.logs.String(), `"level":"ERROR"`) {
			t.Fatalf("outcome=%s logs=%s", r.seen[0], r.logs.String())
		}
		if strings.Contains(r.logs.String(), "u1") {
			t.Fatalf("logs leak the user ID: %s", r.logs.String())
		}
	})
}

func TestParseSettings_Errors(t *testing.T) {
	cases := []struct{ name, mapping, want string }{
		{"empty", "", "is empty"},
		{"not json", "[", "not a JSON object"},
		{"no events", "{}", "maps no events"},
		{"unknown kind", `{"orderCreated":"purchase"}`, "unknown AGS event"},
		{"empty type", `{"userLoggedIn":" "}`, "empty Gamesight event type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseSettings(tc.mapping, "", false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
