//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package collector

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/csv"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/common/model"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/cloudid"
	"github.com/project-koku/koku-metrics-operator/internal/dirconfig"
)

const (
	ospInstanceA = "11111111-1111-1111-1111-111111111111"
	ospInstanceB = "22222222-2222-2222-2222-222222222222"
)

// ospStream builds a one-hour, one-minute-step stream with a constant value.
func ospStream(metric model.Metric, value float64) *model.SampleStream {
	values := make([]model.SamplePair, 0, 60)
	for i := 0; i < 60; i++ {
		ts := fakeTimeRange.Start.Add(time.Duration(i) * time.Minute)
		values = append(values, model.SamplePair{Timestamp: model.TimeFromUnixNano(ts.UnixNano()), Value: model.SampleValue(value)})
	}
	return &model.SampleStream{Metric: metric, Values: values}
}

func ospByInstance(values map[string]float64) model.Matrix {
	m := model.Matrix{}
	for id, v := range values {
		m = append(m, ospStream(model.Metric{ospLabelInstanceID: model.LabelValue(id)}, v))
	}
	return m
}

func ospMockResults() mappedMockPromResult {
	info := model.Matrix{ospStream(model.Metric{
		ospLabelInstanceID:   ospInstanceA,
		ospLabelInstanceName: "vm-a",
		ospLabelProjectID:    "project-a-id",
		ospLabelProjectName:  "project-a",
		ospLabelUserID:       "user-a-id",
		ospLabelFlavor:       "m1.small",
		ospLabelHostFQDN:     "compute-0.example.com",
		"compute_host":       "compute-0.example.com",
		"project_display":    "project-a",
	}, 1)}

	labels := model.Matrix{ospStream(model.Metric{
		ospLabelInstanceID: ospInstanceA,
		ospLabelProjectID:  "project-a-id",
		"label_project_id": "project-a-id",
		"label_user_id":    "user-a-id",
		"label_flavor":     "m1.small",
	}, 1)}

	// instance B only has usage metrics and no info series, so it must be skipped
	return mappedMockPromResult{
		QueryMap["osp:instance_info"]:                 {value: info},
		QueryMap["osp:instance_uptime"]:               {value: ospByInstance(map[string]float64{ospInstanceA: 1, ospInstanceB: 1})},
		QueryMap["osp:instance_vcpus"]:                {value: ospByInstance(map[string]float64{ospInstanceA: 2, ospInstanceB: 4})},
		QueryMap["osp:instance_cpu_usage"]:            {value: ospByInstance(map[string]float64{ospInstanceA: 0.5})},
		QueryMap["osp:instance_memory_bytes"]:         {value: ospByInstance(map[string]float64{ospInstanceA: 2048 * 1048576})},
		QueryMap["osp:instance_memory_usage_bytes"]:   {value: ospByInstance(map[string]float64{ospInstanceA: 1024 * 1048576})},
		QueryMap["osp:instance_root_disk_bytes"]:      {value: ospByInstance(map[string]float64{ospInstanceA: 20 * 1073741824})},
		QueryMap["osp:instance_ephemeral_disk_bytes"]: {value: ospByInstance(map[string]float64{ospInstanceA: 0})},
		QueryMap["osp:vm_disk_allocated_size_bytes"]: {value: model.Matrix{ospStream(model.Metric{
			ospLabelInstanceID: ospInstanceA, "device": "local",
		}, 20*1073741824)}},
		QueryMap["osp:instance_labels"]: {value: labels},
	}
}

func readOSPReport(t *testing.T, path string) (map[string]int, [][]string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("failed to open report: %v", err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("failed to read report: %v", err)
	}
	if len(records) < 1 {
		t.Fatal("report has no header")
	}
	idx := map[string]int{}
	for i, h := range records[0] {
		idx[h] = i
	}
	return idx, records[1:]
}

func TestOpenStackComputeHostPrefersFQDN(t *testing.T) {
	// Nested label_replace calls run inside out; the last nonempty match wins.
	query := QueryMap["osp:instance_info"]
	publisher := strings.Index(query, `"compute_host", "$1", "publisher", "(.+)"`)
	fqdn := strings.Index(query, `"compute_host", "$1", "fqdn", "(.+)"`)
	if publisher < 0 || fqdn <= publisher {
		t.Fatalf("expected publisher fallback followed by fqdn override: %s", query)
	}
}

