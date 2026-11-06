// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

// Package config loads the namespace-to-Gamesight mapping shared by both apps.
//
// Both the GDPR app and the event pipe read the same GAMESIGHT_NAMESPACES value.
// Keeping one source means a game cannot be sent to Gamesight by the event pipe
// while being missing from the GDPR app, which would leave its data undeletable.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

// EnvNamespaces is the environment variable holding the namespace mapping as JSON.
const EnvNamespaces = "GAMESIGHT_NAMESPACES"

// Game is the Gamesight configuration for one AGS game namespace.
//
// API keys are never written into the mapping itself. The mapping names the
// environment variables (Extend secrets) that hold them.
type Game struct {
	// GameID is the Gamesight game ID.
	GameID int `json:"gameId"`
	// GDPRKeyEnv names the env var holding a Gamesight API key with the GDPR scope.
	GDPRKeyEnv string `json:"gdprKeyEnv"`
	// IngestKeyEnv names the env var holding the In-Game Integration (ingest) API key.
	// Only the event pipe needs it.
	IngestKeyEnv string `json:"ingestKeyEnv,omitempty"`

	// Resolved at load time; never serialised.
	GDPRKey   string `json:"-"`
	IngestKey string `json:"-"`
}

// Namespaces maps an AGS game namespace to its Gamesight configuration.
type Namespaces map[string]Game

// Lookup returns the configuration for a namespace. ok is false when the namespace
// does not use Gamesight, which callers must treat as "nothing to do".
func (n Namespaces) Lookup(namespace string) (Game, bool) {
	g, ok := n[namespace]
	return g, ok
}

// Names returns the configured namespaces, sorted, for logging.
func (n Namespaces) Names() []string {
	out := make([]string, 0, len(n))
	for k := range n {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Requirement says which keys a caller needs resolved.
type Requirement int

const (
	// NeedGDPRKey is required by the GDPR app.
	NeedGDPRKey Requirement = 1 << iota
	// NeedIngestKey is required by the event pipe.
	NeedIngestKey
)

// LoadNamespaces reads GAMESIGHT_NAMESPACES and resolves the keys the caller needs.
func LoadNamespaces(need Requirement) (Namespaces, error) {
	return ParseNamespaces(os.Getenv(EnvNamespaces), os.LookupEnv, need)
}

// ParseNamespaces parses and validates a mapping. lookup resolves key env vars
// (os.LookupEnv in production, a map in tests).
func ParseNamespaces(raw string, lookup func(string) (string, bool), need Requirement) (Namespaces, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%s is empty: set it to a JSON object mapping each game namespace to its Gamesight game", EnvNamespaces)
	}

	var ns Namespaces
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ns); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", EnvNamespaces, err)
	}
	if len(ns) == 0 {
		return nil, fmt.Errorf("%s has no namespaces", EnvNamespaces)
	}

	var errs []error
	for name, g := range ns {
		if strings.TrimSpace(name) == "" {
			errs = append(errs, errors.New("a namespace key is empty"))
			continue
		}
		if g.GameID <= 0 {
			errs = append(errs, fmt.Errorf("namespace %q: gameId must be a positive Gamesight game ID", name))
		}
		if need&NeedGDPRKey != 0 {
			key, err := resolve(lookup, name, "gdprKeyEnv", g.GDPRKeyEnv)
			if err != nil {
				errs = append(errs, err)
			}
			g.GDPRKey = key
		}
		if need&NeedIngestKey != 0 {
			key, err := resolve(lookup, name, "ingestKeyEnv", g.IngestKeyEnv)
			if err != nil {
				errs = append(errs, err)
			}
			g.IngestKey = key
		}
		ns[name] = g
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return ns, nil
}

func resolve(lookup func(string) (string, bool), namespace, field, envName string) (string, error) {
	if envName == "" {
		return "", fmt.Errorf("namespace %q: %s is required", namespace, field)
	}
	v, ok := lookup(envName)
	if !ok || strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("namespace %q: env var %s (from %s) is not set", namespace, envName, field)
	}
	return strings.TrimSpace(v), nil
}

// Env returns an environment variable or a default.
func Env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}
