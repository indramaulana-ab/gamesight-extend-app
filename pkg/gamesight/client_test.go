// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package gamesight

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestClient(srv *httptest.Server) *Client {
	return New(Options{ReportingURL: srv.URL, IngestURL: srv.URL, BaseBackoff: time.Millisecond})
}

func TestRemoveUser_SendsGDPRRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/reporting/users/remove" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Query().Get("user_id") != "u-1" || r.URL.Query().Get("game_id") != "42" {
			t.Errorf("unexpected query %s", r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "gdpr-key" || r.Header.Get("X-Api-Version") != reportingAPIVersion {
			t.Errorf("unexpected headers %v", r.Header)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := newTestClient(srv).RemoveUser(context.Background(), "gdpr-key", 42, "u-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRemoveUser_NotFoundIsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	if err := newTestClient(srv).RemoveUser(context.Background(), "k", 1, "gone"); err != nil {
		t.Fatalf("a user Gamesight does not know must count as deleted, got %v", err)
	}
}

func TestExport_NotFoundIsNoData(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"user not found"}`))
	}))
	defer srv.Close()
	c := newTestClient(srv)

	for name, get := range map[string]func() ([]byte, error){
		"events":      func() ([]byte, error) { return c.UserEvents(context.Background(), "k", 1, "unknown") },
		"touchpoints": func() ([]byte, error) { return c.UserTouchpoints(context.Background(), "k", 1, "unknown") },
	} {
		calls = 0
		body, err := get()
		if err != nil || body != nil {
			t.Fatalf("%s: a user Gamesight does not know must have no data, got body %q, err %v", name, body, err)
		}
		if calls != 1 {
			t.Fatalf("%s: a 404 must not be retried, got %d calls", name, calls)
		}
	}
}

func TestRetry_RetryableThenSuccess(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"events":[]}`))
	}))
	defer srv.Close()

	out, err := newTestClient(srv).UserEvents(context.Background(), "k", 1, "u")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(out) != `{"events":[]}` || calls.Load() != 3 {
		t.Fatalf("got %q after %d calls", out, calls.Load())
	}
}

func TestRetry_GivesUpAndStaysRetryable(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	err := newTestClient(srv).RemoveUser(context.Background(), "k", 1, "u")
	if err == nil || !IsRetryable(err) {
		t.Fatalf("want a retryable error, got %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("want 3 attempts, got %d", calls.Load())
	}
}

func TestPermanentErrorNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"InvalidApiKeyException"}` + strings.Repeat("x", 1000)))
	}))
	defer srv.Close()

	err := newTestClient(srv).RemoveUser(context.Background(), "bad", 1, "u")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || IsRetryable(err) {
		t.Fatalf("want a permanent 403, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("a permanent error must not be retried, got %d calls", calls.Load())
	}
	if len(apiErr.Body) > maxErrorBody {
		t.Fatalf("error body not truncated: %d bytes", len(apiErr.Body))
	}
}

func TestTransportErrorHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close() // connection refused

	err := newTestClient(srv).RemoveUser(context.Background(), "k", 1, "secret-user-id")
	if err == nil || !IsRetryable(err) {
		t.Fatalf("want a retryable transport error, got %v", err)
	}
	if strings.Contains(err.Error(), "secret-user-id") {
		t.Fatalf("error leaks the user ID: %v", err)
	}
}

func TestCancelledContextStopsRetries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	c := New(Options{ReportingURL: srv.URL, BaseBackoff: time.Hour})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.RemoveUser(ctx, "k", 1, "u"); err == nil {
		t.Fatal("expected an error")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("retry ignored the context deadline")
	}
}

func TestSendEvent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/events" || r.Header.Get("X-Api-Version") != ingestAPIVersion {
			t.Errorf("unexpected request %s %s %v", r.Method, r.URL.Path, r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		var got map[string]any
		_ = json.Unmarshal(b, &got)
		if got["type"] != "game_launch" || got["user_id"] != "u-1" || got["transaction_id"] != "evt-1" {
			t.Errorf("unexpected body %s", b)
		}
		if _, ok := got["revenue_amount"]; ok {
			t.Errorf("zero revenue must be omitted: %s", b)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	err := newTestClient(srv).SendEvent(context.Background(), "ingest", Event{
		Type: "game_launch", UserID: "u-1", TransactionID: "evt-1", Identifiers: Identifiers{IP: "203.0.113.1"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// Gamesight answers 422 "Invalid IP address" to "ip": "", so an unknown IP
// must leave the field out rather than send it empty.
func TestSendEvent_OmitsUnknownIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var got struct {
			Identifiers map[string]any `json:"identifiers"`
		}
		_ = json.Unmarshal(b, &got)
		if _, ok := got.Identifiers["ip"]; ok {
			t.Errorf("empty ip must be omitted: %s", b)
		}
		if got.Identifiers["country"] != "ID" {
			t.Errorf("country missing: %s", b)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	err := newTestClient(srv).SendEvent(context.Background(), "ingest", Event{
		Type: "login", UserID: "u-1", Identifiers: Identifiers{Platform: "twitch", Country: "ID"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
