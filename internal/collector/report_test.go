package collector

import (
	"encoding/csv"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
)

var (
	errCtxTimeout = errors.New("context timeout")
	errTest       = errors.New("test error")
)

func readReport(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func TestReplaceReportInterval(t *testing.T) {
	for _, tc := range []struct {
		name     string
		duration time.Duration
		row      func(*promv1.Range, string) csvStruct
	}{
		{"pod", time.Hour, func(ts *promv1.Range, v string) csvStruct {
			row := newPodRow(ts)
			row.Pod = "example"
			row.ModeCapacityCPUCoreSeconds = v
			return row
		}},
		{"node", time.Hour, func(ts *promv1.Range, v string) csvStruct {
			row := newNodeRow(ts)
			row.NodeLabels = "label=\"quoted,\n" + v + "\""
			return row
		}},
		{"storage", time.Hour, func(ts *promv1.Range, v string) csvStruct {
			row := newStorageRow(ts)
			row.PersistentVolumeClaimUsageByteSeconds = v
			return row
		}},
		{"namespace", time.Hour, func(ts *promv1.Range, v string) csvStruct {
			row := newNamespaceRow(ts)
			row.NamespaceLabels = v
			return row
		}},
		{"vm", time.Hour, func(ts *promv1.Range, v string) csvStruct {
			row := newVMRow(ts)
			row.DiskAllocatedSizeBytes = v
			return row
		}},
		{"gpu", time.Hour, func(ts *promv1.Range, v string) csvStruct {
			row := newNvidiaGpuRow(ts)
			row.GpuPodUtilization = v
			return row
		}},
		{"ros-container", 15 * time.Minute, func(ts *promv1.Range, v string) csvStruct {
			row := newROSContainerRow(ts)
			row.CPUUsageContainerAvg = v
			return row
		}},
		{"ros-namespace", 15 * time.Minute, func(ts *promv1.Range, v string) csvStruct {
			row := newROSNamespaceRow(ts)
			row.CPUUsageAvg = v
			return row
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "reports")
			ts := fakeTimeRange
			if tc.duration == 15*time.Minute {
				ts.Start = ts.Start.Add(time.Second)
			}
			ts.End = ts.Start.Add(tc.duration - time.Second)
			old := tc.row(&ts, "56640")
			updated := tc.row(&ts, "57600")
			ts.Start, ts.End = ts.Start.Add(tc.duration), ts.End.Add(tc.duration)
			other := tc.row(&ts, "unchanged")

			write := func(template csvStruct, rows mappedCSVStruct) {
				t.Helper()
				if err := writeReport(dir, "report.csv", template, rows); err != nil {
					t.Fatal(err)
				}
			}
			write(old, mappedCSVStruct{"resource": old, "removed": old})
			write(other, mappedCSVStruct{"other": other})
			for range 2 {
				write(updated, mappedCSVStruct{"resource": updated})
				want := [][]string{updated.csvHeader(), updated.csvRow(), other.csvRow()}
				if got := readReport(t, filepath.Join(dir, "report.csv")); !reflect.DeepEqual(got, want) {
					t.Fatalf("got %v, want %v", got, want)
				}
			}
			write(updated, nil)
			want := [][]string{updated.csvHeader(), other.csvRow()}
			if got := readReport(t, filepath.Join(dir, "report.csv")); !reflect.DeepEqual(got, want) {
				t.Fatalf("empty retry left %v, want %v", got, want)
			}
		})
	}
}

func TestClaimlessVolumesSurviveRetry(t *testing.T) {
	dir := t.TempDir()
	a, b := newStorageRow(&fakeTimeRange), newStorageRow(&fakeTimeRange)
	a.PersistentVolume, b.PersistentVolume = "pv-a", "pv-b"
	for _, class := range []string{"old", "new"} {
		a.StorageClass, b.StorageClass = class, class
		if err := writeReport(dir, "storage.csv", a, mappedCSVStruct{"a": a, "b": b}); err != nil {
			t.Fatal(err)
		}
	}
	got := readReport(t, filepath.Join(dir, "storage.csv"))
	if !reflect.DeepEqual(got, [][]string{a.csvHeader(), a.csvRow(), b.csvRow()}) &&
		!reflect.DeepEqual(got, [][]string{a.csvHeader(), b.csvRow(), a.csvRow()}) {
		t.Fatalf("expected both claimless volumes exactly once, got %v", got)
	}
}

