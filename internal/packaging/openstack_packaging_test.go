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
	"github.com/project-koku/koku-metrics-operator/internal/cloudid"
)

const (
	ospTestClusterID = "ocp-cluster-id"
	ospTestCloudID   = "rhoso-cloud-id"
	ospTestCSV       = "report_period_start,report_period_end,interval_start,interval_end,instance_id\n" +
		"2021-01-01 00:00:00 +0000 UTC,2021-02-01 00:00:00 +0000 UTC,2021-01-05 17:00:00 +0000 UTC,2021-01-05 17:59:59 +0000 UTC,a\n" +
		"2021-01-01 00:00:00 +0000 UTC,2021-02-01 00:00:00 +0000 UTC,2021-01-05 18:00:00 +0000 UTC,2021-01-05 18:59:59 +0000 UTC,a\n"
)

func ospTestCR(cloudIDs ...string) *metricscfgv1beta1.MetricsConfig {
	maxSize := int64(100)
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.Packaging.MaxReports = 10
	cr.Status.Packaging.MaxSize = &maxSize
	cr.Status.ClusterID = ospTestClusterID
	for _, id := range cloudIDs {
		cr.Spec.OpenStackPrometheusConfigs = append(cr.Spec.OpenStackPrometheusConfigs,
			metricscfgv1beta1.OpenStackPrometheusSpec{CloudID: id})
	}
	return cr
}

// packageOSPTest stages the given report files, packages them and returns manifests keyed by tarball name.
func packageOSPTest(t *testing.T, cr *metricscfgv1beta1.MetricsConfig, withOCP bool, ospCloudIDs ...string) map[string]FileInfoManifest {
	t.Helper()
	dirCfg := genDirCfg(t, t.TempDir())
	if withOCP {
		if _, err := Copy(0644, filepath.Join("test_files", "ocp_pod_label.csv"), filepath.Join(dirCfg.Reports.Path, "cm-openshift-pod-usage-202101.csv")); err != nil {
			t.Fatal(err)
		}
	}
	for _, cloudID := range ospCloudIDs {
		name := "cm-openstack-" + cloudid.Token(cloudID) + "-instance-usage-202101.csv"
		if err := os.WriteFile(filepath.Join(dirCfg.Reports.Path, name), []byte(ospTestCSV), 0644); err != nil {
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
	manifests := packageOSPTest(t, ospTestCR(ospTestCloudID), true, ospTestCloudID)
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
	if len(osp.Files) != 1 || countFiles(osp.Files, "cm-openstack-"+cloudid.Token(ospTestCloudID)) != 1 {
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
	manifests := packageOSPTest(t, ospTestCR(ospTestCloudID), false, ospTestCloudID)
	if len(manifests) != 1 {
		t.Fatalf("expected 1 tarball, got %d", len(manifests))
	}
	for name, m := range manifests {
		if !strings.Contains(name, "-openstack-"+cloudid.Token(ospTestCloudID)) || m.ClusterID != ospTestCloudID {
			t.Errorf("expected only the openstack payload, got %s with cluster_id %q", name, m.ClusterID)
		}
	}
}

func TestPackageReportsMultipleOpenStackClouds(t *testing.T) {
	clouds := []string{"cloud-a", "cloud-b"}
	manifests := packageOSPTest(t, ospTestCR(clouds...), true, clouds...)
	if len(manifests) != 3 {
		t.Fatalf("expected 3 tarballs (1 openshift + 2 openstack), got %d: %v", len(manifests), manifests)
	}
	found := map[string]FileInfoManifest{}
	for name, m := range manifests {
		for _, id := range clouds {
			if strings.Contains(name, "-openstack-"+cloudid.Token(id)) {
				found[id] = m
			}
		}
	}
	for _, id := range clouds {
		m, ok := found[id]
		if !ok {
			t.Fatalf("missing openstack payload for cloud %q: %v", id, manifests)
		}
		if m.ClusterID != id {
			t.Errorf("cloud %q manifest cluster_id = %q", id, m.ClusterID)
		}
		if len(m.Files) != 1 || !strings.Contains(m.Files[0], "cm-openstack-"+cloudid.Token(id)) {
			t.Errorf("cloud %q payload has wrong files: %v", id, m.Files)
		}
	}
}

func TestPackageReportsOpenStackWithoutCloudID(t *testing.T) {
	// An OpenStack report whose token does not match any configured cloud is not uploaded.
	manifests := packageOSPTest(t, ospTestCR(), true, "unknown-cloud")
	if len(manifests) != 1 {
		t.Fatalf("expected only the openshift tarball, got %d", len(manifests))
	}
	for name, m := range manifests {
		if strings.Contains(name, "-openstack") || countFiles(m.Files, "cm-openstack-") != 0 {
			t.Errorf("openstack files must not be packaged without a configured cloud: %s %v", name, m.Files)
		}
	}
}

func TestOpenStackCloudIDsByToken(t *testing.T) {
	cr := ospTestCR("rhoso-cloud-id", "Other Cloud")
	ids := OpenStackCloudIDsByToken(cr)
	if ids[cloudid.Token("rhoso-cloud-id")] != "rhoso-cloud-id" {
		t.Errorf("unexpected token map: %v", ids)
	}
	if ids[cloudid.Token("Other Cloud")] != "Other Cloud" {
		t.Errorf("unexpected token map: %v", ids)
	}
}
