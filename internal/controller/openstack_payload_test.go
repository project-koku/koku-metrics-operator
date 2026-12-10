// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/collector"
	"github.com/project-koku/koku-metrics-operator/internal/dirconfig"
	"github.com/project-koku/koku-metrics-operator/internal/packaging"
)

type payloadPrometheus struct {
	mockPrometheusConnection
	instances model.Matrix
}

func (p *payloadPrometheus) QueryRange(_ context.Context, query string, r promv1.Range, _ ...promv1.Option) (model.Value, promv1.Warnings, error) {
	switch query {
	case collector.QueryMap["osp:instance_info"]:
		return p.instances, nil, nil
	case collector.QueryMap["cost:node_allocatable_cpu_cores"], collector.QueryMap["cost:pod_request_cpu_cores"]:
		return model.Matrix{{Metric: model.Metric{"node": "worker", "namespace": "test", "pod": "pod"},
			Values: []model.SamplePair{{Timestamp: model.TimeFromUnixNano(r.Start.UnixNano()), Value: 1}}}}, nil, nil
	}
	return model.Matrix{}, nil, nil
}

func archiveCSVs(t *testing.T, path string) []string {
	t.Helper()
	g := NewWithT(t)
	f, err := os.Open(path)
	g.Expect(err).NotTo(HaveOccurred())
	defer f.Close()
	gz, err := gzip.NewReader(f)
	g.Expect(err).NotTo(HaveOccurred())
	defer gz.Close()
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return names
		}
		g.Expect(err).NotTo(HaveOccurred())
		if strings.HasSuffix(h.Name, ".csv") {
			names = append(names, h.Name)
		}
	}
}

func TestOpenStackPayloadNames(t *testing.T) {
	oldSetter, oldTester := promConnSetter, promConnTester
	t.Cleanup(func() { promConnSetter, promConnTester = oldSetter, oldTester })
	promConnTester = func(*collector.PrometheusCollector) error { return nil }
	for _, tc := range []struct {
		name   string
		vmName string
		parts  int
	}{
		{"normal", "small", 1},
		// Three large rows force both reports across the 1 MiB split threshold.
		{"split", strings.Repeat("x", 512*1024), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			const id = "sno-a"
			cr := &metricscfgv1beta1.MetricsConfig{}
			cr.Status.ClusterID = "ocp"
			cr.Status.Packaging.MaxSize = new(int64(1))
			cr.Spec.PrometheusConfig.DisableMetricsCollectionCostManagement = new(false)
			cr.Spec.OpenStackPrometheusConfigs = []metricscfgv1beta1.OpenStackPrometheusSpec{
				{CloudID: id, SvcAddress: "https://prometheus.openstack.svc:9090"},
			}
			start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			osp := &payloadPrometheus{}
			for _, instance := range []model.LabelValue{"a", "b", "c"} {
				osp.instances = append(osp.instances, &model.SampleStream{
					Metric: model.Metric{"resource": instance, "resource_name": model.LabelValue(tc.vmName), "project": "project", "project_display": "project"},
					Values: []model.SamplePair{{Timestamp: model.TimeFromUnixNano(start.UnixNano()), Value: 1}},
				})
			}
			promConnSetter = func(c *collector.PrometheusCollector) error { c.PromConn = osp; return nil }
			r := &MetricsConfigReconciler{promCollector: &collector.PrometheusCollector{
				PromConn: &payloadPrometheus{}, ContextTimeout: time.Minute,
				TimeSeries: &promv1.Range{Start: start, End: start.Add(time.Hour - time.Second), Step: time.Minute},
			}}
			g.Expect(getOpenStackPromCollectors(t.Context(), r, cr)).To(Succeed())
			g.Expect(r.ospClouds).To(HaveLen(1))
			dirs := &dirconfig.DirectoryConfig{
				Reports: dirconfig.Directory{Path: t.TempDir()},
				Staging: dirconfig.Directory{Path: t.TempDir()},
				Upload:  dirconfig.Directory{Path: t.TempDir()},
			}
			failures, err := collector.GenerateReports(cr, dirs, r.promCollector, r.ospClouds)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(failures).To(BeEmpty())
			p := packaging.FilePackager{DirCfg: dirs, FilesAction: packaging.MoveFiles}
			g.Expect(p.PackageReports(cr)).To(Succeed())
			g.Expect(dirs.Reports.GetFiles()).To(BeEmpty())
			files, err := dirs.Upload.GetFiles()
			g.Expect(err).NotTo(HaveOccurred())
			var entries, manifest []string
			for _, file := range files {
				path := filepath.Join(dirs.Upload.Path, file)
				m, err := p.GetFileInfo(path)
				g.Expect(err).NotTo(HaveOccurred())
				if m.ClusterID == cr.Status.ClusterID {
					continue
				}
				g.Expect(m.ClusterID).To(Equal(id))
				g.Expect(file).To(ContainSubstring("-cost-mgmt-openstack-" + r.ospClouds[0].FileToken))
				// Split archives share a manifest listing all parts.
				if manifest == nil {
					manifest = m.Files
				}
				g.Expect(m.Files).To(ConsistOf(manifest))
				entries = append(entries, archiveCSVs(t, path)...)
			}
			g.Expect(entries).To(ConsistOf(manifest))
			parts := map[string]int{}
			for _, name := range entries {
				g.Expect(len(name)).To(BeNumerically("<=", 128), "Koku report_name: %s", name)
				for _, kind := range []string{"instance", "vm"} {
					if strings.Contains(name, "-"+kind+"-usage-") {
						parts[kind]++
					}
				}
			}
			g.Expect(parts).To(Equal(map[string]int{"instance": tc.parts, "vm": tc.parts}))
		})
	}
}
