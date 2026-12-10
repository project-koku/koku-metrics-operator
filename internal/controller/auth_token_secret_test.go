//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package controller

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/crhchttp"
)

var _ = Describe("Token authentication against a custom api_url", func() {
	const (
		tokenSecretName = "koku-admin-token"
		customAPIURL    = "https://on-prem-koku.example.com:8000"
	)

	var (
		ctx     = context.Background()
		r       *MetricsConfigReconciler
		cr      *metricscfgv1beta1.MetricsConfig
		authCfg *crhchttp.AuthConfig
	)

	BeforeEach(func() {
		r = &MetricsConfigReconciler{Client: k8sClient, Namespace: namespace}
		cr = &metricscfgv1beta1.MetricsConfig{}
		cr.Status.APIURL = customAPIURL
		cr.Status.Authentication.AuthType = metricscfgv1beta1.Token
		authCfg = &crhchttp.AuthConfig{}
	})

	AfterEach(func() {
		deleteObject(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: tokenSecretName, Namespace: namespace}})
	})

	It("rejects insecure or invalid custom destinations before reading the token", func() {
		cr.Status.Authentication.AuthenticationSecretName = tokenSecretName
		for _, endpoint := range []string{"http://example.org", "https:///path", "https://user@example.org", "https://:443"} {
			cr.Status.APIURL = endpoint
			authCfg.BearerTokenString = "previous"
			Expect(r.setAuthentication(ctx, authCfg, cr, types.NamespacedName{Namespace: namespace})).To(MatchError(ContainSubstring("HTTPS")))
			Expect(authCfg.BearerTokenString).To(BeEmpty())
			Expect(*cr.Status.Authentication.AuthenticationCredentialsFound).To(BeFalse())
		}
	})

	It("uses the bearer token from the authentication secret", func() {
		createObject(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: tokenSecretName, Namespace: namespace},
			Data:       map[string][]byte{authSecretTokenKey: []byte("shared-secret")},
		})
		cr.Status.Authentication.AuthenticationSecretName = tokenSecretName

		Expect(r.setAuthentication(ctx, authCfg, cr, types.NamespacedName{Namespace: namespace})).To(Succeed())
		Expect(authCfg.BearerTokenString).To(Equal("shared-secret"))
		Expect(*cr.Status.Authentication.AuthenticationCredentialsFound).To(BeTrue())
		Expect(cr.Status.Authentication.AuthErrorMessage).To(BeEmpty())
	})

	It("never falls back to the cluster pull-secret token for a custom api_url", func() {
		Expect(r.setAuthentication(ctx, authCfg, cr, types.NamespacedName{Namespace: namespace})).ToNot(Succeed())
		Expect(authCfg.BearerTokenString).To(BeEmpty())
		Expect(*cr.Status.Authentication.AuthenticationCredentialsFound).To(BeFalse())
		Expect(cr.Status.Authentication.AuthErrorMessage).To(ContainSubstring("only permitted against approved Red Hat"))
	})

	It("reports a missing token key in the authentication secret", func() {
		createObject(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: tokenSecretName, Namespace: namespace},
			Data:       map[string][]byte{"wrong-key": []byte("value")},
		})
		cr.Status.Authentication.AuthenticationSecretName = tokenSecretName

		Expect(r.setAuthentication(ctx, authCfg, cr, types.NamespacedName{Namespace: namespace})).ToNot(Succeed())
		Expect(authCfg.BearerTokenString).To(BeEmpty())
		Expect(cr.Status.Authentication.AuthErrorMessage).To(ContainSubstring("expected token data"))
	})
})
