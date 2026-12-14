//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package controller

import (
	"strings"
	"testing"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/destinations"
)

func TestPinLegacyDestinations(t *testing.T) {
	const (
		onPremAPI   = "https://gateway.onprem.example"
		onPremToken = "https://keycloak.onprem.example/token"
	)
	tests := []struct {
		name        string
		statusAPI   string
		statusToken string
		existing    *metricscfgv1beta1.LegacyDestinationsStatus
		want        metricscfgv1beta1.LegacyDestinationsStatus
	}{
		{
			name: "new CR with no status pins nothing",
			want: metricscfgv1beta1.LegacyDestinationsStatus{},
		},
		{
			name:        "existing CR on the Red Hat defaults pins nothing",
			statusAPI:   metricscfgv1beta1.DefaultAPIURL,
			statusToken: metricscfgv1beta1.DefaultTokenURL,
			want:        metricscfgv1beta1.LegacyDestinationsStatus{},
		},
		{
			name:        "existing on-premise CR is grandfathered",
			statusAPI:   onPremAPI,
			statusToken: onPremToken,
			want:        metricscfgv1beta1.LegacyDestinationsStatus{APIURL: onPremAPI, TokenURL: onPremToken},
		},
		{
			name:        "already pinned CR is not re-pinned when the status changes",
			statusAPI:   "https://evil.example",
			statusToken: "https://evil.example/token",
			existing:    &metricscfgv1beta1.LegacyDestinationsStatus{APIURL: onPremAPI},
			want:        metricscfgv1beta1.LegacyDestinationsStatus{APIURL: onPremAPI},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := &metricscfgv1beta1.MetricsConfig{}
			cr.Status.APIURL = tt.statusAPI
			cr.Status.Authentication.TokenURL = tt.statusToken
			cr.Status.LegacyDestinations = tt.existing
			pinLegacyDestinations(cr)
			if cr.Status.LegacyDestinations == nil {
				t.Fatal("LegacyDestinations must always be set after pinning")
			}
			if *cr.Status.LegacyDestinations != tt.want {
				t.Errorf("got %+v, want %+v", *cr.Status.LegacyDestinations, tt.want)
			}
		})
	}
}

func TestCheckDestination(t *testing.T) {
	listed, _ := destinations.Parse("https://gateway.onprem.example:8443")
	empty, _ := destinations.Parse("")

	tests := []struct {
		name       string
		url        string
		legacy     string
		allowlist  destinations.Allowlist
		wantErr    string
		wantNotice bool
	}{
		{name: "listed by the administrator", url: "https://gateway.onprem.example:8443", allowlist: listed},
		{name: "listed host but a different port", url: "https://gateway.onprem.example", allowlist: listed, wantErr: "not an approved destination"},
		{name: "not listed", url: "https://evil.example", allowlist: listed, wantErr: "not an approved destination"},
		{name: "empty list", url: "https://evil.example", allowlist: empty, wantErr: "not an approved destination"},
		{name: "legacy destination warns", url: "https://old.onprem.example", legacy: "https://old.onprem.example", allowlist: empty, wantNotice: true},
		{name: "legacy match ignores the default port and case", url: "https://OLD.onprem.example:443", legacy: "https://old.onprem.example", allowlist: empty, wantNotice: true},
		{name: "changing away from the legacy destination is refused", url: "https://evil.example", legacy: "https://old.onprem.example", allowlist: empty, wantErr: "not an approved destination"},
		{name: "listing a legacy destination removes the warning", url: "https://old.onprem.example", legacy: "https://old.onprem.example", allowlist: mustParse("https://old.onprem.example")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			notice, err := checkDestination("api_url", tt.url, tt.legacy, tt.allowlist)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				if !strings.Contains(err.Error(), destinations.ConfigMapName) {
					t.Errorf("error should name the allowlist ConfigMap: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if (notice != "") != tt.wantNotice {
				t.Errorf("notice = %q, wantNotice %v", notice, tt.wantNotice)
			}
		})
	}
}

func mustParse(data string) destinations.Allowlist {
	al, _ := destinations.Parse(data)
	return al
}
