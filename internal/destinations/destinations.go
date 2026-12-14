//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

// Package destinations implements the cluster-administrator controlled list of
// URLs the operator may send data and credentials to, in addition to the Red Hat
// defaults. The list lives in a ConfigMap in the openshift-config namespace,
// which users that only hold the namespace edit role cannot write.
package destinations

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// Namespace holds the allowlist ConfigMap. Only cluster administrators can write to it.
	Namespace = "openshift-config"
	// ConfigMapName is the name of the allowlist ConfigMap.
	ConfigMapName = "koku-metrics-operator-allowed-destinations"
	// ConfigMapKey is the data key holding one origin (scheme://host[:port]) per line.
	ConfigMapKey = "allowed_urls"
)

// Allowlist is a set of normalized origins (scheme://host:port).
type Allowlist struct {
	origins map[string]struct{}
}

// Origin returns the normalized origin (scheme://host:port) of rawURL. Only http and
// https URLs without userinfo are accepted. The default port is made explicit so that
// "https://host" and "https://host:443" compare equal. http is accepted because
// existing on-premise installations may use it, but https is recommended.
func Origin(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	defaultPort := "443"
	switch scheme {
	case "https":
	case "http":
		defaultPort = "80"
	default:
		return "", fmt.Errorf("URL must use http or https")
	}
	if u.User != nil {
		return "", fmt.Errorf("URL must not contain userinfo")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("URL must have a host")
	}
	if strings.Contains(host, "*") {
		return "", fmt.Errorf("wildcards are not supported")
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	return scheme + "://" + joinHostPort(host, port), nil
}

func joinHostPort(host, port string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]:" + port
	}
	return host + ":" + port
}

// Parse builds an Allowlist from the ConfigMap value: one origin per line.
// Blank lines and lines starting with # are ignored. Entries must be bare origins
// (no path, query or fragment) and wildcards are not supported. Invalid entries
// are skipped and returned in the second value so the caller can report them.
func Parse(data string) (Allowlist, []string) {
	al := Allowlist{origins: map[string]struct{}{}}
	var invalid []string
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		u, err := url.Parse(line)
		if err != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			invalid = append(invalid, line)
			continue
		}
		origin, err := Origin(line)
		if err != nil {
			invalid = append(invalid, line)
			continue
		}
		al.origins[origin] = struct{}{}
	}
	return al, invalid
}

// Allows reports whether the origin of rawURL is in the list.
func (a Allowlist) Allows(rawURL string) bool {
	origin, err := Origin(rawURL)
	if err != nil {
		return false
	}
	_, ok := a.origins[origin]
	return ok
}

// Len returns the number of origins in the list.
func (a Allowlist) Len() int { return len(a.origins) }

// ConfigMapGetter is satisfied by the typed ConfigMap client of client-go
// (clientset.CoreV1().ConfigMaps(destinations.Namespace)).
type ConfigMapGetter interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.ConfigMap, error)
}

// Load reads the allowlist from the cluster. A missing ConfigMap yields an empty list.
func Load(ctx context.Context, configMaps ConfigMapGetter) (Allowlist, []string, error) {
	cm, err := configMaps.Get(ctx, ConfigMapName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			al, _ := Parse("")
			return al, nil, nil
		}
		al, _ := Parse("")
		return al, nil, fmt.Errorf("unable to read ConfigMap %s/%s: %w", Namespace, ConfigMapName, err)
	}
	al, invalid := Parse(configMapValue(cm))
	return al, invalid, nil
}

func configMapValue(cm *corev1.ConfigMap) string {
	return cm.Data[ConfigMapKey]
}
