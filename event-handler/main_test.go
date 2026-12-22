// Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
// This program is made available under the terms of the MIT License.

package main

import "testing"

func TestOptionalType(t *testing.T) {
	const name = "GAMESIGHT_TEST_EVENT_TYPE"
	if got := optionalType(name, "purchase"); got != "purchase" {
		t.Fatalf("unset: got %q", got)
	}
	cases := map[string]string{"": "", "none": "", " NONE ": "", "iap_purchase": "iap_purchase"}
	for value, want := range cases {
		t.Setenv(name, value)
		if got := optionalType(name, "purchase"); got != want {
			t.Fatalf("%q: got %q, want %q", value, got, want)
		}
	}
}
