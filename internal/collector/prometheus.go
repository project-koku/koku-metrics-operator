//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package collector

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	promapi "github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/config"
	"github.com/prometheus/common/model"
	"k8s.io/apimachinery/pkg/util/wait"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
)

const (
	statusConnection int = iota
	statusConfiguration
)

var MaxRetries int = 5

var (
	pollingCtxTimeout = 15 * time.Second

	certKey  = "service-ca.crt"
	tokenKey = "token"

	serviceaccountPath = "/var/run/secrets/kubernetes.io/serviceaccount"
)

type PrometheusConnection interface {
	QueryRange(ctx context.Context, query string, r promv1.Range, opts ...promv1.Option) (model.Value, promv1.Warnings, error)
	Query(ctx context.Context, query string, ts time.Time, opts ...promv1.Option) (model.Value, promv1.Warnings, error)
}

// prometheusAPI adapts the Prometheus client's query results to the collector's
// existing connection interface. Informational messages do not affect reports.
type prometheusAPI struct{ promv1.API }

func (p prometheusAPI) Query(ctx context.Context, query string, ts time.Time, opts ...promv1.Option) (model.Value, promv1.Warnings, error) {
	value, warnings, _, err := p.API.Query(ctx, query, ts, opts...)
	return value, warnings, err
}

func (p prometheusAPI) QueryRange(ctx context.Context, query string, r promv1.Range, opts ...promv1.Option) (model.Value, promv1.Warnings, error) {
	value, warnings, _, err := p.API.QueryRange(ctx, query, r, opts...)
	return value, warnings, err
}

// PrometheusConfig provides the configuration options to set up a Prometheus connections from a URL.
type PrometheusConfig struct {
	// Address is the URL to reach Prometheus.
	Address string
	// BearerToken is the user auth token
	BearerToken config.Secret
	// CAFile is the ca file
	CAFile string
	// CA is an inline PEM encoded CA bundle. Takes precedence over CAFile when set.
	CA string
	// SkipTLS is only honored for unauthenticated OpenStack telemetry.
	SkipTLS bool
	// OpenStack telemetry must not redirect requests away from the validated service.
	rejectRedirects bool
}

func getBearerToken(tokenFile string) (config.Secret, error) {
	encodedSecret, err := os.ReadFile(tokenFile)
	if err != nil {
		return "", fmt.Errorf("getBearerToken: failed to get token: %v", err)
	}
	return config.Secret(encodedSecret), nil
}

func statusHelper(cr *metricscfgv1beta1.MetricsConfig, status int, err error) {
	switch status {
	case statusConfiguration:
		if err != nil {
			cr.Status.Prometheus.PrometheusConfigured = false
			cr.Status.Prometheus.ConfigError = fmt.Sprintf("%v", err)
		} else {
			cr.Status.Prometheus.PrometheusConfigured = true
			cr.Status.Prometheus.ConfigError = ""
		}
	case statusConnection:
		if err != nil {
			cr.Status.Prometheus.PrometheusConnected = false
			cr.Status.Prometheus.ConnectionError = fmt.Sprintf("%v", err)
		} else {
			cr.Status.Prometheus.PrometheusConnected = true
			cr.Status.Prometheus.ConnectionError = ""
		}
	}
}

type PrometheusConfigurationSetter func(ps *metricscfgv1beta1.PrometheusSpec, c *PrometheusCollector) error

const (
	thanosQuerierSvcHost             = "thanos-querier.openshift-monitoring.svc"
	thanosQuerierSvcClusterLocalHost = "thanos-querier.openshift-monitoring.svc.cluster.local"
)

// IsAllowedPromSvcAddress reports whether address is an https URL for the
// OpenShift cluster-monitoring thanos-querier Service.
func IsAllowedPromSvcAddress(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	// DNS hostnames are case-insensitive; normalize before exact host checks.
	switch strings.ToLower(u.Hostname()) {
	case thanosQuerierSvcHost, thanosQuerierSvcClusterLocalHost:
		return true
	default:
		return false
	}
}