func TestGenerateOpenStackInstanceReport(t *testing.T) {
	mapResults := ospMockResults()
	ts := fakeTimeRange
	osc := &PrometheusCollector{
		PromConn:   mockPrometheusConnection{mappedResults: &mapResults, t: t},
		TimeSeries: &ts,
	}
	dir := t.TempDir()
	dirCfg := &dirconfig.DirectoryConfig{Reports: dirconfig.Directory{Path: dir}}

	cloud := OpenStackCloud{CloudID: "cloud-a", FileToken: cloudid.Token("cloud-a"), Collector: osc}
	if err := generateOpenStackInstanceReport(logr.Discard(), cloud, dirCfg, "202011"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	idx, rows := readOSPReport(t, filepath.Join(dir, openstackFilePrefix+cloud.FileToken+openstackInstanceSuffix+"202011.csv"))
	header := openstackInstanceRow{}.csvHeader()
	if len(idx) != len(header) {
		t.Fatalf("header mismatch: got %d columns, want %d", len(idx), len(header))
	}
	for _, h := range header {
		if _, ok := idx[h]; !ok {
			t.Errorf("missing header %q", h)
		}
	}
	for _, h := range []string{"namespace", "node", "vm_name", "pod"} {
		if _, ok := idx[h]; ok {
			t.Errorf("openstack report must not contain openshift column %q", h)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 row (instance without info skipped), got %d", len(rows))
	}
	row := rows[0]

	want := map[string]string{
		"instance_id":                 ospInstanceA,
		"instance_name":               "vm-a",
		"project_id":                  "project-a-id",
		"project_name":                "project-a",
		"user_id":                     "user-a-id",
		"user_name":                   "",
		"compute_host":                "compute-0.example.com",
		"flavor_name":                 "m1.small",
		"instance_uptime_seconds":     "3600.000000",
		"vcpus":                       "2.000000",
		"vcpu_seconds":                "7200.000000",
		"cpu_usage_seconds":           "1800.000000",
		"memory_bytes":                "2147483648.000000",
		"memory_byte_seconds":         "7730941132800.000000",
		"memory_usage_byte_seconds":   "3865470566400.000000",
		"root_disk_bytes":             "21474836480.000000",
		"root_disk_byte_seconds":      "77309411328000.000000",
		"ephemeral_disk_bytes":        "0.000000",
		"ephemeral_disk_byte_seconds": "0.000000",
		"instance_labels":             "label_flavor:m1.small|label_project_id:project-a-id|label_user_id:user-a-id",
	}
	for col, val := range want {
		i, ok := idx[col]
		if !ok {
			t.Errorf("column %q not in header", col)
			continue
		}
		if row[i] != val {
			t.Errorf("column %q: got %q, want %q", col, row[i], val)
		}
	}
}

func TestGenerateOpenStackVMMetricsReport(t *testing.T) {
	mapResults := ospMockResults()
	// Half an hour at 1 GiB, then half an hour at 512 MiB.
	memory := ospStream(model.Metric{ospLabelInstanceID: ospInstanceA}, 1<<30)
	for i := range memory.Values[30:] {
		memory.Values[30+i].Value = 512 << 20
	}
	mapResults[QueryMap["osp:instance_memory_usage_bytes"]].value = model.Matrix{memory}
	ts := fakeTimeRange
	osc := &PrometheusCollector{
		PromConn:   mockPrometheusConnection{mappedResults: &mapResults, t: t},
		TimeSeries: &ts,
	}
	dir := t.TempDir()
	dirCfg := &dirconfig.DirectoryConfig{Reports: dirconfig.Directory{Path: dir}}

	cloud := OpenStackCloud{CloudID: "cloud-a", FileToken: cloudid.Token("cloud-a"), Collector: osc}
	if err := generateOpenStackVMMetricsReport(logr.Discard(), cloud, dirCfg, "202011"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	idx, rows := readOSPReport(t, filepath.Join(dir, openstackFilePrefix+cloud.FileToken+openstackVMSuffix+"202011.csv"))
	header := vmRow{}.csvHeader()
	if len(idx) != len(header) {
		t.Fatalf("header mismatch: got %d columns, want %d", len(idx), len(header))
	}
	for _, h := range header {
		if _, ok := idx[h]; !ok {
			t.Errorf("missing header %q", h)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 row (instance without info skipped), got %d", len(rows))
	}

	want := map[string]string{
		"node":                                "compute-0.example.com",
		"resource_id":                         ospInstanceA,
		"namespace":                           "project-a",
		"vm_name":                             "vm-a",
		"vm_instance_type":                    "m1.small",
		"vm_uptime_total_seconds":             "3600.000000",
		"vm_cpu_limit_cores":                  "2.000000",
		"vm_cpu_limit_core_seconds":           "7200.000000",
		"vm_cpu_request_cores":                "2.000000",
		"vm_cpu_request_core_seconds":         "7200.000000",
		"vm_cpu_request_sockets":              "",
		"vm_cpu_request_socket_seconds":       "",
		"vm_cpu_request_threads":              "",
		"vm_cpu_request_thread_seconds":       "",
		"vm_cpu_usage_total_seconds":          "1800.000000",
		"vm_memory_limit_bytes":               "2147483648.000000",
		"vm_memory_limit_byte_seconds":        "7730941132800.000000",
		"vm_memory_request_bytes":             "2147483648.000000",
		"vm_memory_request_byte_seconds":      "7730941132800.000000",
		"vm_memory_usage_byte_seconds":        "2899102924800.000000",
		"vm_device":                           "local",
		"vm_disk_allocated_size_byte_seconds": "77309411328000.000000",
		"vm_labels":                           "label_flavor:m1.small|label_project_id:project-a-id|label_user_id:user-a-id",
	}
	row := rows[0]
	for col, val := range want {
		i, ok := idx[col]
		if !ok {
			t.Errorf("column %q not in header", col)
			continue
		}
		if row[i] != val {
			t.Errorf("column %q: got %q, want %q", col, row[i], val)
		}
	}
}

func TestOpenStackReportsSkipUnattributableUsage(t *testing.T) {
	results := ospMockResults()
	results[QueryMap["osp:instance_info"]].value = model.Matrix{}
	ts := fakeTimeRange
	cloud := OpenStackCloud{CloudID: "cloud-a", FileToken: cloudid.Token("cloud-a"), Collector: &PrometheusCollector{PromConn: mockPrometheusConnection{mappedResults: &results, t: t}, TimeSeries: &ts}}
	dirCfg := &dirconfig.DirectoryConfig{Reports: dirconfig.Directory{Path: t.TempDir()}}
	if err := generateOpenStackInstanceReport(logr.Discard(), cloud, dirCfg, "202011"); err != nil {
		t.Fatal(err)
	}
	if err := generateOpenStackVMMetricsReport(logr.Discard(), cloud, dirCfg, "202011"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dirCfg.Reports.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("unexpected header-only reports: %v", entries)
	}
}

func TestGenerateOpenStackReportsPerCloud(t *testing.T) {
	dir := t.TempDir()
	dirCfg := &dirconfig.DirectoryConfig{Reports: dirconfig.Directory{Path: dir}}

	for _, cloudID := range []string{"cloud-a", "Cloud B"} {
		mapResults := ospMockResults()
		ts := fakeTimeRange
		cloud := OpenStackCloud{
			CloudID:   cloudID,
			FileToken: cloudid.Token(cloudID),
			Collector: &PrometheusCollector{
				PromConn:   mockPrometheusConnection{mappedResults: &mapResults, t: t},
				TimeSeries: &ts,
			},
		}
		if err := generateOpenStackInstanceReport(logr.Discard(), cloud, dirCfg, "202011"); err != nil {
			t.Fatalf("instance report for %s: %v", cloudID, err)
		}
		if err := generateOpenStackVMMetricsReport(logr.Discard(), cloud, dirCfg, "202011"); err != nil {
			t.Fatalf("vm report for %s: %v", cloudID, err)
		}
	}

	for _, cloudID := range []string{"cloud-a", "Cloud B"} {
		for _, suffix := range []string{openstackInstanceSuffix, openstackVMSuffix} {
			path := filepath.Join(dir, openstackFilePrefix+cloudid.Token(cloudID)+suffix+"202011.csv")
			if _, err := os.Stat(path); err != nil {
				t.Errorf("expected report %s: %v", path, err)
			}
		}
	}
}

func TestIsAllowedOpenStackPromAddress(t *testing.T) {
	tests := []struct {
		addr string
		want bool
	}{
		{"https://metric-storage-prometheus.openstack.svc:9090", true},
		{"https://metric-storage-prometheus.openstack.svc.cluster.local:9090", true},
		{"HTTPS://Metric-Storage-Prometheus.OpenStack.SVC:9090", true},
		{"http://metric-storage-prometheus.openstack.svc:9090", false},
		{"https://prometheus.example.com", false},
		{"https://metric-storage-prometheus.openstack.svc.evil.com", false},
		{"metric-storage-prometheus.openstack.svc:9090", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsAllowedOpenStackPromAddress(tt.addr); got != tt.want {
			t.Errorf("IsAllowedOpenStackPromAddress(%q) = %v, want %v", tt.addr, got, tt.want)
		}
	}
}

func TestSetOpenStackPrometheusConfig(t *testing.T) {
	c := NewPromCollector("/nonexistent")
	spec := &metricscfgv1beta1.OpenStackPrometheusSpec{SvcAddress: "https://prometheus.example.com"}
	if err := SetOpenStackPrometheusConfig(spec, "", c); err == nil {
		t.Error("expected error for non in-cluster address")
	}

	spec.SvcAddress = "https://metric-storage-prometheus.openstack.svc:9090"
	spec.SkipTLSVerification = &trueDef
	if err := SetOpenStackPrometheusConfig(spec, "PEM", c); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.PromCfg.Address != spec.SvcAddress || c.PromCfg.CA != "PEM" || !c.PromCfg.SkipTLS {
		t.Errorf("unexpected config: %+v", c.PromCfg)
	}
	if c.PromCfg.BearerToken != "" {
		t.Error("openstack prometheus config must never carry a bearer token")
	}
}

func TestPrometheusRedirects(t *testing.T) {
	var followed atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/target" {
			http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
			return
		}
		followed.Store(true)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer server.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))

	c := NewPromCollector("")
	spec := &metricscfgv1beta1.OpenStackPrometheusSpec{SvcAddress: "https://prom.openstack.svc"}
	if err := SetOpenStackPrometheusConfig(spec, ca, c); err != nil {
		t.Fatal(err)
	}
	c.PromCfg.Address = server.URL
	if err := SetPrometheusConnection(c); err != nil {
		t.Fatal(err)
	}
	if err := TestPrometheusConnection(c); err == nil || followed.Load() {
		t.Error("OpenStack telemetry must reject redirects without contacting the target")
	}

	followed.Store(false)
	c.PromCfg = &PrometheusConfig{Address: server.URL, CA: ca}
	if err := SetPrometheusConnection(c); err != nil {
		t.Fatal(err)
	}
	if err := TestPrometheusConnection(c); err != nil || !followed.Load() {
		t.Errorf("default Prometheus client should follow redirects: %v", err)
	}
}

func TestPrometheusTLSVerification(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer server.Close()
	for _, tc := range []struct {
		name        string
		skip        *bool
		withToken   bool
		wantSuccess bool
	}{
		{"default verifies", nil, false, false},
		{"OpenStack opt-out", &trueDef, false, true},
		{"bearer always verifies", &trueDef, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewPromCollector("")
			spec := &metricscfgv1beta1.OpenStackPrometheusSpec{SvcAddress: "https://prom.openstack.svc", SkipTLSVerification: tc.skip}
			if err := SetOpenStackPrometheusConfig(spec, "", c); err != nil {
				t.Fatal(err)
			}
			c.PromCfg.Address = server.URL
			if tc.withToken {
				c.PromCfg.BearerToken = "test"
			}
			if err := SetPrometheusConnection(c); err != nil {
				t.Fatal(err)
			}
			err := TestPrometheusConnection(c)
			if (err == nil) != tc.wantSuccess {
				t.Fatalf("unexpected query result: %v", err)
			}
		})
	}
}

func testCAPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestSetPrometheusConnectionInlineCA(t *testing.T) {
	c := &PrometheusCollector{PromCfg: &PrometheusConfig{Address: "https://metric-storage-prometheus.openstack.svc:9090", CA: testCAPEM(t)}}
	if err := SetPrometheusConnection(c); err != nil {
		t.Fatalf("unexpected error with valid inline CA: %v", err)
	}

	c = &PrometheusCollector{PromCfg: &PrometheusConfig{Address: "https://metric-storage-prometheus.openstack.svc:9090", CA: "not-a-pem"}}
	if err := SetPrometheusConnection(c); err == nil {
		t.Error("expected error with invalid inline CA")
	}
}

func TestOpenStackRejectsRepeatedInvalidCA(t *testing.T) {
	c := NewPromCollector("")
	spec := &metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: "cloud-a", SvcAddress: "https://prom.openstack.svc"}
	st := &metricscfgv1beta1.OpenStackPrometheusStatus{}
	connect := func(ca string) error {
		return c.GetOpenStackPromConn(spec, st, ca, SetOpenStackPrometheusConfig, SetPrometheusConnection, func(*PrometheusCollector) error { return nil })
	}
	if err := connect(testCAPEM(t)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := connect("invalid"); err == nil {
			t.Error("accepted invalid CA on retry")
		}
		if c.PromConn != nil || st.PrometheusConnected {
			t.Error("kept stale OpenStack connection")
		}
	}
	if err := connect(testCAPEM(t)); err != nil {
		t.Fatal(err)
	}
}

