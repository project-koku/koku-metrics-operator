//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package controller

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	jsonpatch "github.com/evanphx/json-patch/v5"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/collector"
	"github.com/project-koku/koku-metrics-operator/internal/dirconfig"
)

type progressClient struct {
	client.Client
	current *metricscfgv1beta1.MetricsConfig
	writer  progressWriter
}

func (c *progressClient) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if c.current == nil {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "metricsconfigs"}, key.Name)
	}
	c.current.DeepCopyInto(obj.(*metricscfgv1beta1.MetricsConfig))
	return nil
}

func (c *progressClient) Status() client.SubResourceWriter { return &c.writer }

type progressWriter struct {
	client.SubResourceWriter
	patch func(*metricscfgv1beta1.MetricsConfig, client.Patch) error
}

func (w *progressWriter) Patch(_ context.Context, obj client.Object, patch client.Patch, _ ...client.SubResourcePatchOption) error {
	return w.patch(obj.(*metricscfgv1beta1.MetricsConfig), patch)
}

func TestQueryProgressConflict(t *testing.T) {
	before := &metricscfgv1beta1.MetricsConfig{ObjectMeta: metav1.ObjectMeta{Name: "test", ResourceVersion: "1"}}
	before.Status.Reports.DataCollectionMessage = "previous query failed"
	desired := before.DeepCopy()
	desired.Status.Reports.DataCollectionMessage = ""
	desired.Status.Prometheus.LastQuerySuccessTime = metav1.Now()
	c := &progressClient{current: before.DeepCopy()}
	c.current.ResourceVersion = "2"
	c.current.Status.Upload.LastUploadStatus = "202"
	attempts := 0
	c.writer.patch = func(obj *metricscfgv1beta1.MetricsConfig, patch client.Patch) error {
		attempts++
		data, err := patch.Data(obj)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := json.Marshal(c.current)
		if err != nil {
			t.Fatal(err)
		}
		// Apply null deletions as the status subresource would.
		merged, err := jsonpatch.MergePatch(stored, data)
		if err != nil {
			t.Fatal(err)
		}
		got := &metricscfgv1beta1.MetricsConfig{}
		if err := json.Unmarshal(merged, got); err != nil {
			t.Fatal(err)
		}
		if got.ResourceVersion != c.current.ResourceVersion {
			return apierrors.NewConflict(schema.GroupResource{Resource: "metricsconfigs"}, obj.Name, errors.New("stale version"))
		}
		if got.Status.Upload.LastUploadStatus != "202" || got.Status.Reports.DataCollectionMessage != "" ||
			got.Status.Prometheus.LastQuerySuccessTime.IsZero() {
			t.Fatalf("unexpected status patch %s", data)
		}
		got.ResourceVersion = "3"
		got.DeepCopyInto(obj)
		return nil
	}
	r := &MetricsConfigReconciler{Client: c, apiReader: c}
	if err := r.saveStatus(t.Context(), before, desired); err != nil || attempts != 2 {
		t.Fatalf("expected conflict then success, got %d attempts, %v", attempts, err)
	}
	if desired.ResourceVersion != "3" || desired.Status.Upload.LastUploadStatus != "" {
		t.Fatal("only the new resource version should be copied into the local status baseline")
	}
}

func TestQueryProgressConflictStopsStaleWrites(t *testing.T) {
	before := &metricscfgv1beta1.MetricsConfig{ObjectMeta: metav1.ObjectMeta{Name: "test", ResourceVersion: "1"}}
	desired := before.DeepCopy()
	desired.Status.Prometheus.LastQuerySuccessTime = metav1.Now()
	newer := before.DeepCopy()
	newer.ResourceVersion = "2"
	newer.Status.Prometheus.LastQuerySuccessTime = metav1.NewTime(desired.Status.Prometheus.LastQuerySuccessTime.Add(time.Hour))

	for _, tc := range []struct {
		name    string
		current *metricscfgv1beta1.MetricsConfig
	}{
		{"another reconcile saved a later hour", newer},
		{"resource was deleted", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &progressClient{current: tc.current}
			attempts := 0
			c.writer.patch = func(obj *metricscfgv1beta1.MetricsConfig, _ client.Patch) error {
				attempts++
				return apierrors.NewConflict(schema.GroupResource{Resource: "metricsconfigs"}, obj.Name, errors.New("stale version"))
			}
			r := &MetricsConfigReconciler{Client: c, apiReader: c}
			err := r.saveStatus(t.Context(), before, desired)
			if err == nil || apierrors.IsConflict(err) || attempts != 1 {
				t.Fatalf("expected to stop after the first conflict, got %d attempts, %v", attempts, err)
			}
			if tc.current == nil && !apierrors.IsNotFound(err) {
				t.Fatalf("expected deletion to propagate, got %v", err)
			}
		})
	}
}

