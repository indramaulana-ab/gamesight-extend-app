// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package config

import (
	"strings"
	"testing"
)

func lookupFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestParseNamespaces_ResolvesKeys(t *testing.T) {
	raw := `{"studioa-game1":{"gameId":101,"gdprKeyEnv":"GS_GDPR_G1","ingestKeyEnv":"GS_INGEST_G1"}}`
	ns, err := ParseNamespaces(raw, lookupFrom(map[string]string{
		"GS_GDPR_G1":   " gdpr-key ",
		"GS_INGEST_G1": "ingest-key",
	}), NeedGDPRKey|NeedIngestKey)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	g, ok := ns.Lookup("studioa-game1")
	if !ok {
		t.Fatal("namespace not found")
	}
	if g.GameID != 101 || g.GDPRKey != "gdpr-key" || g.IngestKey != "ingest-key" {
		t.Fatalf("unexpected game: %+v", g)
	}
	if _, ok := ns.Lookup("studioa-game2"); ok {
		t.Fatal("unmapped namespace must not be found")
	}
}

func TestParseNamespaces_OnlyRequiredKeysChecked(t *testing.T) {
	// The GDPR app does not need the ingest key, so a missing one is not an error.
	raw := `{"ns1":{"gameId":1,"gdprKeyEnv":"K"}}`
	if _, err := ParseNamespaces(raw, lookupFrom(map[string]string{"K": "v"}), NeedGDPRKey); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := ParseNamespaces(raw, lookupFrom(map[string]string{"K": "v"}), NeedIngestKey); err == nil {
		t.Fatal("expected an error for the missing ingest key")
	}
}

func TestParseNamespaces_Errors(t *testing.T) {
	cases := []struct {
		name, raw, want string
		env             map[string]string
	}{
		{"empty", "  ", "is empty", nil},
		{"not json", "{", "not valid JSON", nil},
		{"no namespaces", "{}", "has no namespaces", nil},
		{"unknown field", `{"ns":{"gameId":1,"gdprKeyEnv":"K","apiKey":"leak"}}`, "unknown field", map[string]string{"K": "v"}},
		{"bad game id", `{"ns":{"gameId":0,"gdprKeyEnv":"K"}}`, "gameId must be", map[string]string{"K": "v"}},
		{"missing key env name", `{"ns":{"gameId":1}}`, "gdprKeyEnv is required", nil},
		{"key env unset", `{"ns":{"gameId":1,"gdprKeyEnv":"K"}}`, "env var K", nil},
		{"key env blank", `{"ns":{"gameId":1,"gdprKeyEnv":"K"}}`, "env var K", map[string]string{"K": "  "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseNamespaces(tc.raw, lookupFrom(tc.env), NeedGDPRKey)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestNames_Sorted(t *testing.T) {
	ns := Namespaces{"b": {}, "a": {}, "c": {}}
	if got := strings.Join(ns.Names(), ","); got != "a,b,c" {
		t.Fatalf("got %s", got)
	}
}
