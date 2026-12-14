//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package controller

import (
	"context"
	"fmt"
	"strings"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/destinations"
)

func isDefaultTokenURL(tokenURL string) bool {
	return strings.TrimRight(tokenURL, "/") == strings.TrimRight(metricscfgv1beta1.DefaultTokenURL, "/")
}

// isDefaultAPIURL compares origins, so that an explicit default port still matches a Red Hat default.
func isDefaultAPIURL(apiURL string) bool {
	if isAllowedApiUrl(apiURL) {
		return true
	}
	return sameOrigin(apiURL, metricscfgv1beta1.DefaultAPIURL) || sameOrigin(apiURL, metricscfgv1beta1.OldDefaultAPIURL)
}

func sameOrigin(a, b string) bool {
	oa, err := destinations.Origin(a)
	if err != nil {
		return false
	}
	ob, err := destinations.Origin(b)
	return err == nil && oa == ob
}

// pinLegacyDestinations records, once per CR, the custom api_url and token_url that were
// already in use before the destination allowlist existed. It must run before ReflectSpec,
// while the status still holds the values the previous reconcile accepted. A CR whose status
// has no api_url was never reconciled by an older operator, so nothing is grandfathered.
func pinLegacyDestinations(cr *metricscfgv1beta1.MetricsConfig) {
	if cr.Status.LegacyDestinations != nil {
		return
	}
	legacy := &metricscfgv1beta1.LegacyDestinationsStatus{}
	if cr.Status.APIURL != "" {
		if !isAllowedApiUrl(cr.Status.APIURL) {
			legacy.APIURL = cr.Status.APIURL
		}
		// the token_url is only in use, and therefore only grandfathered, with service-account auth
		if tokenURL := cr.Status.Authentication.TokenURL; cr.Status.Authentication.AuthType == metricscfgv1beta1.ServiceAccount && tokenURL != "" && !isDefaultTokenURL(tokenURL) {
			legacy.TokenURL = tokenURL
		}
	}
	cr.Status.LegacyDestinations = legacy
}

func allowlistHint() string {
	return fmt.Sprintf(
		"a cluster administrator must add its origin to the %s key of ConfigMap %s/%s",
		destinations.ConfigMapKey, destinations.Namespace, destinations.ConfigMapName,
	)
}

// checkDestination decides whether a custom destination may receive data or credentials.
// It is accepted when a cluster administrator listed it, or when it was already in use before
// the allowlist was introduced (in which case a notice is returned).
func checkDestination(field, rawURL, legacyURL string, allowlist destinations.Allowlist) (notice string, err error) {
	if allowlist.Allows(rawURL) {
		return "", nil
	}
	if legacyURL != "" && sameOrigin(rawURL, legacyURL) {
		return fmt.Sprintf(
			"the custom %s %s is accepted only because it was configured before the destination allowlist was introduced; %s. Custom destinations that are not listed will be refused in a future release.",
			field, formatURLForDisplay(rawURL), allowlistHint(),
		), nil
	}
	return "", fmt.Errorf("%s %s is not an approved destination; %s", field, formatURLForDisplay(rawURL), allowlistHint())
}

// checkDestinations validates every URL the operator would send data or credentials to when
// the CR is not using the default Red Hat endpoints. It returns an optional notice for
// grandfathered destinations.
func (r *MetricsConfigReconciler) checkDestinations(ctx context.Context, cr *metricscfgv1beta1.MetricsConfig) (string, error) {
	log := log.WithName("checkDestinations")

	apiCustom := !isDefaultAPIURL(cr.Status.APIURL)
	tokenCustom := cr.Status.Authentication.AuthType == metricscfgv1beta1.ServiceAccount &&
		!isDefaultTokenURL(cr.Status.Authentication.TokenURL)
	if !apiCustom && !tokenCustom {
		return "", nil
	}

	allowlist, invalid, err := destinations.Load(ctx, r.Clientset.CoreV1().ConfigMaps(destinations.Namespace))
	if err != nil {
		log.Error(err, "failed to load the destination allowlist; only the Red Hat defaults and legacy destinations are accepted")
	}
	if len(invalid) > 0 {
		log.Info("ignoring invalid entries in the destination allowlist", "entries", invalid)
	}

	var legacy metricscfgv1beta1.LegacyDestinationsStatus
	if cr.Status.LegacyDestinations != nil {
		legacy = *cr.Status.LegacyDestinations
	}

	var notices []string
	if apiCustom {
		notice, err := checkDestination("api_url", cr.Status.APIURL, legacy.APIURL, allowlist)
		if err != nil {
			return "", err
		}
		if notice != "" {
			notices = append(notices, notice)
		}
	}
	if tokenCustom {
		notice, err := checkDestination("token_url", cr.Status.Authentication.TokenURL, legacy.TokenURL, allowlist)
		if err != nil {
			return "", err
		}
		if notice != "" {
			notices = append(notices, notice)
		}
	}
	return strings.Join(notices, " "), nil
}
