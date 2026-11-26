//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package packaging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
)

const (
	ospTestClusterID = "ocp-cluster-id"
	ospTestCloudID   = "rhoso-cloud-id"
	ospTestCSV       = "report_period_start,report_period_end,interval_start,interval_end,instance_id\n" +
		"2021-01-01 00:00:00 +0000 UTC,2021-02-01 00:00:00 +0000 UTC,2021-01-05 17:00:00 +0000 UTC,2021-01-05 17:59:59 +0000 UTC,a\n" +
		"2021-01-01 00:00:00 +0000 UTC,2021-02-01 00:00:00 +0000 UTC,2021-01-05 18:00:00 +0000 UTC,2021-01-05 18:59:59 +0000 UTC,a\n"
)

func ospTestCR(cloudID string) *metricscfgv1beta1.MetricsConfig {
	maxSize := int64(100)
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.Packaging.MaxReports = 10
	cr.Status.Packaging.MaxSize = &maxSize
	cr.Status.ClusterID = ospTestClusterID
	if cloudID != "" {
		cr.Spec.OpenStackPrometheusConfig = &metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: cloudID}
	}
	return cr
}

// packageOSPTest stages the given report files, packages them and returns manifests keyed by tarball name.
func packageOSPTest(t *testing.T, cr *metricscfgv1beta1.MetricsConfig, withOCP, withOSP bool) map[string]FileInfoManifest {
	t.Helper()
	dirCfg := genDirCfg(t, t.TempDir())
	if withOCP {
		if _, err := Copy(0644, filepath.Join("test_files", "ocp_pod_label.csv"), filepath.Join(dirCfg.Reports.Path, "cm-openshift-pod-usage-202101.csv")); err != nil {
			t.Fatal(err)
		}
	}
	if withOSP {
		if err := os.WriteFile(filepath.Join(dirCfg.Reports.Path, "cm-openstack-instance-usage-202101.csv"), []byte(ospTestCSV), 0644); err != nil {
			t.Fatal(err)
		}
	}

	p := FilePackager{DirCfg: dirCfg, FilesAction: MoveFiles}
	if err := p.PackageReports(cr); err != nil {
		t.Fatalf("PackageReports failed: %v", err)
	}

	files, err := dirCfg.Upload.GetFiles()
	if err != nil {
		t.Fatal(err)
	}
	manifests := map[string]FileInfoManifest{}
	for _, f := range files {
		m, err := p.GetFileInfo(filepath.Join(dirCfg.Upload.Path, f))
		if err != nil {
			t.Fatalf("failed to read manifest from %s: %v", f, err)
		}
		manifests[f] = m
	}
	return manifests
}

func countFiles(files []string, marker string) int {
	n := 0
	for _, f := range files {
		if strings.Contains(f, marker) {
			n++
		}
	}
	return n
}

func TestPackageReportsSeparatesOpenStackPayload(t *testing.T) {
	manifests := packageOSPTest(t, ospTestCR(ospTestCloudID), true, true)
	if len(manifests) != 2 {
		t.Fatalf("expected 2 tarballs, got %d: %v", len(manifests), manifests)
	}

	var ocp, osp *FileInfoManifest
	for name, m := range manifests {
		m := m
		if strings.Contains(name, "-openstack") {
			osp = &m
		} else {
			ocp = &m
		}
	}
	if ocp == nil || osp == nil {
		t.Fatalf("expected one openshift and one openstack tarball, got %v", manifests)
	}

	if ocp.ClusterID != ospTestClusterID {
		t.Errorf("openshift manifest cluster_id = %q, want %q", ocp.ClusterID, ospTestClusterID)
	}
	if countFiles(ocp.Files, "cm-openstack-") != 0 || countFiles(ocp.Files, "cm-openshift-pod") != 1 {
		t.Errorf("unexpected openshift manifest files: %v", ocp.Files)
	}

	if osp.ClusterID != ospTestCloudID {
		t.Errorf("openstack manifest cluster_id = %q, want %q", osp.ClusterID, ospTestCloudID)
	}
	if len(osp.Files) != 1 || countFiles(osp.Files, "cm-openstack-instance-usage") != 1 {
		t.Errorf("unexpected openstack manifest files: %v", osp.Files)
	}
	if len(osp.ROSFiles) != 0 {
		t.Errorf("openstack manifest must not list ROS files: %v", osp.ROSFiles)
	}
	if osp.UUID == ocp.UUID {
		t.Error("openstack and openshift manifests must have different UUIDs")
	}
	wantStart := time.Date(2021, 1, 5, 17, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2021, 1, 5, 18, 59, 59, 0, time.UTC)
	if !osp.Start.Equal(wantStart) || !osp.End.Equal(wantEnd) {
		t.Errorf("openstack manifest interval = %v - %v, want %v - %v", osp.Start, osp.End, wantStart, wantEnd)
	}
}

func TestPackageReportsOpenStackOnly(t *testing.T) {
	manifests := packageOSPTest(t, ospTestCR(ospTestCloudID), false, true)
	if len(manifests) != 1 {
		t.Fatalf("expected 1 tarball, got %d", len(manifests))
	}
	for name, m := range manifests {
		if !strings.Contains(name, "-openstack") || m.ClusterID != ospTestCloudID {
			t.Errorf("expected only the openstack payload, got %s with cluster_id %q", name, m.ClusterID)
		}
	}
}

func TestPackageReportsOpenStackWithoutCloudID(t *testing.T) {
	manifests := packageOSPTest(t, ospTestCR(""), true, true)
	if len(manifests) != 1 {
		t.Fatalf("expected only the openshift tarball, got %d", len(manifests))
	}
	for name, m := range manifests {
		if strings.Contains(name, "-openstack") || countFiles(m.Files, "cm-openstack-") != 0 {
			t.Errorf("openstack files must not be packaged without a cloud_id: %s %v", name, m.Files)
		}
	}
}

func TestOpenStackCloudIDFallsBackToStatus(t *testing.T) {
	cr := ospTestCR("")
	cr.Status.OpenStackPrometheus = &metricscfgv1beta1.OpenStackPrometheusStatus{CloudID: "from-status"}
	if got := OpenStackCloudID(cr); got != "from-status" {
		t.Errorf("OpenStackCloudID() = %q, want %q", got, "from-status")
	}
	cr = ospTestCR("from-spec")
	cr.Status.OpenStackPrometheus = &metricscfgv1beta1.OpenStackPrometheusStatus{CloudID: "from-status"}
	if got := OpenStackCloudID(cr); got != "from-spec" {
		t.Errorf("OpenStackCloudID() = %q, want %q", got, "from-spec")
	}
}
