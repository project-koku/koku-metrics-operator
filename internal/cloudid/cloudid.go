//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

// Package cloudid derives filename-safe tokens from OpenStack cloud identifiers.
package cloudid

import "strings"

// Token returns a filename-safe representation of a cloud_id. Report files embed the token so that
// reports of several clouds can be grouped into separate payloads. Tokens are lowercase and only
// contain [a-z0-9._-]; other characters are replaced with '-'.
func Token(cloudID string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(cloudID) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	token := strings.Trim(b.String(), "-.")
	if token == "" {
		return "cloud"
	}
	return token
}
