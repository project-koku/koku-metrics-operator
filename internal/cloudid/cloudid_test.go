// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package cloudid

import (
	"regexp"
	"testing"
)

func TestToken(t *testing.T) {
	if got := Token("sno-a"); got != "81591fb31a8fb9563ae3fc9de29ea4c7" {
		t.Fatalf("unexpected report token: %s", got)
	}
	safe := regexp.MustCompile(`^[a-f0-9]{32}$`)
	seen := map[string]bool{}
	for _, id := range []string{"Cloud A", "cloud-a", "cloud/a", "cloud-instance-usage-east", "..", "", "東京"} {
		token := Token(id)
		if !safe.MatchString(token) || token != Token(id) || seen[token] {
			t.Fatalf("unsafe, unstable or duplicate token for %q: %q", id, token)
		}
		seen[token] = true
	}
}
