// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package gamesight is a small client for the Gamesight APIs both apps use:
// the Measurement API (POST /events) and the GDPR APIs
// (/reporting/users/events, /reporting/users/touchpoints, /reporting/users/remove,
// /games/{game_id}/do_not_track).
//
// Reference: https://docs.gamesight.io/reference/gdpr-apis and
// https://docs.gamesight.io/reference/measurement-api-events
package gamesight

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	// DefaultReportingURL serves the GDPR data access and removal endpoints.
	DefaultReportingURL = "https://api.marketing.gamesight.io"
	// DefaultIngestURL serves /events and do_not_track.
	DefaultIngestURL = "https://api.ingest.marketing.gamesight.io"

	reportingAPIVersion = "2.0.0"
	ingestAPIVersion    = "1.1.0"

	// maxErrorBody caps how much of an error response is kept. Gamesight error
	// bodies can echo request fields, so they are never logged in full.
	maxErrorBody = 256
)

// Options configures a Client. Zero values take the defaults.
type Options struct {
	// ReportingURL and IngestURL override the hosts, for Gamesight Dedicated
	// environments (see Gamesight "Data Plane Management") and for tests.
	ReportingURL string
	IngestURL    string
	HTTPClient   *http.Client
	// MaxAttempts is the number of tries for a retryable failure (default 3).
	MaxAttempts int
	// BaseBackoff is the first retry delay; it doubles each attempt (default 250ms).
	BaseBackoff time.Duration
}

// Client calls Gamesight. It is safe for concurrent use.
type Client struct {
	reportingURL string
	ingestURL    string
	http         *http.Client
	maxAttempts  int
	baseBackoff  time.Duration
}

// New returns a Client.
func New(o Options) *Client {
	c := &Client{
		reportingURL: o.ReportingURL,
		ingestURL:    o.IngestURL,
		http:         o.HTTPClient,
		maxAttempts:  o.MaxAttempts,
		baseBackoff:  o.BaseBackoff,
	}
	if c.reportingURL == "" {
		c.reportingURL = DefaultReportingURL
	}
	if c.ingestURL == "" {
		c.ingestURL = DefaultIngestURL
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 20 * time.Second}
	}
	if c.maxAttempts <= 0 {
		c.maxAttempts = 3
	}
	if c.baseBackoff <= 0 {
		c.baseBackoff = 250 * time.Millisecond
	}
	return c
}

// APIError is a non-success response from Gamesight.
type APIError struct {
	Op     string
	Status int
	// Body is the start of the response body, truncated to maxErrorBody bytes.
	Body string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gamesight %s: HTTP %d: %s", e.Op, e.Status, e.Body)
}

// Retryable reports whether trying again later may succeed: rate limiting and
// server-side errors. Any other 4xx (bad key, validation) will not fix itself.
func (e *APIError) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= 500
}

// IsRetryable reports whether err is worth retrying: a retryable API error or a
// transport failure (timeout, connection reset). A cancelled context is not.
func IsRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Retryable()
	}
	return true
}

// RemoveUser asks Gamesight to delete all data for a user in a game.
// Gamesight queues the removal and answers 204; the purge finishes later.
// A 404 is treated as success, so repeating a deletion is safe.
func (c *Client) RemoveUser(ctx context.Context, gdprKey string, gameID int, userID string) error {
	u := c.reportingURL + "/reporting/users/remove?" + userQuery(gameID, userID)
	_, err := c.do(ctx, "remove user", http.MethodDelete, u, gdprKey, reportingAPIVersion, nil,
		http.StatusNoContent, http.StatusOK, http.StatusAccepted, http.StatusNotFound)
	return err
}

// UserEvents returns the raw JSON of the events Gamesight recorded for a user.
func (c *Client) UserEvents(ctx context.Context, gdprKey string, gameID int, userID string) ([]byte, error) {
	u := c.reportingURL + "/reporting/users/events?" + userQuery(gameID, userID)
	return c.do(ctx, "user events", http.MethodGet, u, gdprKey, reportingAPIVersion, nil, http.StatusOK)
}

