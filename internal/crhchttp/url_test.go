//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package crhchttp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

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

func TestCheckRedirect(t *testing.T) {
	mustReq := func(u string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	orig := mustReq("https://console.redhat.com/api/ingress/v1/upload")
	tests := []struct {
		name    string
		target  string
		wantErr bool
	}{
		{name: "same host and scheme", target: "https://console.redhat.com/api/ingress/v1/upload/"},
		{name: "same host different case", target: "https://CONSOLE.redhat.com/x"},
		{name: "unrelated host", target: "https://evil.example/x", wantErr: true},
		{name: "subdomain of the host", target: "https://sub.console.redhat.com/x", wantErr: true},
		{name: "same host different port", target: "https://console.redhat.com:8443/x", wantErr: true},
		{name: "scheme downgrade", target: "http://console.redhat.com/x", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkRedirect(mustReq(tt.target), []*http.Request{orig})
			if (err != nil) != tt.wantErr {
				t.Errorf("checkRedirect(%q) error = %v, wantErr %v", tt.target, err, tt.wantErr)
			}
		})
	}
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = orig
	}
	if err := checkRedirect(mustReq("https://console.redhat.com/x"), via); err == nil {
		t.Error("expected an error after 10 redirects")
	}
}

func TestClientDoesNotFollowRedirectsToAnotherHost(t *testing.T) {
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var otherHits atomic.Int32
			other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				otherHits.Add(1)
			}))
			defer other.Close()
			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/x", code)
			}))
			defer api.Close()

			req, err := http.NewRequest(http.MethodPost, api.URL, strings.NewReader("body"))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer token")
			if _, err := GetClient(false).Do(req); err == nil || !strings.Contains(err.Error(), "refusing to follow redirect") {
				t.Fatalf("expected the redirect to be refused, got %v", err)
			}
			if n := otherHits.Load(); n != 0 {
				t.Fatalf("the redirect target received %d request(s)", n)
			}
		})
	}
}

func TestClientFollowsRedirectsOnTheSameHost(t *testing.T) {
	var hits atomic.Int32
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusFound)
			return
		}
		hits.Add(1)
	}))
	defer api.Close()

	req, err := http.NewRequest(http.MethodGet, api.URL+"/old", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := GetClient(false).Do(req)
	if err != nil {
		t.Fatalf("same-host redirect must be followed: %v", err)
	}
	resp.Body.Close()
	if hits.Load() != 1 {
		t.Fatalf("expected the redirect target to be reached once, got %d", hits.Load())
	}
}
