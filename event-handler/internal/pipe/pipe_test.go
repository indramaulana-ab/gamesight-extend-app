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

// fakeSender records sent events. errFor returns the error for an event type,
// so a test can fail the registration and the login separately.
type fakeSender struct {
	sent   []gamesight.Event
	keys   []string
	errFor map[string]error
}

func (s *fakeSender) SendEvent(_ context.Context, key string, ev gamesight.Event) error {
	if err := s.errFor[ev.Type]; err != nil {
		return err
	}
	s.sent = append(s.sent, ev)
	s.keys = append(s.keys, key)
	return nil
}

func settings(t *testing.T, disabled string, sendWithoutPlatform bool) Settings {
	t.Helper()
	s, err := ParseSettings("login", "registration", disabled, sendWithoutPlatform)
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
	return Incoming{Kind: KindUserLoggedIn, EventID: "evt-1", Namespace: ns, UserID: "u1",
		PlatformID: platform, Country: "ID", Timestamp: "2026-11-06T00:00:00Z"}
}

type observed struct{ kind, event, outcome string }

type run struct {
	f       *Forwarder
	consent *fakeConsent
	sender  *fakeSender
	logs    *bytes.Buffer
	seen    []observed
}

func newRun(t *testing.T, s Settings) *run {
	r := &run{consent: &fakeConsent{allowed: true}, sender: &fakeSender{errFor: map[string]error{}}, logs: &bytes.Buffer{}}
	r.f = NewForwarder(s, namespaces, r.consent, r.sender, slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	r.f.Observe = func(kind, event, outcome string) { r.seen = append(r.seen, observed{kind, event, outcome}) }
	return r
}

// Skips are otherwise silent: at DEBUG each outcome is logged, without the user ID.
func TestHandle_LogsOutcomeAtDebug(t *testing.T) {
	r := newRun(t, settings(t, "", false))
	*r.consent = fakeConsent{allowed: false}
	if err := r.f.Handle(context.Background(), login("studioa-game1", "steam")); err != nil {
		t.Fatal(err)
	}
	logs := r.logs.String()
	if !strings.Contains(logs, `"msg":"event handled"`) || !strings.Contains(logs, `"outcome":"`+OutcomeNoConsent+`"`) {
		t.Fatalf("outcome not logged at DEBUG: %s", logs)
	}
	if strings.Contains(logs, "u1") {
		t.Fatalf("logs leak the user ID: %s", logs)
	}
}

func TestHandle_SendsRegistrationThenLogin(t *testing.T) {
	r := newRun(t, settings(t, "", false))
	if err := r.f.Handle(context.Background(), login("studioa-game2", "Steam")); err != nil {
		t.Fatal(err)
	}
	if len(r.sender.sent) != 2 {
		t.Fatalf("want 2 events, got %d", len(r.sender.sent))
	}
	reg, lg := r.sender.sent[0], r.sender.sent[1]
	if reg.Type != "registration" || reg.TransactionID != "registration:u1" {
		t.Fatalf("unexpected registration %+v", reg)
	}
	if lg.Type != "login" || lg.TransactionID != "evt-1" {
		t.Fatalf("unexpected login %+v", lg)
	}
	for _, ev := range r.sender.sent {
		// D10: the user ID is the envelope user ID, the game-namespace user ID.
		if ev.UserID != "u1" || ev.Timestamp != "2026-11-06T00:00:00Z" ||
			ev.Identifiers.Platform != "steam" || ev.Identifiers.Country != "ID" || ev.Identifiers.IP != "" {
			t.Fatalf("unexpected event %+v", ev)
		}
	}
	for _, k := range r.sender.keys {
		if k != "ingest-game2" {
			t.Fatalf("want the game2 key, got %s", k)
		}
	}
	want := []observed{{KindUserLoggedIn, "registration", OutcomeSent}, {KindUserLoggedIn, "login", OutcomeSent}}
	if len(r.seen) != 2 || r.seen[0] != want[0] || r.seen[1] != want[1] {
		t.Fatalf("observed %+v", r.seen)
	}
}

func TestHandle_RegistrationOff(t *testing.T) {
	s, err := ParseSettings("login", "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	r := newRun(t, s)
	if err := r.f.Handle(context.Background(), login("studioa-game1", "steam")); err != nil {
		t.Fatal(err)
	}
	if len(r.sender.sent) != 1 || r.sender.sent[0].Type != "login" {
		t.Fatalf("want only the login, got %+v", r.sender.sent)
	}
}

func TestHandle_Skips(t *testing.T) {
	refresh := login("studioa-game1", "steam")
	refresh.Refresh = true
	cases := []struct {
		name    string
		s       Settings
		in      Incoming
		consent fakeConsent
		want    string
	}{
		{"token refresh", settings(t, "", true), refresh, fakeConsent{allowed: true}, OutcomeRefresh},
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
			if len(r.sender.sent) != 0 || len(r.seen) != 1 || r.seen[0] != (observed{KindUserLoggedIn, EventNone, tc.want}) {
				t.Fatalf("sent=%d observed=%+v, want %s", len(r.sender.sent), r.seen, tc.want)
			}
		})
	}
}

