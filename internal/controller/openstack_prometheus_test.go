//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package controller

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/collector"
	"github.com/project-koku/koku-metrics-operator/internal/crhchttp"
	"github.com/project-koku/koku-metrics-operator/internal/packaging"
	"github.com/project-koku/koku-metrics-operator/internal/sources"
)

// cachedOnlyClient fails reads like a namespace-scoped cache does for foreign namespaces.
type cachedOnlyClient struct{ client.Client }

func (cachedOnlyClient) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errors.New("unknown namespace for the cache")
}

var _ = Describe("OpenStack prometheus collector", func() {
	const (
		ospAddress    = "https://metric-storage-prometheus.openstack.svc:9090"
		ospCloudID    = "rhoso-cloud"
		ospCASecret   = "osp-prom-ca"
		ospCAContents = "-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n"
	)

	var (
		ctx          = context.Background()
		r            *MetricsConfigReconciler
		cr           *metricscfgv1beta1.MetricsConfig
		savedSetter  collector.PrometheusConnectionSetter
		savedTester  collector.PrometheusConnectionTester
		savedCfgSet  collector.OpenStackPrometheusConfigurationSetter
		receivedCA   string
		testerResult error
	)

	BeforeEach(func() {
		savedSetter, savedTester, savedCfgSet = promConnSetter, promConnTester, ospPromCfgSetter
		receivedCA, testerResult = "", nil
		ospPromCfgSetter = func(spec *metricscfgv1beta1.OpenStackPrometheusSpec, ca string, c *collector.PrometheusCollector) error {
			receivedCA = ca
			return collector.SetOpenStackPrometheusConfig(spec, ca, c)
		}
		promConnSetter = func(c *collector.PrometheusCollector) error {
			c.PromConn = &mockPrometheusConnection{}
			return nil
		}
		promConnTester = func(c *collector.PrometheusCollector) error { return testerResult }

		r = &MetricsConfigReconciler{
			Client:        k8sClient,
			Namespace:     namespace,
			promCollector: &collector.PrometheusCollector{ContextTimeout: 90 * time.Second},
		}
		cr = &metricscfgv1beta1.MetricsConfig{}

		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: ospCASecret, Namespace: namespace},
			Data:       map[string][]byte{"ca.crt": []byte(ospCAContents)},
		}
		createObject(ctx, secret)
	})

	AfterEach(func() {
		promConnSetter, promConnTester, ospPromCfgSetter = savedSetter, savedTester, savedCfgSet
		deleteObject(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: ospCASecret, Namespace: namespace}})
	})

	It("does nothing when openstack_prometheus_config is not set", func() {
		cr.Status.OpenStackPrometheus = &metricscfgv1beta1.OpenStackPrometheusStatus{PrometheusConnected: true}
		Expect(getOpenStackPromCollector(ctx, r, cr)).To(Succeed())
		Expect(r.ospCollector).To(BeNil())
		Expect(cr.Status.OpenStackPrometheus).To(BeNil())
	})

	It("connects using the CA from the referenced secret (operator namespace by default)", func() {
		cr.Spec.OpenStackPrometheusConfig = &metricscfgv1beta1.OpenStackPrometheusSpec{
			CloudID:     ospCloudID,
			SvcAddress:  ospAddress,
			CASecretRef: &metricscfgv1beta1.OpenStackCASecretRef{Name: ospCASecret},
		}
		Expect(getOpenStackPromCollector(ctx, r, cr)).To(Succeed())
		Expect(r.ospCollector).ToNot(BeNil())
		Expect(r.ospCollector.ContextTimeout).To(Equal(90 * time.Second))
		Expect(receivedCA).To(Equal(ospCAContents))
		Expect(cr.Status.OpenStackPrometheus).ToNot(BeNil())
		Expect(cr.Status.OpenStackPrometheus.PrometheusConfigured).To(BeTrue())
		Expect(cr.Status.OpenStackPrometheus.PrometheusConnected).To(BeTrue())
		Expect(cr.Status.OpenStackPrometheus.SvcAddress).To(Equal(ospAddress))
		Expect(cr.Status.OpenStackPrometheus.CloudID).To(Equal(ospCloudID))
	})

	It("reports a configuration error when the CA secret key is missing", func() {
		cr.Spec.OpenStackPrometheusConfig = &metricscfgv1beta1.OpenStackPrometheusSpec{
			CloudID:     ospCloudID,
			SvcAddress:  ospAddress,
			CASecretRef: &metricscfgv1beta1.OpenStackCASecretRef{Name: ospCASecret, Namespace: namespace, Key: "tls-ca-bundle.pem"},
		}
		Expect(getOpenStackPromCollector(ctx, r, cr)).ToNot(Succeed())
		Expect(cr.Status.OpenStackPrometheus.PrometheusConfigured).To(BeFalse())
		Expect(cr.Status.OpenStackPrometheus.ConfigError).To(ContainSubstring("tls-ca-bundle.pem"))
	})

	It("reads the CA secret with the uncached reader when the cache cannot see the namespace", func() {
		r.Client = cachedOnlyClient{Client: k8sClient}
		r.apiReader = k8sClient
		cr.Spec.OpenStackPrometheusConfig = &metricscfgv1beta1.OpenStackPrometheusSpec{
			CloudID:     ospCloudID,
			SvcAddress:  ospAddress,
			CASecretRef: &metricscfgv1beta1.OpenStackCASecretRef{Name: ospCASecret, Namespace: namespace},
		}
		Expect(getOpenStackPromCollector(ctx, r, cr)).To(Succeed())
		Expect(receivedCA).To(Equal(ospCAContents))
	})

	It("reports a configuration error when the CA secret does not exist", func() {
		cr.Spec.OpenStackPrometheusConfig = &metricscfgv1beta1.OpenStackPrometheusSpec{
			CloudID:     ospCloudID,
			SvcAddress:  ospAddress,
			CASecretRef: &metricscfgv1beta1.OpenStackCASecretRef{Name: "does-not-exist"},
		}
		Expect(getOpenStackPromCollector(ctx, r, cr)).ToNot(Succeed())
		Expect(cr.Status.OpenStackPrometheus.PrometheusConfigured).To(BeFalse())
	})

	It("rejects addresses outside the cluster", func() {
		cr.Spec.OpenStackPrometheusConfig = &metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: ospCloudID, SvcAddress: "https://prometheus.example.com"}
		Expect(getOpenStackPromCollector(ctx, r, cr)).ToNot(Succeed())
		Expect(cr.Status.OpenStackPrometheus.PrometheusConfigured).To(BeFalse())
	})

	It("reports a connection error when the test query fails", func() {
		testerResult = errors.New("connection refused")
		cr.Spec.OpenStackPrometheusConfig = &metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: ospCloudID, SvcAddress: ospAddress}
		Expect(getOpenStackPromCollector(ctx, r, cr)).ToNot(Succeed())
		Expect(cr.Status.OpenStackPrometheus.PrometheusConfigured).To(BeTrue())
		Expect(cr.Status.OpenStackPrometheus.PrometheusConnected).To(BeFalse())
		Expect(cr.Status.OpenStackPrometheus.ConnectionError).To(ContainSubstring("connection refused"))
	})
})