func TestGetOpenStackPromConn(t *testing.T) {
	errConn := errors.New("connection refused")
	newSpec := func() *metricscfgv1beta1.OpenStackPrometheusSpec {
		return &metricscfgv1beta1.OpenStackPrometheusSpec{
			CloudID:    "cloud-a",
			SvcAddress: "https://metric-storage-prometheus.openstack.svc:9090",
		}
	}
	cfgCalls, connCalls := 0, 0
	cfgSetter := func(spec *metricscfgv1beta1.OpenStackPrometheusSpec, ca string, c *PrometheusCollector) error {
		cfgCalls++
		return SetOpenStackPrometheusConfig(spec, ca, c)
	}
	connSetter := func(c *PrometheusCollector) error {
		connCalls++
		c.PromConn = mockPrometheusConnection{singleResult: &mockPromResult{}, t: t}
		return nil
	}
	okTester := func(c *PrometheusCollector) error { return nil }
	badTester := func(c *PrometheusCollector) error { return errConn }

	c := NewPromCollector("/nonexistent")
	spec := newSpec()
	st := &metricscfgv1beta1.OpenStackPrometheusStatus{}
	if err := c.GetOpenStackPromConn(spec, st, "", cfgSetter, connSetter, okTester); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !st.PrometheusConfigured || !st.PrometheusConnected || st.SvcAddress != spec.SvcAddress || st.CloudID != "cloud-a" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if c.lastSpec != nil {
		t.Error("GetOpenStackPromConn must not touch the primary prometheus spec cache")
	}

	// unchanged spec and CA: no reconfiguration
	if err := c.GetOpenStackPromConn(spec, st, "", cfgSetter, connSetter, okTester); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfgCalls != 1 || connCalls != 1 {
		t.Errorf("expected no reconfiguration, got cfg=%d conn=%d", cfgCalls, connCalls)
	}

	// CA change triggers reconfiguration
	if err := c.GetOpenStackPromConn(spec, st, "new-ca", cfgSetter, connSetter, okTester); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfgCalls != 2 || connCalls != 2 {
		t.Errorf("expected reconfiguration on CA change, got cfg=%d conn=%d", cfgCalls, connCalls)
	}

	// failing test query is reported in status
	if err := c.GetOpenStackPromConn(spec, st, "new-ca", cfgSetter, connSetter, badTester); err == nil {
		t.Error("expected test query error")
	}
	if st.PrometheusConnected || st.ConnectionError == "" {
		t.Errorf("expected connection error in status: %+v", st)
	}

	// invalid address is reported as a configuration error
	spec = newSpec()
	spec.SvcAddress = "https://prometheus.example.com"
	st = &metricscfgv1beta1.OpenStackPrometheusStatus{}
	if err := c.GetOpenStackPromConn(spec, st, "", cfgSetter, connSetter, okTester); err == nil {
		t.Error("expected configuration error")
	}
	if st.PrometheusConfigured || st.ConfigError == "" {
		t.Errorf("expected configuration error in status: %+v", st)
	}
}
