//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package crhchttp

import "testing"

func TestValidateFinalURL(t *testing.T) {
	const base = "https://console.redhat.com"
	tests := []struct {
		name    string
		base    string
		path    string
		wantErr bool
	}{
		{name: "default ingress path", base: base, path: "/api/ingress/v1/upload"},
		{name: "default sources path", base: base, path: "/api/sources/v1.0/"},
		{name: "base with trailing slash", base: base + "/", path: "/api/ingress/v1/upload"},
		{name: "on-prem host with port", base: "https://onprem.example.com:8443", path: "/api/ingress/v1/upload"},
		{name: "base with path prefix", base: "https://gw.example.com/cost", path: "/api/ingress/v1/upload"},
		{name: "userinfo injection", base: base, path: "@evil.example/api/ingress/v1/upload", wantErr: true},
		{name: "userinfo injection with port", base: base, path: "@127.0.0.1:8443/x", wantErr: true},
		{name: "userinfo injection with credentials", base: base, path: ":x@evil.example/x", wantErr: true},
		{name: "dot host injection", base: base, path: ".evil.example/x", wantErr: true},
		{name: "port injection", base: base, path: ":8443/x", wantErr: true},
		{name: "double slash stays a path on the same host", base: base, path: "//evil.example/x"},
		{name: "backslash", base: base, path: `\@evil.example/x`, wantErr: true},
		{name: "backslash host", base: base, path: `\\evil.example/x`, wantErr: true},
		{name: "absolute URL", base: base, path: "://evil.example/x", wantErr: true},
		{name: "empty base", base: "", path: "/x", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateFinalURL(tt.base, tt.base+tt.path)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateFinalURL(%q, %q) error = %v, wantErr %v", tt.base, tt.base+tt.path, err, tt.wantErr)
			}
		})
	}
}