// UserTouchpoints returns the raw JSON of the ad clicks and impressions
// Gamesight recorded for a user.
func (c *Client) UserTouchpoints(ctx context.Context, gdprKey string, gameID int, userID string) ([]byte, error) {
	u := c.reportingURL + "/reporting/users/touchpoints?" + userQuery(gameID, userID)
	return c.do(ctx, "user touchpoints", http.MethodGet, u, gdprKey, reportingAPIVersion, nil, http.StatusOK)
}

// DoNotTrack adds users to the game's Do Not Track list (a full opt-out).
// Gamesight documents no API to remove a user from the list.
func (c *Client) DoNotTrack(ctx context.Context, gdprKey string, gameID int, userIDs []string) error {
	body, err := json.Marshal(map[string]any{"user_ids": userIDs})
	if err != nil {
		return err
	}
	u := fmt.Sprintf("%s/games/%d/do_not_track", c.ingestURL, gameID)
	_, err = c.do(ctx, "do not track", http.MethodPut, u, gdprKey, ingestAPIVersion, body, http.StatusOK)
	return err
}

// Event is a Measurement API event. Only the fields this template sends are modelled.
type Event struct {
	Type        string      `json:"type"`
	UserID      string      `json:"user_id"`
	Identifiers Identifiers `json:"identifiers"`
	Timestamp   string      `json:"timestamp,omitempty"`
	// TransactionID makes the event idempotent: Gamesight processes only one
	// event per transaction_id, so a redelivered AGS event is not counted twice.
	TransactionID   string  `json:"transaction_id,omitempty"`
	RevenueCurrency string  `json:"revenue_currency,omitempty"`
	RevenueAmount   float64 `json:"revenue_amount,omitempty"`
}

// Identifiers describes the player's device. Gamesight marks ip as required.
type Identifiers struct {
	IP       string `json:"ip"`
	OS       string `json:"os,omitempty"`
	Platform string `json:"platform,omitempty"`
	Country  string `json:"country,omitempty"`
	Language string `json:"language,omitempty"`
}

// SendEvent posts one event to the Measurement API.
func (c *Client) SendEvent(ctx context.Context, ingestKey string, ev Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, "send event", http.MethodPost, c.ingestURL+"/events", ingestKey, ingestAPIVersion, body,
		http.StatusCreated, http.StatusOK)
	return err
}

func userQuery(gameID int, userID string) string {
	q := url.Values{}
	q.Set("user_id", userID)
	q.Set("game_id", strconv.Itoa(gameID))
	return q.Encode()
}

// do sends a request, retrying retryable failures with exponential backoff.
func (c *Client) do(ctx context.Context, op, method, u, key, apiVersion string, body []byte, okStatus ...int) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < c.maxAttempts; attempt++ {
		if attempt > 0 {
			delay := c.baseBackoff << (attempt - 1)
			select {
			case <-ctx.Done():
				return nil, errors.Join(ctx.Err(), lastErr)
			case <-time.After(delay):
			}
		}
		out, err := c.once(ctx, op, method, u, key, apiVersion, body, okStatus)
		if err == nil {
			return out, nil
		}
		lastErr = err
		if !IsRetryable(err) || ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

func (c *Client) once(ctx context.Context, op, method, u, key, apiVersion string, body []byte, okStatus []int) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", key)
	req.Header.Set("X-Api-Version", apiVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// Strip the URL from transport errors: it carries the user ID.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			return nil, fmt.Errorf("gamesight %s: %w", op, uerr.Err)
		}
		return nil, fmt.Errorf("gamesight %s: %w", op, err)
	}
	defer resp.Body.Close()

	for _, s := range okStatus {
		if resp.StatusCode == s {
			if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNoContent {
				_, _ = io.Copy(io.Discard, resp.Body)
				return nil, nil
			}
			return io.ReadAll(resp.Body)
		}
	}
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return nil, &APIError{Op: op, Status: resp.StatusCode, Body: string(snippet)}
}
