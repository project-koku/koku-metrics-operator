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

var _ = Describe("OpenStack prometheus collectors", func() {
	const (
		ospAddress    = "https://metric-storage-prometheus.openstack.svc:9090"
		ospCloudID    = "rhoso-cloud"
		ospCASecret   = "osp-prom-ca"
		ospCAContents = "-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n"
	)

	var (
		ctx         = context.Background()
		r           *MetricsConfigReconciler
		cr          *metricscfgv1beta1.MetricsConfig
		savedSetter collector.PrometheusConnectionSetter
		savedTester collector.PrometheusConnectionTester
		savedCfgSet collector.OpenStackPrometheusConfigurationSetter
		receivedCA  map[string]string
	)

	BeforeEach(func() {
		savedSetter, savedTester, savedCfgSet = promConnSetter, promConnTester, ospPromCfgSetter
		receivedCA = map[string]string{}
		ospPromCfgSetter = func(spec *metricscfgv1beta1.OpenStackPrometheusSpec, ca string, c *collector.PrometheusCollector) error {
			receivedCA[spec.CloudID] = ca
			return collector.SetOpenStackPrometheusConfig(spec, ca, c)
		}
		promConnSetter = func(c *collector.PrometheusCollector) error {
			c.PromConn = &mockPrometheusConnection{}
			return nil
		}
		promConnTester = func(c *collector.PrometheusCollector) error { return nil }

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

	statusFor := func(cr *metricscfgv1beta1.MetricsConfig, cloudID string) *metricscfgv1beta1.OpenStackPrometheusStatus {
		for i := range cr.Status.OpenStackPrometheusConfigs {
			if cr.Status.OpenStackPrometheusConfigs[i].CloudID == cloudID {
				return &cr.Status.OpenStackPrometheusConfigs[i]
			}
		}
		return nil
	}

	It("does nothing when no OpenStack cloud is configured", func() {
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		Expect(r.ospCollectors).To(BeNil())
		Expect(r.ospClouds).To(BeNil())
		Expect(cr.Status.OpenStackPrometheusConfigs).To(BeNil())
	})

	It("configures one collector per cloud", func() {
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{
			{CloudID: "cloud-a", SvcAddress: ospAddress, CASecretRef: &metricscfgv1beta1.OpenStackCASecretRef{Name: ospCASecret}},
			{CloudID: "cloud-b", SvcAddress: ospAddress},
		}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		Expect(r.ospCollectors).To(HaveKey("cloud-a"))
		Expect(r.ospCollectors).To(HaveKey("cloud-b"))
		Expect(r.ospClouds).To(HaveLen(2))
		Expect(receivedCA["cloud-a"]).To(Equal(ospCAContents))
		Expect(receivedCA["cloud-b"]).To(BeEmpty())
		Expect(statusFor(cr, "cloud-a").PrometheusConnected).To(BeTrue())
		Expect(statusFor(cr, "cloud-b").PrometheusConnected).To(BeTrue())
	})

	It("isolates per-cloud connection failures", func() {
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{
			{CloudID: "cloud-a", SvcAddress: ospAddress},
			{CloudID: "cloud-b", SvcAddress: ospAddress},
		}
		// Fail only the second cloud by failing its connection test: the test function does not know the
		// cloud, so use a collector-aware setter that fails the second collector it configures.
		configured := 0
		ospPromCfgSetter = func(spec *metricscfgv1beta1.OpenStackPrometheusSpec, ca string, c *collector.PrometheusCollector) error {
			configured++
			if configured == 2 {
				return errors.New("bad configuration")
			}
			return collector.SetOpenStackPrometheusConfig(spec, ca, c)
		}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		Expect(statusFor(cr, "cloud-a").PrometheusConfigured).To(BeTrue())
		Expect(statusFor(cr, "cloud-a").PrometheusConnected).To(BeTrue())
		Expect(statusFor(cr, "cloud-b").PrometheusConfigured).To(BeFalse())
		Expect(statusFor(cr, "cloud-b").ConfigError).To(ContainSubstring("bad configuration"))
		// only the healthy cloud is collected
		Expect(r.ospClouds).To(HaveLen(1))
		Expect(r.ospClouds[0].CloudID).To(Equal("cloud-a"))
	})

	It("reports a configuration error when the CA secret key is missing", func() {
		cr.Status.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusStatus{{
			CloudID: ospCloudID, PrometheusConfigured: true, PrometheusConnected: true, ConnectionError: "old error",
		}}
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{{
			CloudID:     ospCloudID,
			SvcAddress:  ospAddress,
			CASecretRef: &metricscfgv1beta1.OpenStackCASecretRef{Name: ospCASecret, Namespace: namespace, Key: "tls-ca-bundle.pem"},
		}}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		st := statusFor(cr, ospCloudID)
		Expect(st).NotTo(BeNil())
		Expect(st.PrometheusConfigured).To(BeFalse())
		Expect(st.PrometheusConnected).To(BeFalse())
		Expect(st.ConnectionError).To(BeEmpty())
		Expect(st.ConfigError).To(ContainSubstring("tls-ca-bundle.pem"))
		Expect(r.ospClouds).To(BeEmpty())
	})

	It("reads the CA secret with the uncached reader when the cache cannot see the namespace", func() {
		r.Client = cachedOnlyClient{Client: k8sClient}
		r.apiReader = k8sClient
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{{
			CloudID:     ospCloudID,
			SvcAddress:  ospAddress,
			CASecretRef: &metricscfgv1beta1.OpenStackCASecretRef{Name: ospCASecret, Namespace: namespace},
		}}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		Expect(receivedCA[ospCloudID]).To(Equal(ospCAContents))
	})

	It("reports a configuration error when the CA secret does not exist", func() {
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{{
			CloudID:     ospCloudID,
			SvcAddress:  ospAddress,
			CASecretRef: &metricscfgv1beta1.OpenStackCASecretRef{Name: "does-not-exist"},
		}}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		Expect(statusFor(cr, ospCloudID).PrometheusConfigured).To(BeFalse())
	})

	It("rejects addresses outside the cluster", func() {
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{
			{CloudID: ospCloudID, SvcAddress: "https://prometheus.example.com"},
		}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		Expect(statusFor(cr, ospCloudID).PrometheusConfigured).To(BeFalse())
	})

	It("reports a connection error when the test query fails", func() {
		promConnTester = func(c *collector.PrometheusCollector) error { return errors.New("connection refused") }
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{
			{CloudID: ospCloudID, SvcAddress: ospAddress},
		}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		st := statusFor(cr, ospCloudID)
		Expect(st.PrometheusConfigured).To(BeTrue())
		Expect(st.PrometheusConnected).To(BeFalse())
		Expect(st.ConnectionError).To(ContainSubstring("connection refused"))
		Expect(r.ospClouds).To(BeEmpty())
	})

	It("rejects duplicate IDs but keeps distinct IDs with similar spellings", func() {
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{
			{CloudID: "cloud-a", SvcAddress: ospAddress},
			{CloudID: "cloud-a", SvcAddress: ospAddress},
		}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).ToNot(Succeed())

		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{
			{CloudID: "Cloud A", SvcAddress: ospAddress},
			{CloudID: "cloud-a", SvcAddress: ospAddress},
		}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		Expect(r.ospClouds).To(HaveLen(2))
		Expect(r.ospClouds[0].FileToken).NotTo(Equal(r.ospClouds[1].FileToken))
	})

	It("isolates a cloud with the OpenShift cluster ID", func() {
		cr.Status.ClusterID = "ocp"
		cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{
			{CloudID: "ocp", SvcAddress: ospAddress}, {CloudID: "other", SvcAddress: ospAddress},
		}
		Expect(getOpenStackPromCollectors(ctx, r, cr)).To(Succeed())
		Expect(statusFor(cr, "ocp").ConfigError).NotTo(BeEmpty())
		Expect(r.ospClouds).To(HaveLen(1))
		Expect(r.ospClouds[0].CloudID).To(Equal("other"))
	})
})

var _ = Describe("OpenStack source check and upload gating", func() {
	var (
		cr        *metricscfgv1beta1.MetricsConfig
		handler   *sources.SourceHandler
		saved     func(*sources.SourceHandler, crhchttp.HTTPClient, sources.SourceRequest) (bool, metav1.Time, error)
		calls     []sources.SourceRequest
		defineRes map[string]bool
		defineErr map[string]error
		statusFor func(*metricscfgv1beta1.MetricsConfig, string) *metricscfgv1beta1.OpenStackPrometheusStatus
	)

	BeforeEach(func() {
		saved = ospSourceGetOrCreate
		ospSourceSpecs = nil
		calls = nil
		defineRes = map[string]bool{}
		defineErr = map[string]error{}
		ospSourceGetOrCreate = func(_ *sources.SourceHandler, _ crhchttp.HTTPClient, req sources.SourceRequest) (bool, metav1.Time, error) {
			calls = append(calls, req)
			defined, ok := defineRes[req.Ref]
			if !ok {
				defined = true
			}
			return defined, metav1.Now(), defineErr[req.Ref]
		}
		cycle := int64(1440)
		handler = &sources.SourceHandler{Auth: &crhchttp.AuthConfig{}, Spec: metricscfgv1beta1.CloudDotRedHatSourceStatus{CheckCycle: &cycle}}
		cr = &metricscfgv1beta1.MetricsConfig{}
		cr.Status.ClusterID = "ocp-cluster"
		statusFor = func(cr *metricscfgv1beta1.MetricsConfig, cloudID string) *metricscfgv1beta1.OpenStackPrometheusStatus {
			for i := range cr.Status.OpenStackPrometheusConfigs {
				if cr.Status.OpenStackPrometheusConfigs[i].CloudID == cloudID {
					return &cr.Status.OpenStackPrometheusConfigs[i]
				}
			}
			return nil
		}
	})

	// seedStatuses mirrors what getOpenStackPromCollectors does before the source check runs.
	seedStatuses := func(specs ...metricscfgv1beta1.OpenStackPrometheusSpec) {
		cr.Spec.OpenStackPrometheusConfigs = specs
		cr.Status.OpenStackPrometheusConfigs = nil
		for _, spec := range specs {
			cr.Status.OpenStackPrometheusConfigs = append(cr.Status.OpenStackPrometheusConfigs,
				metricscfgv1beta1.OpenStackPrometheusStatus{CloudID: spec.CloudID})
		}
	}

	AfterEach(func() {
		ospSourceGetOrCreate = saved
		ospSourceSpecs = nil
	})

	It("rechecks source ownership after a destination or identity change", func() {
		r := &MetricsConfigReconciler{}
		seedStatuses(metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "active"})
		handler.APIURL = "https://first.example.org"
		handler.Auth.Authentication = metricscfgv1beta1.Token
		r.checkSources(handler, cr)
		r.checkSources(handler, cr)
		Expect(calls).To(HaveLen(1))
		cr.Status.Source.SourceDefined = new(true)
		handler.APIURL = "https://second.example.org"
		defineRes["active"] = false
		r.checkSources(handler, cr)
		Expect(calls).To(HaveLen(2))
		Expect(cr.Status.Source.SourceDefined).To(BeNil())
		Expect(openStackSourceExists(cr, "active")).To(BeFalse())
		handler.Auth.BearerTokenString = "rotated"
		r.checkSources(handler, cr)
		Expect(calls).To(HaveLen(3))
		handler.Spec.SourcesAPIPath = "/new/path"
		r.checkSources(handler, cr)
		Expect(calls).To(HaveLen(4))
		handler.Auth.Authentication = metricscfgv1beta1.ServiceAccount
		r.checkSources(handler, cr)
		handler.Auth.BearerTokenString = "refreshed"
		r.checkSources(handler, cr)
		Expect(calls).To(HaveLen(5))
		handler.Auth.ServiceAccountData.ClientID = "other-client"
		r.checkSources(handler, cr)
		Expect(calls).To(HaveLen(6))
	})

	It("rechecks persisted source confirmations after a failed status update", func() {
		r := &MetricsConfigReconciler{Client: k8sClient}
		cr.Name, cr.Namespace = "missing-source-config", namespace
		seedStatuses(metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "active"})
		handler.APIURL = "https://first.example.org"
		r.checkSources(handler, cr)
		cr.Status.Source.SourceDefined = new(true)
		Expect(openStackSourceExists(cr, "active")).To(BeTrue())
		persisted := cr.DeepCopy()

		handler.APIURL = "https://second.example.org"
		defineRes["active"] = false
		r.checkSources(handler, cr)
		Expect(openStackSourceExists(cr, "active")).To(BeFalse())
		// The object does not exist in envtest, so the status write fails.
		Expect(r.updateStatusAndLogError(context.Background(), cr)).To(HaveOccurred())

		r.checkSources(handler, persisted)
		Expect(calls).To(HaveLen(3))
		Expect(persisted.Status.Source.SourceDefined).To(BeNil())
		Expect(openStackSourceExists(persisted, "active")).To(BeFalse())
	})

	It("skips the check when no cloud is configured", func() {
		checkOpenStackSource(handler, cr)
		Expect(calls).To(BeEmpty())
	})

	It("checks each cloud and records the results independently", func() {
		seedStatuses(
			metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "cloud-a", SourceName: "cloud-a-name", CreateSource: &trueValue},
			metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "cloud-b", SourceName: "cloud-b-name", CreateSource: &trueValue},
		)
		checkOpenStackSource(handler, cr)
		Expect(calls).To(HaveLen(2))
		Expect(calls).To(ContainElement(sources.OpenStackSourceRequest("cloud-a-name", "cloud-a", true)))
		Expect(calls).To(ContainElement(sources.OpenStackSourceRequest("cloud-b-name", "cloud-b", true)))
		Expect(openStackSourceExists(cr, "cloud-a")).To(BeTrue())
		Expect(openStackSourceExists(cr, "cloud-b")).To(BeTrue())
		Expect(statusFor(cr, "cloud-a").LastSourceCheckTime.IsZero()).To(BeFalse())

		// within the check cycle and unchanged specs: no new checks
		checkOpenStackSource(handler, cr)
		Expect(calls).To(HaveLen(2))

		// a spec change for one cloud triggers only that cloud's check
		cr.Spec.OpenStackPrometheusConfigs[1].SourceName = "renamed"
		checkOpenStackSource(handler, cr)
		Expect(calls).To(HaveLen(3))
		Expect(calls[2]).To(Equal(sources.OpenStackSourceRequest("renamed", "cloud-b", true)))
	})

	It("records a source error for one cloud without affecting the others", func() {
		defineRes["cloud-a"] = false
		defineErr["cloud-a"] = errors.New("No OpenStack source registered")
		seedStatuses(
			metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "cloud-a", SourceName: "cloud-a-name", CreateSource: &trueValue},
			metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "cloud-b", SourceName: "cloud-b-name", CreateSource: &trueValue},
		)
		checkOpenStackSource(handler, cr)
		Expect(openStackSourceExists(cr, "cloud-a")).To(BeFalse())
		Expect(statusFor(cr, "cloud-a").SourceError).To(ContainSubstring("No OpenStack source registered"))
		Expect(openStackSourceExists(cr, "cloud-b")).To(BeTrue())
		Expect(statusFor(cr, "cloud-b").SourceError).To(BeEmpty())
	})

	It("holds removed or ambiguous owners even when OpenShift is registered", func() {
		cr.Status.Source.SourceDefined = new(true)
		seedStatuses(metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "active"})
		checkOpenStackSource(handler, cr)
		for _, id := range []string{"removed", ""} {
			Expect(payloadSourceExists(cr, packaging.FileInfoManifest{ClusterID: id})).To(BeFalse())
		}
		Expect(payloadSourceExists(cr, packaging.FileInfoManifest{ClusterID: "ocp-cluster", Files: []string{"uuid-cm-openstack-old-instance-usage-202611.csv"}})).To(BeFalse())
		Expect(payloadSourceExists(cr, packaging.FileInfoManifest{ClusterID: "ocp-cluster"})).To(BeTrue())
		cr.Status.Source.SourceDefined = new(false)
		Expect(payloadSourceExists(cr, packaging.FileInfoManifest{ClusterID: "active"})).To(BeTrue())
		Expect(payloadSourceExists(cr, packaging.FileInfoManifest{ClusterID: "ocp-cluster"})).To(BeFalse())
	})

	It("identifies the cloud owning an OpenStack payload", func() {
		seedStatuses(
			metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "cloud-a"},
			metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "cloud-b"},
		)
		cloudID, ok := openStackPayloadCloud(cr, packaging.FileInfoManifest{ClusterID: "cloud-b"})
		Expect(ok).To(BeTrue())
		Expect(cloudID).To(Equal("cloud-b"))
		_, ok = openStackPayloadCloud(cr, packaging.FileInfoManifest{ClusterID: "ocp-cluster"})
		Expect(ok).To(BeFalse())
		_, ok = openStackPayloadCloud(cr, packaging.FileInfoManifest{ClusterID: "unknown"})
		Expect(ok).To(BeFalse())
	})
})
