// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package ags

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeAGS struct {
	tokenCalls, legalCalls, baseCalls atomic.Int32
	legalStatus                       int
	body                              string
	// bases maps a base policy ID to its response body; any other ID is 404.
	bases      map[string]string
	baseStatus int
}

func (f *fakeAGS) server(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/iam/v3/oauth/token":
			f.tokenCalls.Add(1)
			if u, p, ok := r.BasicAuth(); !ok || u != "cid" || p != "secret" {
				t.Errorf("bad client credentials")
			}
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
		case strings.HasPrefix(r.URL.Path, "/agreement/admin/namespaces/game1/agreements/policies/users/"):
			f.legalCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("missing bearer token")
			}
			if f.legalStatus != 0 {
				w.WriteHeader(f.legalStatus)
				return
			}
			_, _ = w.Write([]byte(f.body))
		case strings.HasPrefix(r.URL.Path, "/agreement/admin/namespaces/game1/base-policies/"):
			f.baseCalls.Add(1)
			if f.baseStatus != 0 {
				w.WriteHeader(f.baseStatus)
				return
			}
			body, ok := f.bases[strings.TrimPrefix(r.URL.Path, "/agreement/admin/namespaces/game1/base-policies/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"errorCode":40041,"errorMessage":"policy not found"}`))
				return
			}
			_, _ = w.Write([]byte(body))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
}

func newConsent(t *testing.T, srv *httptest.Server, now *time.Time) *LegalConsent {
	t.Helper()
	return newConsentFor(t, srv, now, "pol-analytics")
}

func newConsentFor(t *testing.T, srv *httptest.Server, now *time.Time, policyID string) *LegalConsent {
	t.Helper()
	c, err := NewLegalConsent(Options{
		BaseURL: srv.URL + "/", ClientID: "cid", ClientSecret: "secret", PolicyID: policyID,
		CacheTTL: time.Minute, Now: func() time.Time { return *now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAllowed(t *testing.T) {
	cases := []struct {
		name, body string
		want       bool
	}{
		{"accepted", `[{"policyId":"pol-analytics","isAccepted":true}]`, true},
		{"declined", `[{"policyId":"pol-analytics","isAccepted":false}]`, false},
		{"other policy only", `[{"policyId":"pol-tos","isAccepted":true}]`, false},
		{"no agreements", `[]`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAGS{body: tc.body}
			srv := f.server(t)
			defer srv.Close()
			now := time.Unix(0, 0)
			got, err := newConsent(t, srv, &now).Allowed(context.Background(), "game1", "u1")
			if err != nil || got != tc.want {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestAllowed_CachesThenExpires(t *testing.T) {
	f := &fakeAGS{body: `[{"policyId":"pol-analytics","isAccepted":true}]`}
	srv := f.server(t)
	defer srv.Close()
	now := time.Unix(0, 0)
	c := newConsent(t, srv, &now)

	for i := 0; i < 3; i++ {
		if ok, err := c.Allowed(context.Background(), "game1", "u1"); !ok || err != nil {
			t.Fatalf("got %v, %v", ok, err)
		}
	}
	if f.legalCalls.Load() != 1 || f.tokenCalls.Load() != 1 {
		t.Fatalf("want 1 legal and 1 token call, got %d and %d", f.legalCalls.Load(), f.tokenCalls.Load())
	}

	// Consent withdrawn: picked up once the cache entry expires.
	f.body = `[{"policyId":"pol-analytics","isAccepted":false}]`
	now = now.Add(2 * time.Minute)
	if ok, _ := c.Allowed(context.Background(), "game1", "u1"); ok {
		t.Fatal("withdrawn consent must be seen after the cache TTL")
	}
}

func TestAllowed_LegalErrorIsUnknown(t *testing.T) {
	f := &fakeAGS{legalStatus: http.StatusServiceUnavailable}
	srv := f.server(t)
	defer srv.Close()
	now := time.Unix(0, 0)
	ok, err := newConsent(t, srv, &now).Allowed(context.Background(), "game1", "u1")
	if ok || err == nil {
		t.Fatalf("want an error and no consent, got %v, %v", ok, err)
	}
}

func TestNewLegalConsent_RequiresSettings(t *testing.T) {
	if _, err := NewLegalConsent(Options{BaseURL: "x", ClientID: "c", ClientSecret: "s"}); err == nil {
		t.Fatal("a missing policy ID must be an error")
	}
	if _, err := NewLegalConsent(Options{PolicyID: "p"}); err == nil {
		t.Fatal("missing credentials must be an error")
	}
}

// The configured ID is a base policy: accepting any country policy under it counts.
func TestAllowed_BasePolicy(t *testing.T) {
	bases := map[string]string{"base-analytics": `{"id":"base-analytics","policies":[{"id":"pol-id"},{"id":"pol-us"}]}`}
	cases := []struct {
		name, body string
		want       bool
	}{
		{"accepted the ID country policy", `[{"policyId":"pol-id","isAccepted":true}]`, true},
		{"accepted the US country policy", `[{"policyId":"pol-us","isAccepted":true}]`, true},
		{"declined", `[{"policyId":"pol-us","isAccepted":false}]`, false},
		{"policy under another base", `[{"policyId":"pol-tos","isAccepted":true}]`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAGS{body: tc.body, bases: bases}
			srv := f.server(t)
			defer srv.Close()
			now := time.Unix(0, 0)
			got, err := newConsentFor(t, srv, &now, "base-analytics").Allowed(context.Background(), "game1", "u1")
			if err != nil || got != tc.want {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// The base policy lookup is cached like consent, and refreshed after the TTL
// so a country policy added later is picked up.
func TestAllowed_BasePolicyCachedThenRefreshed(t *testing.T) {
	f := &fakeAGS{body: `[{"policyId":"pol-sg","isAccepted":true}]`,
		bases: map[string]string{"base-analytics": `{"policies":[{"id":"pol-id"}]}`}}
	srv := f.server(t)
	defer srv.Close()
	now := time.Unix(0, 0)
	c := newConsentFor(t, srv, &now, "base-analytics")

	if ok, _ := c.Allowed(context.Background(), "game1", "u1"); ok {
		t.Fatal("pol-sg is not under the base policy yet")
	}
	if ok, _ := c.Allowed(context.Background(), "game1", "u2"); ok {
		t.Fatal("pol-sg is not under the base policy yet")
	}
	if f.baseCalls.Load() != 1 {
		t.Fatalf("want 1 base policy call, got %d", f.baseCalls.Load())
	}

	f.bases = map[string]string{"base-analytics": `{"policies":[{"id":"pol-id"},{"id":"pol-sg"}]}`}
	now = now.Add(2 * time.Minute)
	if ok, err := c.Allowed(context.Background(), "game1", "u1"); !ok || err != nil {
		t.Fatalf("the new country policy must count after the TTL, got %v, %v", ok, err)
	}
}

func TestAllowed_BasePolicyLookupErrorIsUnknown(t *testing.T) {
	f := &fakeAGS{body: `[{"policyId":"pol-analytics","isAccepted":true}]`, baseStatus: http.StatusForbidden}
	srv := f.server(t)
	defer srv.Close()
	now := time.Unix(0, 0)
	ok, err := newConsent(t, srv, &now).Allowed(context.Background(), "game1", "u1")
	if ok || err == nil || !strings.Contains(err.Error(), "base policy: HTTP 403") {
		t.Fatalf("want an error and no consent, got %v, %v", ok, err)
	}
	if f.legalCalls.Load() != 0 {
		t.Fatal("agreements must not be read when the policy set is unknown")
	}
}