func SetPrometheusConfig(ps *metricscfgv1beta1.PrometheusSpec, c *PrometheusCollector) error {
	// Validate before reading the SA token so a rejected address never loads credentials.
	if !IsAllowedPromSvcAddress(ps.SvcAddress) {
		return fmt.Errorf("service_address must be the OpenShift thanos-querier service (%s or %s); got %q", thanosQuerierSvcHost, thanosQuerierSvcClusterLocalHost, ps.SvcAddress)
	}

	// The connection carries the operator's service account token, so the server
	// certificate is always verified; skip_tls_verification is accepted but not honored.
	if ps.SkipTLSVerification != nil && *ps.SkipTLSVerification {
		log.Info("prometheus_config.skip_tls_verification is ignored: the thanos-querier certificate is always verified")
	}

	pCfg := &PrometheusConfig{
		Address: ps.SvcAddress,
		CAFile:  filepath.Join(c.serviceaccountPath, certKey),
	}

	tokenFile := filepath.Join(c.serviceaccountPath, tokenKey)
	token, err := getBearerToken(tokenFile)
	if err != nil {
		return err
	}
	pCfg.BearerToken = token
	c.PromCfg = pCfg

	return nil
}

type PrometheusConnectionSetter func(c *PrometheusCollector) error

func SetPrometheusConnection(c *PrometheusCollector) error {
	cfg := c.PromCfg
	promconf := config.HTTPClientConfig{
		BearerToken:     cfg.BearerToken,
		FollowRedirects: !cfg.rejectRedirects,
	}
	promconf.TLSConfig.InsecureSkipVerify = cfg.SkipTLS && cfg.BearerToken == ""
	if cfg.CA != "" {
		promconf.TLSConfig.CA = cfg.CA
	} else {
		promconf.TLSConfig.CAFile = cfg.CAFile
	}
	httpClient, err := config.NewClientFromConfig(promconf, "promconf")
	if err != nil {
		return fmt.Errorf("cannot create Prometheus HTTP client: %w", err)
	}
	client, err := promapi.NewClient(promapi.Config{
		Address: cfg.Address,
		Client:  httpClient,
	})
	if err != nil {
		return fmt.Errorf("cannot create prometheus client: %v", err)
	}
	c.PromConn = prometheusAPI{promv1.NewAPI(client)}

	return nil
}

type PrometheusConnectionTester func(c *PrometheusCollector) error

func TestPrometheusConnection(c *PrometheusCollector) error {
	ctx, cancel := context.WithTimeout(context.Background(), pollingCtxTimeout)
	defer cancel()
	return wait.PollUntilContextTimeout(ctx, 1*time.Second, 15*time.Second, true, func(ctx context.Context) (bool, error) {
		_, _, err := c.PromConn.Query(ctx, "up", time.Now())
		if err != nil {
			return false, err
		}
		return true, err
	})
}

type PrometheusCollector struct {
	PromConn       PrometheusConnection
	PromCfg        *PrometheusConfig
	TimeSeries     *promv1.Range
	ContextTimeout time.Duration

	serviceaccountPath string
	lastSpec           *metricscfgv1beta1.PrometheusSpec

	// lastOpenStackSpec caches the last OpenStack Prometheus spec (and CA) used to configure this collector.
	lastOpenStackSpec *metricscfgv1beta1.OpenStackPrometheusSpec
	lastOpenStackCA   string
}

func NewPromCollector(saPath string) *PrometheusCollector {
	if saPath == "" {
		saPath = serviceaccountPath
	}
	return &PrometheusCollector{
		serviceaccountPath: saPath,
	}
}

// GetPromConn returns the prometheus connection
func (c *PrometheusCollector) GetPromConn(
	cr *metricscfgv1beta1.MetricsConfig,
	pcfgs PrometheusConfigurationSetter,
	pcs PrometheusConnectionSetter,
	pct PrometheusConnectionTester,
) error {
	log := log.WithName("GetPromConn")
	var err error

	config := &cr.Spec.PrometheusConfig
	if !reflect.DeepEqual(c.lastSpec, config) || c.PromCfg == nil || !cr.Status.Prometheus.PrometheusConfigured {
		c.PromCfg, c.PromConn = nil, nil
		cr.Status.Prometheus.PrometheusConnected = false
		log.Info("getting prometheus configuration")
		err = pcfgs(config, c)
		statusHelper(cr, statusConfiguration, err)
		if err != nil {
			return fmt.Errorf("cannot get prometheus configuration: %v", err)
		}
		c.lastSpec = config.DeepCopy()
	}

	if c.PromConn == nil || !cr.Status.Prometheus.PrometheusConnected {
		c.PromConn = nil
		log.Info("getting prometheus connection")
		err = pcs(c)
		statusHelper(cr, statusConfiguration, err)
		if err != nil {
			return err
		}
	}

	log.Info("testing the ability to query prometheus")
	err = pct(c)
	statusHelper(cr, statusConnection, err)
	if err != nil {
		return fmt.Errorf("prometheus test query failed: %v", err)
	}
	log.Info("prometheus test query succeeded")

	return nil
}