type retryPrometheus struct {
	usage        model.SampleValue
	failStorage  bool
	failWorkload bool
}

func (p *retryPrometheus) QueryRange(_ context.Context, query string, _ promv1.Range, _ ...promv1.Option) (model.Value, promv1.Warnings, error) {
	switch query {
	case collector.QueryMap["cost:node_capacity_cpu_cores"], collector.QueryMap["cost:pod_usage_cpu_cores"]:
		return model.Matrix{{
			Metric: model.Metric{"node": "worker", "namespace": "test", "pod": "example"},
			Values: []model.SamplePair{{Value: p.usage}},
		}}, nil, nil
	case collector.QueryMap["cost:persistentvolumeclaim_capacity_bytes"]:
		if p.failStorage {
			return nil, nil, errors.New("storage query failed")
		}
	}
	return model.Matrix{}, nil, nil
}

func (p *retryPrometheus) Query(_ context.Context, query string, _ time.Time, _ ...promv1.Option) (model.Value, promv1.Warnings, error) {
	switch query {
	case collector.QueryMap["ros:namespace_filter"]:
		return model.Vector{{Metric: model.Metric{"namespace": "test"}}}, nil, nil
	case collector.QueryMap["ros:image_workloads"]:
		if p.failWorkload {
			return nil, nil, errors.New("many-to-many matching not allowed")
		}
	}
	return model.Vector{}, nil, nil
}

func TestCostReportRetryAfterROSFailure(t *testing.T) {
	oldRetries, oldTracker := collector.MaxRetries, retryTracker
	oldNow, oldRetention := now, retentionPeriod
	t.Cleanup(func() {
		collector.MaxRetries, retryTracker = oldRetries, oldTracker
		now, retentionPeriod = oldNow, oldRetention
	})
	collector.MaxRetries, retryTracker = 0, make(map[time.Time]int)
	start := time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)
	now = func() time.Time { return start.Add(48 * time.Hour) }
	retentionPeriod = fourteenDayDuration
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.PrometheusConfig.DisableMetricsCollectionCostManagement = &falseDef
	cr.Spec.PrometheusConfig.DisableMetricsCollectionResourceOptimization = &falseDef
	previous := metav1.NewTime(start.Add(-time.Hour))
	cr.Status.Prometheus.LastQuerySuccessTime = previous
	dirs := &dirconfig.DirectoryConfig{Reports: dirconfig.Directory{Path: t.TempDir()}}
	prom := &retryPrometheus{failWorkload: true}
	r := &MetricsConfigReconciler{promCollector: &collector.PrometheusCollector{PromConn: prom}}
	ts := promv1.Range{Start: start, End: start.Add(time.Hour - time.Second), Step: time.Minute}
	// Cost reports are already on disk when the workload join fails. A later
	// reconcile can revisit the same hour with different Prometheus samples.
	for i, want := range []string{"60.000000", "120.000000", "180.000000"} {
		prom.usage = model.SampleValue(i + 1)
		prom.failWorkload = i < 2
		err := collectPromStats(r, cr, dirs, ts)
		checkPodUsage(t, dirs, want)
		if prom.failWorkload {
			next, _ := getTimeRange(t.Context(), r, cr)
			if err == nil || !cr.Status.Prometheus.LastQuerySuccessTime.Equal(&previous) || !next.Equal(start) {
				t.Fatalf("expected retry of %v, got %v, %v", start, next, err)
			}
		} else if err != nil || !cr.Status.Prometheus.LastQuerySuccessTime.Time.Equal(start) {
			t.Fatalf("expected query progress after recovery, got %v, %v", cr.Status.Prometheus.LastQuerySuccessTime, err)
		}
	}
}

func TestRetryAfterPartialCollection(t *testing.T) {
	originalRetries, originalTracker := collector.MaxRetries, retryTracker
	t.Cleanup(func() { collector.MaxRetries, retryTracker = originalRetries, originalTracker })
	collector.MaxRetries, retryTracker = 0, make(map[time.Time]int)
	prom := &retryPrometheus{usage: 1, failStorage: true}
	r := &MetricsConfigReconciler{promCollector: &collector.PrometheusCollector{PromConn: prom}}
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.PrometheusConfig.DisableMetricsCollectionCostManagement = &falseDef
	dirs := &dirconfig.DirectoryConfig{Reports: dirconfig.Directory{Path: t.TempDir()}}
	start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ts := promv1.Range{Start: start, End: start.Add(time.Hour - time.Second), Step: time.Minute}
	if err := collectPromStats(r, cr, dirs, ts); err == nil || !cr.Status.Prometheus.LastQuerySuccessTime.IsZero() {
		t.Fatalf("expected failed collection without progress, got %v", err)
	}
	checkPodUsage(t, dirs, "60.000000")
	prom.usage, prom.failStorage = 2, false
	if err := collectPromStats(r, cr, dirs, ts); err != nil {
		t.Fatal(err)
	}
	checkPodUsage(t, dirs, "120.000000")
}

