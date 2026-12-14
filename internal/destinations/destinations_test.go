//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package destinations

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type stubGetter struct {
	cm  *corev1.ConfigMap
	err error
}

func (s stubGetter) Get(_ context.Context, name string, _ metav1.GetOptions) (*corev1.ConfigMap, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.cm == nil || s.cm.Name != name {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, name)
	}
	return s.cm, nil
}

func TestOrigin(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "https://host.example", want: "https://host.example:443"},
		{in: "https://HOST.example:443/path", want: "https://host.example:443"},
		{in: "https://host.example:8443", want: "https://host.example:8443"},
		{in: "http://host.example", want: "http://host.example:80"},
		{in: "https://[::1]:8443", want: "https://[::1]:8443"},
		{in: "ftp://host.example", wantErr: true},
		{in: "host.example", wantErr: true},
		{in: "https://", wantErr: true},
		{in: "https://console.redhat.com@evil.example", wantErr: true},
		{in: "https://user:pw@host.example", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := Origin(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Origin(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("Origin(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestParseAndAllows(t *testing.T) {
	data := `
# on-prem gateway and identity provider
https://gateway.onprem.example
https://keycloak.onprem.example:8443/

https://*.wild.example
https://with-path.example/api
https://evil.example@host.example
not a url
`
	al, invalid := Parse(data)
	wantInvalid := []string{
		"https://*.wild.example",
		"https://with-path.example/api",
		"https://evil.example@host.example",
		"not a url",
	}
	if !reflect.DeepEqual(invalid, wantInvalid) {
		t.Errorf("invalid = %v, want %v", invalid, wantInvalid)
	}
	if al.Len() != 2 {
		t.Fatalf("Len() = %d, want 2", al.Len())
	}

	tests := []struct {
		url  string
		want bool
	}{
		{"https://gateway.onprem.example", true},
		{"https://GATEWAY.onprem.example:443/api/ingress/v1/upload", true},
		{"https://keycloak.onprem.example:8443/auth/realms/x/token", true},
		{"https://keycloak.onprem.example", false},
		{"http://gateway.onprem.example", false},
		{"https://gateway.onprem.example.evil.example", false},
		{"https://evil.example", false},
		{"https://gateway.onprem.example@evil.example", false},
		{"https://wild.example", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := al.Allows(tt.url); got != tt.want {
			t.Errorf("Allows(%q) = %v, want %v", tt.url, got, tt.want)
		}
	}
}

func TestEmptyAllowlistAllowsNothing(t *testing.T) {
	al, _ := Parse("")
	if al.Allows("https://console.redhat.com") {
		t.Error("an empty allowlist must not allow anything; defaults are handled by the caller")
	}
}

func TestLoad(t *testing.T) {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ConfigMapName, Namespace: Namespace},
		Data:       map[string]string{ConfigMapKey: "https://gateway.onprem.example\nbogus"},
	}

	t.Run("present", func(t *testing.T) {
		al, invalid, err := Load(context.Background(), stubGetter{cm: cm})
		if err != nil {
			t.Fatal(err)
		}
		if !al.Allows("https://gateway.onprem.example") {
			t.Error("expected the listed origin to be allowed")
		}
		if len(invalid) != 1 || invalid[0] != "bogus" {
			t.Errorf("invalid = %v", invalid)
		}
	})

	t.Run("missing ConfigMap is an empty list", func(t *testing.T) {
		al, _, err := Load(context.Background(), stubGetter{})
		if err != nil {
			t.Fatal(err)
		}
		if al.Len() != 0 {
			t.Errorf("Len() = %d, want 0", al.Len())
		}
	})

	t.Run("read errors fail closed", func(t *testing.T) {
		al, _, err := Load(context.Background(), stubGetter{err: errors.New("forbidden")})
		if err == nil || !strings.Contains(err.Error(), ConfigMapName) {
			t.Fatalf("expected an error naming the ConfigMap, got %v", err)
		}
		if al.Len() != 0 {
			t.Errorf("Len() = %d, want 0", al.Len())
		}
	})
}