func (c *PrometheusCollector) getQueryRangeResults(queries *querys, results *mappedResults, retries int) error {
	log := log.WithName("getQueryRangeResults")

	queriesToRetry := querys{}

	for _, query := range *queries {
		ctx, cancel := context.WithTimeout(context.Background(), c.ContextTimeout)
		defer cancel()
		queryResult, warnings, err := c.PromConn.QueryRange(ctx, query.QueryString, *c.TimeSeries)
		if err != nil {
			if retries > 0 {
				log.Info(fmt.Sprintf("query `%s` failed, appending to queries to retry", query.Name))
				queriesToRetry = append(queriesToRetry, query)
				continue
			} else {
				return fmt.Errorf("query: %s: error querying prometheus: %v", query.QueryString, err)
			}
		}
		if len(warnings) > 0 {
			log.Info("query warnings", "Warnings", warnings)
		}
		matrix, ok := queryResult.(model.Matrix)
		if !ok {
			return fmt.Errorf("expected a matrix in response to query, got a %v", queryResult.Type())
		}
		results.iterateMatrix(matrix, query)
	}

	if len(queriesToRetry) > 0 {
		retries--
		sleep := math.Max(math.Pow(2, float64(MaxRetries-retries)), 1)
		waitTime := time.Duration(sleep) * time.Second
		log.Info(fmt.Sprintf("retrying failed queries after %s seconds", waitTime))
		time.Sleep(waitTime)
		return c.getQueryRangeResults(&queriesToRetry, results, retries)
	}
	return nil
}

func (c *PrometheusCollector) getQueryResults(ts time.Time, queries *querys, results *mappedResults, retries int) error {
	log := log.WithName("getQueryResults")

	queriesToRetry := querys{}

	for _, query := range *queries {
		ctx, cancel := context.WithTimeout(context.Background(), c.ContextTimeout)
		defer cancel()

		queryResult, warnings, err := c.PromConn.Query(ctx, query.QueryString, ts)
		if err != nil {
			if retries > 0 {
				log.Info(fmt.Sprintf("query `%s` failed, appending to queries to retry", query.Name))
				queriesToRetry = append(queriesToRetry, query)
				continue
			} else {
				return fmt.Errorf("query: %s: error querying prometheus: %v", query.QueryString, err)
			}
		}
		if len(warnings) > 0 {
			log.Info("query warnings", "Warnings", warnings)
		}
		vector, ok := queryResult.(model.Vector)
		if !ok {
			return fmt.Errorf("expected a vector in response to query, got a %v", queryResult.Type())
		}

		results.iterateVector(vector, query)
	}

	if len(queriesToRetry) > 0 {
		retries--
		sleep := math.Max(math.Pow(2, float64(MaxRetries-retries)), 1)
		waitTime := time.Duration(sleep) * time.Second
		log.Info(fmt.Sprintf("retrying failed queries after %s seconds", waitTime))
		time.Sleep(waitTime)
		return c.getQueryResults(ts, &queriesToRetry, results, retries)
	}

	return nil
}

func (c *PrometheusCollector) getVectorQuerySimple(q query, ts time.Time) (model.Vector, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.ContextTimeout)
	defer cancel()

	queryResult, warnings, err := c.PromConn.Query(ctx, q.QueryString, ts)
	if err != nil {
		return nil, fmt.Errorf("query: %s: error querying prometheus: %v", q.QueryString, err)
	}
	if len(warnings) > 0 {
		log.Info("query warnings", "Warnings", warnings)
	}
	vector, ok := queryResult.(model.Vector)
	if !ok {
		return vector, fmt.Errorf("expected a vector in response to query, got a %v", queryResult.Type())
	}
	return vector, nil
}

