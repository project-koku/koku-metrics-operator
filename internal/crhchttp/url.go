//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package crhchttp

import (
	"fmt"
	"net/url"
	"strings"
)

// ValidateFinalURL ensures that finalURL, built by appending user-supplied path
// segments to baseURL, still targets the exact scheme and host of baseURL and
// carries no userinfo. Checking only the base string is not enough: a path such
// as "@evil.example/x" turns "https://console.redhat.com" into a userinfo prefix
// and moves the real host.
func ValidateFinalURL(baseURL, finalURL string) error {
	base, err := url.Parse(baseURL)
	if err != nil || base.Host == "" {
		return fmt.Errorf("invalid api_url")
	}
	final, err := url.Parse(finalURL)
	if err != nil {
		return fmt.Errorf("invalid request URL: %w", err)
	}
	if final.User != nil {
		return fmt.Errorf("request URL must not contain userinfo")
	}
	if !strings.EqualFold(final.Scheme, base.Scheme) || !strings.EqualFold(final.Host, base.Host) {
		return fmt.Errorf("request URL must target the host of api_url (%s://%s)", base.Scheme, base.Host)
	}
	return nil
}