func TestDamagedReportIsSetAside(t *testing.T) {
	pod := newPodRow(&fakeTimeRange)
	pod.Pod = "example"
	header := strings.Join(pod.csvHeader(), ",") + "\n"
	for name, original := range map[string]string{
		"torn row":           header + strings.Join(pod.csvRow(), ",") + "\n2026-12-01 00",
		"unterminated quote": header + "\"unterminated",
		"different header":   "previous,format\nold,row\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "pods.csv")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if err := writeReport(dir, "pods.csv", pod, mappedCSVStruct{"pod": pod}); err != nil {
				t.Fatal(err)
			}
			if got, want := readReport(t, path), [][]string{pod.csvHeader(), pod.csvRow()}; !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
			if got, err := os.ReadFile(path + ".invalid"); err != nil || string(got) != original {
				t.Fatalf("expected the damaged report to be kept, got %q, %v", got, err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
				t.Fatalf("unexpected files: %v, %v", files, err)
			}
		})
	}
}

func TestUnreadableReportIsNotSetAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pods.csv")
	// Reading a directory fails with an I/O error instead of a CSV error.
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	pod := newPodRow(&fakeTimeRange)
	if err := writeReport(dir, "pods.csv", pod, mappedCSVStruct{"pod": pod}); err == nil || errors.Is(err, errDamagedReport) {
		t.Fatalf("expected a read error, got %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 || files[0].Name() != "pods.csv" {
		t.Fatalf("expected the report to stay in place, got %v, %v", files, err)
	}
}

func TestStaleTemporaryReportsAreRemoved(t *testing.T) {
	dir := t.TempDir()
	// The orphan can belong to a report that is never written again.
	for _, name := range []string{".nodes-202611.csv-123.tmp", "nodes-202611.csv"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pod := newPodRow(&fakeTimeRange)
	if err := writeReport(dir, "pods.csv", pod, mappedCSVStruct{"pod": pod}); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 || files[0].Name() != "nodes-202611.csv" || files[1].Name() != "pods.csv" {
		t.Fatalf("expected only the reports to remain, got %v, %v", files, err)
	}
}

func TestIsSyncUnsupported(t *testing.T) {
	for errno, want := range map[syscall.Errno]bool{
		syscall.EINVAL: true, syscall.ENOTSUP: true, syscall.EIO: false, syscall.ENOSPC: false,
	} {
		if got := isSyncUnsupported(&os.PathError{Op: "sync", Path: "reports", Err: errno}); got != want {
			t.Errorf("%v: got %v, want %v", errno, got, want)
		}
	}
}

func TestWriteIntervalsPropagatesWriteErrors(t *testing.T) {
	// Large fields force a write before csv.Writer.Flush, including while
	// copying an unaffected interval or inserting a replacement before it.
	small := newPodRow(&fakeTimeRange)
	large := small
	large.PodLabels = strings.Repeat("x", 64*1024)
	next := fakeTimeRange
	next.Start, next.End = next.Start.Add(time.Hour), next.End.Add(time.Hour)
	later := newPodRow(&next)
	largeLater := later
	largeLater.PodLabels = large.PodLabels

	for _, tc := range []struct {
		name               string
		existing, incoming podRow
	}{
		{"flush buffered rows", small, small},
		{"append new interval", small, largeLater},
		{"insert before later interval", later, large},
		{"copy earlier interval", large, later},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := writeReport(dir, "pods.csv", tc.existing, mappedCSVStruct{"pod": tc.existing}); err != nil {
				t.Fatal(err)
			}
			dst, err := os.Create(filepath.Join(dir, "closed.tmp"))
			if err != nil {
				t.Fatal(err)
			}
			if err := dst.Close(); err != nil {
				t.Fatal(err)
			}
			err = writeIntervals(dst, filepath.Join(dir, "pods.csv"), tc.incoming, mappedCSVStruct{"pod": tc.incoming})
			if !errors.Is(err, os.ErrClosed) {
				t.Fatalf("expected closed file error, got %v", err)
			}
		})
	}
}

// Older reports can have additional copies appended after later hours.
func TestReplaceScatteredPodRows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pod.csv")
	ts := fakeTimeRange
	pod := newPodRow(&ts)
	pod.Pod = "example"
	ts.Start, ts.End = ts.Start.Add(time.Hour), ts.End.Add(time.Hour)
	later := newPodRow(&ts)
	later.Pod = pod.Pod
	var contents strings.Builder
	writer := csv.NewWriter(&contents)
	pod.PodUsageCPUCoreSeconds = "10"
	first := pod.csvRow()
	pod.PodUsageCPUCoreSeconds = "11"
	second := pod.csvRow()
	pod.PodUsageCPUCoreSeconds = "12"
	if err := writer.WriteAll([][]string{pod.csvHeader(), first, later.csvRow(), second, pod.csvRow()}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents.String()), 0600); err != nil {
		t.Fatal(err)
	}

	pod.PodUsageCPUCoreSeconds = "13"
	if err := writeReport(dir, "pod.csv", pod, mappedCSVStruct{pod.Pod: pod}); err != nil {
		t.Fatal(err)
	}
	want := [][]string{pod.csvHeader(), pod.csvRow(), later.csvRow()}
	if got := readReport(t, path); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