// IsAllowedOpenStackPromAddress reports whether address is an https URL for an
// in-cluster Service (*.svc or *.svc.cluster.local).
func IsAllowedOpenStackPromAddress(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local")
}

// OpenStackPrometheusConfigurationSetter configures a collector for the OpenStack telemetry Prometheus.
type OpenStackPrometheusConfigurationSetter func(spec *metricscfgv1beta1.OpenStackPrometheusSpec, caPEM string, c *PrometheusCollector) error

// SetOpenStackPrometheusConfig validates spec and configures c to query the OpenStack telemetry Prometheus.
// No bearer token is ever attached to this connection.
func SetOpenStackPrometheusConfig(spec *metricscfgv1beta1.OpenStackPrometheusSpec, caPEM string, c *PrometheusCollector) error {
	if !IsAllowedOpenStackPromAddress(spec.SvcAddress) {
		return fmt.Errorf("openstack service_address must be an https in-cluster service URL (*.svc or *.svc.cluster.local); got %q", spec.SvcAddress)
	}
	skipTLS := spec.SkipTLSVerification != nil && *spec.SkipTLSVerification
	c.PromCfg = &PrometheusConfig{
		Address:         spec.SvcAddress,
		CA:              caPEM,
		SkipTLS:         skipTLS,
		rejectRedirects: true,
	}
	return nil
}

func openStackStatusHelper(st *metricscfgv1beta1.OpenStackPrometheusStatus, status int, err error) {
	switch status {
	case statusConfiguration:
		st.PrometheusConfigured = err == nil
		st.ConfigError = ""
		if err != nil {
			st.ConfigError = fmt.Sprintf("%v", err)
		}
	case statusConnection:
		st.PrometheusConnected = err == nil
		st.ConnectionError = ""
		if err != nil {
			st.ConnectionError = fmt.Sprintf("%v", err)
		}
	}
}

// GetOpenStackPromConn configures, connects and tests the connection to one OpenStack cloud's telemetry
// Prometheus. Change detection is kept on the collector itself, so each cloud's collector is independent.
func (c *PrometheusCollector) GetOpenStackPromConn(
	spec *metricscfgv1beta1.OpenStackPrometheusSpec,
	st *metricscfgv1beta1.OpenStackPrometheusStatus,
	caPEM string,
	pcfgs OpenStackPrometheusConfigurationSetter,
	pcs PrometheusConnectionSetter,
	pct PrometheusConnectionTester,
) error {
	log := log.WithName("GetOpenStackPromConn")
	if spec == nil {
		return fmt.Errorf("openstack prometheus is not configured")
	}

	updated := c.lastOpenStackSpec == nil || !reflect.DeepEqual(*c.lastOpenStackSpec, *spec) || c.lastOpenStackCA != caPEM
	if updated || c.PromCfg == nil || !st.PrometheusConfigured {
		c.PromCfg, c.PromConn = nil, nil
		st.PrometheusConnected = false
		log.Info("getting openstack prometheus configuration", "cloud_id", spec.CloudID)
		err := pcfgs(spec, caPEM, c)
		openStackStatusHelper(st, statusConfiguration, err)
		if err != nil {
			return fmt.Errorf("cannot get openstack prometheus configuration: %v", err)
		}
		c.lastOpenStackSpec = spec.DeepCopy()
		c.lastOpenStackCA = caPEM
		st.SvcAddress = spec.SvcAddress
		st.CloudID = spec.CloudID
	}

	if c.PromConn == nil || !st.PrometheusConnected {
		c.PromConn = nil
		log.Info("getting openstack prometheus connection", "cloud_id", spec.CloudID)
		err := pcs(c)
		openStackStatusHelper(st, statusConfiguration, err)
		if err != nil {
			return err
		}
	}

	log.Info("testing the ability to query openstack prometheus", "cloud_id", spec.CloudID)
	err := pct(c)
	openStackStatusHelper(st, statusConnection, err)
	if err != nil {
		return fmt.Errorf("openstack prometheus test query failed: %v", err)
	}
	log.Info("openstack prometheus test query succeeded", "cloud_id", spec.CloudID)
	return nil
}
