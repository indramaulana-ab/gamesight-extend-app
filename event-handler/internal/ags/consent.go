// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package ags checks player consent against AGS Legal.
package ags

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Options configures a LegalConsent.
type Options struct {
	// BaseURL is the AGS environment, e.g. https://<studio>.prod.gamingservices.accelbyte.io
	BaseURL      string
	ClientID     string
	ClientSecret string
	// PolicyID is the Legal policy a player must have accepted before their
	// events are sent to Gamesight: a base policy ID, which covers every
	// country policy under it, or one country policy ID.
	PolicyID string
	// CacheTTL bounds how long a consent answer is reused (default 1m). A
	// withdrawn consent stops events at most this long after it is withdrawn.
	CacheTTL   time.Duration
	HTTPClient *http.Client
	// Now is for tests.
	Now func() time.Time
}

// LegalConsent answers "has this player accepted the policy?" with the
// app's own IAM client credentials.
//
// A player's agreement records name the country policy they accepted, not its
// base policy. When PolicyID is a base policy, the country policies under it
// are read from GET /agreement/admin/namespaces/{namespace}/base-policies/{id}
// and refreshed every CacheTTL, so a country policy added later is covered.
// When Legal answers that PolicyID is not a base policy, it is taken as a
// country policy ID.
//
// Agreements are read from
// GET /agreement/admin/namespaces/{namespace}/agreements/policies/users/{userId}.
// The IAM client needs ADMIN:NAMESPACE:{namespace}:LEGAL [READ].
type LegalConsent struct {
	o Options

	mu       sync.Mutex
	token    string
	tokenAt  time.Time
	tokenIn  time.Duration
	cache    map[string]cached
	policies map[string]policySet
}

type cached struct {
	ok bool
	at time.Time
}

// policySet is the country policy IDs PolicyID stands for in one namespace.
type policySet struct {
	ids map[string]bool
	at  time.Time
}

const maxCacheEntries = 10000

// NewLegalConsent returns a LegalConsent.
func NewLegalConsent(o Options) (*LegalConsent, error) {
	if o.BaseURL == "" || o.ClientID == "" || o.ClientSecret == "" {
		return nil, errors.New("AB_BASE_URL, AB_CLIENT_ID and AB_CLIENT_SECRET are required to check consent")
	}
	if o.PolicyID == "" {
		return nil, errors.New("a consent policy ID is required")
	}
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	if o.CacheTTL <= 0 {
		o.CacheTTL = time.Minute
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &LegalConsent{o: o, cache: map[string]cached{}, policies: map[string]policySet{}}, nil
}

// Allowed reports whether the player accepted the policy. An error means the
// answer is unknown; callers must then not send.
func (c *LegalConsent) Allowed(ctx context.Context, namespace, userID string) (bool, error) {
	key := namespace + "/" + userID
	now := c.o.Now()

	c.mu.Lock()
	if e, ok := c.cache[key]; ok && now.Sub(e.at) < c.o.CacheTTL {
		c.mu.Unlock()
		return e.ok, nil
	}
	c.mu.Unlock()

	ok, err := c.fetch(ctx, namespace, userID)
	if err != nil {
		return false, err
	}

	c.mu.Lock()
	if len(c.cache) >= maxCacheEntries {
		for k, e := range c.cache {
			if now.Sub(e.at) >= c.o.CacheTTL {
				delete(c.cache, k)
			}
		}
		if len(c.cache) >= maxCacheEntries {
			c.cache = map[string]cached{}
		}
	}
	c.cache[key] = cached{ok: ok, at: now}
	c.mu.Unlock()
	return ok, nil
}

type acceptedAgreement struct {
	PolicyID   string `json:"policyId"`
	IsAccepted bool   `json:"isAccepted"`
}

type basePolicy struct {
	Policies []struct {
		ID string `json:"id"`
	} `json:"policies"`
}

func (c *LegalConsent) fetch(ctx context.Context, namespace, userID string) (bool, error) {
	token, err := c.accessToken(ctx)
	if err != nil {
		return false, err
	}
	ids, err := c.policyIDs(ctx, token, namespace)
	if err != nil {
		return false, err
	}
	var agreements []acceptedAgreement
	status, err := c.get(ctx, token, fmt.Sprintf("/agreement/admin/namespaces/%s/agreements/policies/users/%s",
		url.PathEscape(namespace), url.PathEscape(userID)), &agreements)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("legal: HTTP %d", status)
	}
	for _, a := range agreements {
		if a.IsAccepted && ids[a.PolicyID] {
			return true, nil
		}
	}
	return false, nil
}

// policyIDs returns the country policy IDs that count as consent in a
// namespace, cached for CacheTTL.
func (c *LegalConsent) policyIDs(ctx context.Context, token, namespace string) (map[string]bool, error) {
	now := c.o.Now()
	c.mu.Lock()
	if p, ok := c.policies[namespace]; ok && now.Sub(p.at) < c.o.CacheTTL {
		c.mu.Unlock()
		return p.ids, nil
	}
	c.mu.Unlock()

	var base basePolicy
	status, err := c.get(ctx, token, fmt.Sprintf("/agreement/admin/namespaces/%s/base-policies/%s",
		url.PathEscape(namespace), url.PathEscape(c.o.PolicyID)), &base)
	if err != nil {
		return nil, err
	}
	// The policy ID itself always counts: it is a country policy ID when Legal
	// does not know it as a base policy (404, or 400 for an ID that is not a
	// UUIDv4).
	ids := map[string]bool{c.o.PolicyID: true}
	switch status {
	case http.StatusOK:
		for _, p := range base.Policies {
			ids[p.ID] = true
		}
	case http.StatusNotFound, http.StatusBadRequest:
	default:
		return nil, fmt.Errorf("legal base policy: HTTP %d", status)
	}

	c.mu.Lock()
	c.policies[namespace] = policySet{ids: ids, at: now}
	c.mu.Unlock()
	return ids, nil
}

// get calls a Legal admin endpoint and decodes a 200 answer into out. It
// returns the HTTP status; a 401 also drops the cached token.
func (c *LegalConsent) get(ctx context.Context, token, path string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.o.BaseURL+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.o.HTTPClient.Do(req)
	if err != nil {
		return 0, scrub("legal", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return 0, fmt.Errorf("legal: decode: %w", err)
	}
	return resp.StatusCode, nil
}

// accessToken returns a cached client-credentials token, refreshing it at 80%
// of its lifetime.
func (c *LegalConsent) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.token != "" && c.o.Now().Sub(c.tokenAt) < c.tokenIn*8/10 {
		t := c.token
		c.mu.Unlock()
		return t, nil
	}
	c.mu.Unlock()

	form := url.Values{"grant_type": {"client_credentials"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.o.BaseURL+"/iam/v3/oauth/token",
		strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(c.o.ClientID, c.o.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.o.HTTPClient.Do(req)
	if err != nil {
		return "", scrub("iam token", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", fmt.Errorf("iam token: HTTP %d", resp.StatusCode)
	}
	var body struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.AccessToken == "" {
		return "", errors.New("iam token: no access_token in response")
	}
	c.mu.Lock()
	c.token, c.tokenAt, c.tokenIn = body.AccessToken, c.o.Now(), time.Duration(body.ExpiresIn)*time.Second
	c.mu.Unlock()
	return body.AccessToken, nil
}

// scrub drops the URL from a transport error: it carries the user ID.
func scrub(op string, err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("%s: %w", op, uerr.Err)
	}
	return fmt.Errorf("%s: %w", op, err)
}