func TestHandle_ConsentCheckedLast(t *testing.T) {
	// Cheap local rules run first, so Legal is not called for events that are skipped anyway.
	r := newRun(t, settings(t, "steam", true))
	refresh := login("studioa-game1", "epicgames")
	refresh.Refresh = true
	_ = r.f.Handle(context.Background(), refresh)
	_ = r.f.Handle(context.Background(), login("studioa-game1", "steam"))
	_ = r.f.Handle(context.Background(), login("unmapped", "epicgames"))
	if r.consent.calls != 0 {
		t.Fatalf("consent checked %d times", r.consent.calls)
	}
}

func TestHandle_NoPlatformAllowed(t *testing.T) {
	r := newRun(t, settings(t, "", true))
	if err := r.f.Handle(context.Background(), login("studioa-game1", "")); err != nil || len(r.sender.sent) != 2 {
		t.Fatalf("err=%v sent=%d", err, len(r.sender.sent))
	}
	if r.sender.sent[1].Identifiers.Platform != "" {
		t.Fatalf("got platform %q", r.sender.sent[1].Identifiers.Platform)
	}
}

func TestHandle_GamesightFailures(t *testing.T) {
	t.Run("retryable registration stops before the login", func(t *testing.T) {
		r := newRun(t, settings(t, "", true))
		r.sender.errFor["registration"] = &gamesight.APIError{Status: 503}
		if err := r.f.Handle(context.Background(), login("studioa-game1", "steam")); err == nil {
			t.Fatal("want an error so the event is redelivered")
		}
		if len(r.sender.sent) != 0 || len(r.seen) != 1 || r.seen[0].outcome != OutcomeRetry {
			t.Fatalf("sent=%d observed=%+v", len(r.sender.sent), r.seen)
		}
	})
	t.Run("retryable login is returned", func(t *testing.T) {
		r := newRun(t, settings(t, "", true))
		r.sender.errFor["login"] = &gamesight.APIError{Status: 429}
		if err := r.f.Handle(context.Background(), login("studioa-game1", "steam")); err == nil {
			t.Fatal("want an error so the event is redelivered")
		}
		if r.seen[1] != (observed{KindUserLoggedIn, "login", OutcomeRetry}) {
			t.Fatalf("observed %+v", r.seen)
		}
	})
	t.Run("repeated registration is quiet and the login still goes", func(t *testing.T) {
		r := newRun(t, settings(t, "", true))
		r.sender.errFor["registration"] = &gamesight.APIError{Status: 422, Body: "duplicate transaction_id"}
		if err := r.f.Handle(context.Background(), login("studioa-game1", "steam")); err != nil {
			t.Fatal(err)
		}
		if len(r.sender.sent) != 1 || r.sender.sent[0].Type != "login" {
			t.Fatalf("want the login sent, got %+v", r.sender.sent)
		}
		if r.seen[0].outcome != OutcomeRegistrationRejected || strings.Contains(r.logs.String(), `"level":"ERROR"`) {
			t.Fatalf("observed=%+v logs=%s", r.seen, r.logs.String())
		}
	})
	t.Run("bad key on registration is an error", func(t *testing.T) {
		r := newRun(t, settings(t, "", true))
		r.sender.errFor["registration"] = &gamesight.APIError{Status: 401}
		_ = r.f.Handle(context.Background(), login("studioa-game1", "steam"))
		if r.seen[0].outcome != OutcomeDropped || !strings.Contains(r.logs.String(), `"level":"ERROR"`) {
			t.Fatalf("observed=%+v logs=%s", r.seen, r.logs.String())
		}
	})
	t.Run("rejected login is dropped and logged without the user ID", func(t *testing.T) {
		r := newRun(t, settings(t, "", true))
		r.f.log = slog.New(slog.NewJSONHandler(r.logs, nil)) // INFO: the error body is DEBUG only
		r.sender.errFor["login"] = &gamesight.APIError{Status: 422, Body: `{"extra":{"identifiers.ip":"required"},"user_id":"u1"}`}
		if err := r.f.Handle(context.Background(), login("studioa-game1", "steam")); err != nil {
			t.Fatalf("a rejected event must not be redelivered, got %v", err)
		}
		if r.seen[1].outcome != OutcomeDropped || !strings.Contains(r.logs.String(), `"level":"ERROR"`) {
			t.Fatalf("observed=%+v logs=%s", r.seen, r.logs.String())
		}
		if strings.Contains(r.logs.String(), "u1") {
			t.Fatalf("logs leak the user ID: %s", r.logs.String())
		}
	})
}

func TestParseSettings(t *testing.T) {
	t.Run("errors", func(t *testing.T) {
		cases := []struct{ name, login, reg, want string }{
			{"empty login", " ", "registration", "GAMESIGHT_LOGIN_EVENT_TYPE is empty"},
			{"same type", "login", "login", "are both"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := ParseSettings(tc.login, tc.reg, "", false)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want %q, got %v", tc.want, err)
				}
			})
		}
	})
	t.Run("platforms are trimmed and lower-cased", func(t *testing.T) {
		s, err := ParseSettings("login", "registration", " PS5 ,,Xbox", false)
		if err != nil {
			t.Fatal(err)
		}
		if len(s.DisabledPlatforms) != 2 || !s.DisabledPlatforms["ps5"] || !s.DisabledPlatforms["xbox"] {
			t.Fatalf("got %v", s.DisabledPlatforms)
		}
	})
}