var _ = Describe("OpenStack source check and upload gating", func() {
	var (
		cr        *metricscfgv1beta1.MetricsConfig
		handler   *sources.SourceHandler
		saved     func(*sources.SourceHandler, crhchttp.HTTPClient, sources.SourceRequest) (bool, metav1.Time, error)
		calls     []sources.SourceRequest
		defineRes bool
		defineErr error
	)

	BeforeEach(func() {
		saved = ospSourceGetOrCreate
		ospSourceSpec = nil
		calls, defineRes, defineErr = nil, true, nil
		ospSourceGetOrCreate = func(_ *sources.SourceHandler, _ crhchttp.HTTPClient, req sources.SourceRequest) (bool, metav1.Time, error) {
			calls = append(calls, req)
			return defineRes, metav1.Now(), defineErr
		}
		cycle := int64(1440)
		handler = &sources.SourceHandler{Auth: &crhchttp.AuthConfig{}, Spec: metricscfgv1beta1.CloudDotRedHatSourceStatus{CheckCycle: &cycle}}
		cr = &metricscfgv1beta1.MetricsConfig{}
		cr.Status.ClusterID = "ocp-cluster"
		cr.Spec.OpenStackPrometheusConfig = &metricscfgv1beta1.OpenStackPrometheusSpec{
			CloudID:      "rhoso-cloud",
			SourceName:   "my-cloud",
			CreateSource: &trueValue,
		}
	})

	AfterEach(func() {
		ospSourceGetOrCreate = saved
		ospSourceSpec = nil
	})

	It("skips the check when openstack is not configured", func() {
		cr.Spec.OpenStackPrometheusConfig = nil
		checkOpenStackSource(handler, cr)
		Expect(calls).To(BeEmpty())
		Expect(openStackSourceExists(cr)).To(BeFalse())
	})

	It("checks the openstack source with the configured values and records the result", func() {
		checkOpenStackSource(handler, cr)
		Expect(calls).To(HaveLen(1))
		Expect(calls[0]).To(Equal(sources.OpenStackSourceRequest("my-cloud", "rhoso-cloud", true)))
		Expect(openStackSourceExists(cr)).To(BeTrue())
		Expect(cr.Status.OpenStackPrometheus.LastSourceCheckTime.IsZero()).To(BeFalse())

		// within the check cycle and unchanged spec: no new check
		checkOpenStackSource(handler, cr)
		Expect(calls).To(HaveLen(1))

		// spec change triggers a new check
		cr.Spec.OpenStackPrometheusConfig.SourceName = "renamed"
		checkOpenStackSource(handler, cr)
		Expect(calls).To(HaveLen(2))
	})

	It("records source errors", func() {
		defineRes, defineErr = false, errors.New("No OpenStack source registered")
		checkOpenStackSource(handler, cr)
		Expect(openStackSourceExists(cr)).To(BeFalse())
		Expect(cr.Status.OpenStackPrometheus.SourceError).To(ContainSubstring("No OpenStack source registered"))
	})

	It("identifies openstack payloads by cloud_id", func() {
		Expect(isOpenStackPayload(cr, packaging.FileInfoManifest{ClusterID: "rhoso-cloud"})).To(BeTrue())
		Expect(isOpenStackPayload(cr, packaging.FileInfoManifest{ClusterID: "ocp-cluster"})).To(BeFalse())

		cr.Spec.OpenStackPrometheusConfig = nil
		Expect(isOpenStackPayload(cr, packaging.FileInfoManifest{ClusterID: "rhoso-cloud"})).To(BeFalse())
	})
})