func checkPodUsage(t *testing.T, dirs *dirconfig.DirectoryConfig, want string) {
	t.Helper()
	file, err := os.Open(filepath.Join(dirs.Reports.Path, "cm-openshift-pod-usage-202612.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected header and one pod, got %v, %v", rows, err)
	}
	if i := slices.Index(rows[0], "pod_usage_cpu_core_seconds"); i < 0 || rows[1][i] != want {
		t.Fatalf("expected pod usage %s, got %v", want, rows)
	}
}

func TestReconcileAfterQueryStatusFailure(t *testing.T) {
	oldDirs, oldNow, oldRetention, oldTracker := dirCfg, now, retentionPeriod, retryTracker
	oldCommit := GitCommit
	GitCommit = "test"
	oldCfg, oldConn, oldTester := promCfgSetter, promConnSetter, promConnTester
	t.Cleanup(func() {
		GitCommit = oldCommit
		dirCfg, now, retentionPeriod, retryTracker = oldDirs, oldNow, oldRetention, oldTracker
		promCfgSetter, promConnSetter, promConnTester = oldCfg, oldConn, oldTester
	})
	dirCfg = &dirconfig.DirectoryConfig{
		Parent: dirconfig.Directory{Path: t.TempDir()}, Reports: dirconfig.Directory{Path: t.TempDir()},
		Upload: dirconfig.Directory{Path: t.TempDir()}, Staging: dirconfig.Directory{Path: t.TempDir()},
	}
	now = func() time.Time { return time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC) }
	retentionPeriod, retryTracker = fourteenDayDuration, make(map[time.Time]int)
	prom := &retryPrometheus{usage: 1}
	promCfgSetter = func(*metricscfgv1beta1.PrometheusSpec, *collector.PrometheusCollector) error { return nil }
	promConnSetter = func(c *collector.PrometheusCollector) error { c.PromConn = prom; return nil }
	promConnTester = func(*collector.PrometheusCollector) error { return nil }
	cycle := int64(360)
	cr := &metricscfgv1beta1.MetricsConfig{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "koku-metrics-operator", ResourceVersion: "1"}}
	cr.Status.ClusterID, cr.Status.ClusterVersion = "cluster", "4.20"
	cr.Status.OperatorCommit = GitCommit
	cr.Spec.Upload.UploadCycle = &cycle
	cr.Spec.Packaging = metricscfgv1beta1.PackagingSpec{MaxSize: 100, MaxReports: 30}
	cr.Spec.PrometheusConfig.DisableMetricsCollectionCostManagement = &falseDef
	c := &progressClient{current: cr}
	failure := errors.New("status unavailable")
	attempts := 0
	c.writer.patch = func(obj *metricscfgv1beta1.MetricsConfig, patch client.Patch) error {
		attempts++
		if attempts == 3 {
			data, err := patch.Data(obj)
			if err != nil {
				t.Fatal(err)
			}
			var meta metricscfgv1beta1.MetricsConfig
			if err := json.Unmarshal(data, &meta); err != nil || meta.ResourceVersion != "2" {
				t.Fatalf("final patch must use the checkpoint resource version: %s, %v", data, err)
			}
		}
		if attempts <= 2 {
			files, err := dirCfg.Upload.GetFiles()
			if err != nil || len(files) != 0 || !obj.Status.Prometheus.LastQuerySuccessTime.Time.Equal(now().Add(-time.Hour)) {
				t.Fatalf("expected progress before packaging, got %v, %v, %v", obj.Status.Prometheus, files, err)
			}
			if attempts == 1 {
				return failure
			}
			obj.ResourceVersion = "2"
		}
		c.current = obj.DeepCopy()
		return nil
	}
	r := &MetricsConfigReconciler{Client: c, apiReader: c}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cr)}
	if _, err := r.Reconcile(t.Context(), req); !errors.Is(err, failure) {
		t.Fatalf("expected status failure, got %v", err)
	}
	checkPodUsage(t, dirCfg, "60.000000")
	prom.usage = 2
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	checkPodUsage(t, dirCfg, "120.000000")
	if attempts != 3 || len(c.current.Status.Packaging.PackagedFiles) != 1 {
		t.Fatalf("expected checkpoint and final packaged status, got %d attempts, %v", attempts, c.current.Status.Packaging)
	}
}
