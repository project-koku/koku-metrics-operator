//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

// Package cloudid derives filename-safe tokens from OpenStack cloud identifiers.
package cloudid

import (
	"crypto/sha256"
	"encoding/hex"
)

// Token keeps report ownership stable across configuration changes. Hash the
// exact ID so case, punctuation and Unicode differences survive on any filesystem.
func Token(cloudID string) string {
	digest := sha256.Sum256([]byte(cloudID))
	// Koku limits report_name to 128 characters, including the staging UUID,
	// report type, month, optional split part and upload index.
	return hex.EncodeToString(digest[:16])
}
