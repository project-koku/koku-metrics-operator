//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package controller

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/crhchttp"
	"github.com/project-koku/koku-metrics-operator/internal/dirconfig"
	"github.com/project-koku/koku-metrics-operator/internal/packaging"
	"github.com/project-koku/koku-metrics-operator/internal/sources"
)

func writeTestPayload(t *testing.T, path string) {
	t.Helper()
	writeTestPayloadWithPadding(t, path, 0)
}

func writeTestPayloadWithPadding(t *testing.T, path string, padding int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create payload: %v", err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	manifest := []byte(`{"uuid":"test-manifest","files":["a.csv"]}`)
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(manifest))}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(manifest); err != nil {
		t.Fatalf("write tar body: %v", err)
	}
	if padding > 0 {
		extra := make([]byte, padding)
		if _, err := rand.Read(extra); err != nil {
			t.Fatalf("pad payload: %v", err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: "padding.bin", Mode: 0o600, Size: int64(len(extra))}); err != nil {
			t.Fatalf("write padding header: %v", err)
		}
		if _, err := tw.Write(extra); err != nil {
			t.Fatalf("write padding: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
}

func TestUploadFilesValidatesIngressURL(t *testing.T) {
	tests := []struct {
		name         string
		ingressPath  func(host string) string
		wantUploaded bool
		wantErrIn    string
	}{
		{
			name:         "default-style path reaches the api_url host",
			ingressPath:  func(string) string { return "/api/ingress/v1/upload" },
			wantUploaded: true,
		},
		{
			name:        "path that moves the host is refused before any request is sent",
			ingressPath: func(host string) string { return "@" + host + "/api/ingress/v1/upload" },
			wantErrIn:   "refusing to upload",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var apiHits, otherHits atomic.Int32
			var otherAuth atomic.Value
			// stands in for the legitimate api_url
			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				apiHits.Add(1)
				w.WriteHeader(http.StatusAccepted)
			}))
			defer api.Close()
			// stands in for a host the path tries to redirect the request to
			other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				otherHits.Add(1)
				otherAuth.Store(r.Header.Get("Authorization"))
				w.WriteHeader(http.StatusAccepted)
			}))
			defer other.Close()

			uploadDir := t.TempDir()
			const file = "payload.tar.gz"
			writeTestPayload(t, filepath.Join(uploadDir, file))

			dirCfg := &dirconfig.DirectoryConfig{}
			dirCfg.Upload.Path = uploadDir

			zero := int64(0)
			cr := &metricscfgv1beta1.MetricsConfig{}
			cr.Status.APIURL = api.URL
			cr.Status.Upload.IngressAPIPath = tt.ingressPath(strings.TrimPrefix(other.URL, "https://"))
			cr.Status.Upload.UploadWait = &zero
			cr.Status.Upload.UploadTimeout = new(metricscfgv1beta1.DefaultUploadTimeout)

			authConfig := &crhchttp.AuthConfig{
				Authentication:    metricscfgv1beta1.Token,
				BearerTokenString: "test-token",
				ValidateCert:      false,
			}

			goroutinesBefore := runtime.NumGoroutine()
			r := &MetricsConfigReconciler{}
			if err := r.uploadFiles(authConfig, cr, dirCfg, &packaging.FilePackager{DirCfg: dirCfg}, []string{file}); err != nil {
				t.Fatalf("uploadFiles returned error: %v", err)
			}

			if n := otherHits.Load(); n != 0 {
				t.Fatalf("the redirected host received %d request(s), authorization=%v", n, otherAuth.Load())
			}
			if tt.wantUploaded {
				if apiHits.Load() != 1 {
					t.Fatalf("expected 1 upload to api_url, got %d", apiHits.Load())
				}
				if cr.Status.Upload.UploadError != "" {
					t.Fatalf("unexpected upload error: %s", cr.Status.Upload.UploadError)
				}
				return
			}
			if apiHits.Load() != 0 {
				t.Fatalf("expected no request to be sent, api_url received %d", apiHits.Load())
			}
			if !strings.Contains(cr.Status.Upload.UploadError, tt.wantErrIn) {
				t.Fatalf("expected status error containing %q, got %q", tt.wantErrIn, cr.Status.Upload.UploadError)
			}
			if _, err := os.Stat(filepath.Join(uploadDir, file)); err != nil {
				t.Fatalf("payload must be kept for a later retry: %v", err)
			}
			// a refused upload must not leave a multipart writer goroutine (and its open file) behind
			deadline := time.Now().Add(2 * time.Second)
			for runtime.NumGoroutine() > goroutinesBefore && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if n := runtime.NumGoroutine(); n > goroutinesBefore {
				t.Fatalf("goroutines leaked by the refused upload: before=%d after=%d", goroutinesBefore, n)
			}
		})
	}
}

func TestUploadFilesTimeout(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		time.Sleep(3 * time.Second)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	dirCfg := &dirconfig.DirectoryConfig{}
	dirCfg.Upload.Path = t.TempDir()
	const file = "payload.tar.gz"
	path := filepath.Join(dirCfg.Upload.Path, file)
	writeTestPayload(t, path)

	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.APIURL = api.URL
	cr.Spec.Upload.UploadCycle = new(metricscfgv1beta1.DefaultUploadCycle)
	cr.Spec.Upload.UploadWait = new(int64)
	cr.Spec.Upload.UploadTimeout = new(int64(1))
	r := &MetricsConfigReconciler{}
	ReflectSpec(r, cr)
	auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
	if err := r.uploadFiles(auth, cr, dirCfg, &packaging.FilePackager{DirCfg: dirCfg}, []string{file}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cr.Status.Upload.UploadError, "timeout awaiting response headers") {
		t.Fatalf("expected header wait timeout, got %+v", cr.Status.Upload)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("timed-out upload must keep the archive for retry: %v", err)
	}

	if cr.Status.Upload.LastUploadAttemptTime.IsZero() {
		t.Fatal("timed-out upload must stamp last_upload_attempt_time")
	}
	if !cr.Status.Upload.LastSuccessfulUploadTime.IsZero() {
		t.Fatal("timed-out upload must not update last_successful_upload_time")
	}

	cr.Spec.Upload.UploadTimeout = nil
	ReflectSpec(r, cr)
	if timeout := cr.Status.Upload.UploadTimeout; timeout == nil || *timeout != metricscfgv1beta1.DefaultUploadTimeout {
		t.Fatalf("removing the timeout must restore the %d second default", metricscfgv1beta1.DefaultUploadTimeout)
	}
}

func TestUploadFilesSlowSendSucceedsWhenLongerThanUploadTimeout(t *testing.T) {
	// Acceptance: body send may exceed upload_timeout; a prompt 202 after
	// the last byte must still succeed. Client.Timeout would have failed this.
	// Loopback TCP buffers hide server-side backpressure, so delay writes
	// (~10ms/KiB * 256KiB ≈ 2.5s) to make send time exceed the 1s header wait.
	t.Cleanup(crhchttp.SetUploadWriteDelayForTest(10 * time.Millisecond))

	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		w.Header().Set("x-rh-insights-request-id", "slow-send")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	dirCfg := &dirconfig.DirectoryConfig{}
	dirCfg.Upload.Path = t.TempDir()
	const file = "payload.tar.gz"
	path := filepath.Join(dirCfg.Upload.Path, file)
	writeTestPayloadWithPadding(t, path, 256<<10)

	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.APIURL = api.URL
	cr.Spec.Upload.UploadCycle = new(metricscfgv1beta1.DefaultUploadCycle)
	cr.Spec.Upload.UploadWait = new(int64)
	cr.Spec.Upload.UploadTimeout = new(int64(1))
	ReflectSpec(&MetricsConfigReconciler{}, cr)

	r := &MetricsConfigReconciler{}
	auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
	if err := r.uploadFiles(auth, cr, dirCfg, &packaging.FilePackager{DirCfg: dirCfg}, []string{file}); err != nil {
		t.Fatal(err)
	}
	if cr.Status.Upload.UploadError != "" {
		t.Fatalf("slow send then 202 must succeed with upload_timeout=1s, got %s", cr.Status.Upload.UploadError)
	}
	if !strings.Contains(cr.Status.Upload.LastUploadStatus, "202") {
		t.Fatalf("expected 202, got %q", cr.Status.Upload.LastUploadStatus)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("successful upload must delete the archive, stat: %v", err)
	}
	if cr.Status.Upload.LastSuccessfulUploadTime.IsZero() {
		t.Fatal("successful slow send must stamp last_successful_upload_time")
	}
}

func TestUploadFilesStallTimeout(t *testing.T) {
	t.Cleanup(crhchttp.SetUploadStallTimeoutForTest(time.Second))
	t.Cleanup(crhchttp.SetUploadWriteBufferForTest(4 << 10))

	var hits atomic.Int32
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		buf := make([]byte, 64)
		_, _ = req.Body.Read(buf)
		time.Sleep(2 * time.Second)
		_, _ = io.Copy(io.Discard, req.Body)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	dirCfg := &dirconfig.DirectoryConfig{}
	dirCfg.Upload.Path = t.TempDir()
	const file = "payload.tar.gz"
	path := filepath.Join(dirCfg.Upload.Path, file)
	writeTestPayloadWithPadding(t, path, 256<<10)

	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.APIURL = api.URL
	cr.Spec.Upload.UploadCycle = new(metricscfgv1beta1.DefaultUploadCycle)
	cr.Spec.Upload.UploadWait = new(int64)
	// Header wait is long so a stall, not ResponseHeaderTimeout, is the failure.
	cr.Spec.Upload.UploadTimeout = new(int64(30))
	ReflectSpec(&MetricsConfigReconciler{}, cr)

	r := &MetricsConfigReconciler{}
	auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
	packager := &packaging.FilePackager{DirCfg: dirCfg}
	if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cr.Status.Upload.UploadError, "upload stalled") {
		t.Fatalf("expected stall error, got %+v", cr.Status.Upload)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stalled upload must keep the archive: %v", err)
	}
	if cr.Status.Upload.LastUploadAttemptTime.IsZero() {
		t.Fatal("stall must stamp last_upload_attempt_time")
	}
	if !cr.Status.Upload.LastSuccessfulUploadTime.IsZero() {
		t.Fatal("stall must not stamp last_successful_upload_time")
	}

	if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("stall must start a 5m cooldown, got %d POSTs", hits.Load())
	}
}

func newUploadCR(t *testing.T, apiURL string, timeoutSeconds int64) (*metricscfgv1beta1.MetricsConfig, *dirconfig.DirectoryConfig, string, string) {
	t.Helper()
	dirCfg := &dirconfig.DirectoryConfig{}
	dirCfg.Upload.Path = t.TempDir()
	const file = "payload.tar.gz"
	path := filepath.Join(dirCfg.Upload.Path, file)
	writeTestPayload(t, path)

	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.APIURL = apiURL
	cr.Spec.Upload.UploadCycle = new(metricscfgv1beta1.DefaultUploadCycle)
	cr.Spec.Upload.UploadWait = new(int64)
	if timeoutSeconds > 0 {
		cr.Spec.Upload.UploadTimeout = new(timeoutSeconds)
	}
	ReflectSpec(&MetricsConfigReconciler{}, cr)
	return cr, dirCfg, file, path
}

func TestUploadFilesDefaultTimeoutAcceptsResponseSlowerThanThirtySeconds(t *testing.T) {
	// Proves the default client timeout is no longer 30s: a handler that
	// answers after 31s must succeed with the 180s default and delete the archive.
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		time.Sleep(31 * time.Second)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()

	if metricscfgv1beta1.DefaultUploadTimeout != 180 {
		t.Fatalf("DefaultUploadTimeout must be 180, got %d", metricscfgv1beta1.DefaultUploadTimeout)
	}
	cr, dirCfg, file, path := newUploadCR(t, api.URL, 0)
	if timeout := cr.Status.Upload.UploadTimeout; timeout == nil || *timeout != 180 {
		t.Fatalf("expected default timeout of 180s, got %v", timeout)
	}
	r := &MetricsConfigReconciler{}
	if err := r.uploadFiles(&crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}, cr, dirCfg, &packaging.FilePackager{DirCfg: dirCfg}, []string{file}); err != nil {
		t.Fatal(err)
	}
	if cr.Status.Upload.UploadError != "" {
		t.Fatalf("default 180s timeout must accept a 31s 202, got %s", cr.Status.Upload.UploadError)
	}
	if !strings.Contains(cr.Status.Upload.LastUploadStatus, "202") {
		t.Fatalf("expected 202, got %q", cr.Status.Upload.LastUploadStatus)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("successful upload must delete the archive, stat: %v", err)
	}
	if cr.Status.Upload.LastSuccessfulUploadTime.IsZero() || cr.Status.Upload.LastUploadAttemptTime.IsZero() {
		t.Fatal("successful upload must stamp both last attempt and last success")
	}
	if !cr.Status.Upload.LastSuccessfulUploadTime.Equal(&cr.Status.Upload.LastUploadAttemptTime) {
		t.Fatal("successful upload must stamp attempt and success with the same time so cooldown does not apply")
	}
}

func TestUploadFilesRetryCooldown(t *testing.T) {
	t.Run("timeout then status-watch requeue then 5m retry", func(t *testing.T) {
		var hits atomic.Int32
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			_, _ = io.Copy(io.Discard, req.Body)
			time.Sleep(3 * time.Second)
			w.WriteHeader(http.StatusAccepted)
		}))
		defer api.Close()

		cr, dirCfg, file, path := newUploadCR(t, api.URL, 1)
		auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
		packager := &packaging.FilePackager{DirCfg: dirCfg}
		r := &MetricsConfigReconciler{}
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 POST, got %d", hits.Load())
		}
		if !strings.Contains(cr.Status.Upload.UploadError, "timeout awaiting response headers") {
			t.Fatalf("expected header wait timeout, got %+v", cr.Status.Upload)
		}
		if cr.Status.Upload.LastUploadAttemptTime.IsZero() {
			t.Fatal("timeout must stamp last_upload_attempt_time")
		}
		if !cr.Status.Upload.LastSuccessfulUploadTime.IsZero() {
			t.Fatal("timeout must not stamp last_successful_upload_time")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("timeout must keep the archive: %v", err)
		}

		// Simulate the Status().Update watch requeue: call uploadFiles immediately.
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("cooldown must skip the immediate retry, got %d POSTs", hits.Load())
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("cooldown must keep the archive: %v", err)
		}

		attempted := cr.Status.Upload.LastUploadAttemptTime.Time
		now = func() time.Time { return attempted.Add(uploadRetryCooldown) }
		t.Cleanup(func() { now = time.Now })

		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 2 {
			t.Fatalf("after 5 minutes the archive must be POSTed again, got %d", hits.Load())
		}
	})

	t.Run("409 keeps archive and cools down until wait elapses", func(t *testing.T) {
		var hits atomic.Int32
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			_, _ = io.Copy(io.Discard, req.Body)
			w.Header().Set("x-rh-insights-request-id", "req-409")
			w.WriteHeader(http.StatusConflict)
		}))
		defer api.Close()

		cr, dirCfg, file, path := newUploadCR(t, api.URL, 0)
		auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
		packager := &packaging.FilePackager{DirCfg: dirCfg}
		r := &MetricsConfigReconciler{}
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 POST, got %d", hits.Load())
		}
		if !strings.Contains(cr.Status.Upload.LastUploadStatus, "409") {
			t.Fatalf("expected 409 status, got %+v", cr.Status.Upload)
		}
		if !strings.Contains(cr.Status.Upload.UploadError, "assembly still in progress") {
			t.Fatalf("expected in-progress error, got %+v", cr.Status.Upload)
		}
		if cr.Status.Upload.LastUploadAttemptTime.IsZero() {
			t.Fatal("409 must stamp last_upload_attempt_time")
		}
		if !cr.Status.Upload.LastSuccessfulUploadTime.IsZero() {
			t.Fatal("409 must not stamp last_successful_upload_time")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("409 must keep the archive: %v", err)
		}

		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("409 must start a cooldown, got %d POSTs", hits.Load())
		}

		attempted := cr.Status.Upload.LastUploadAttemptTime.Time
		now = func() time.Time { return attempted.Add(uploadRetryCooldown) }
		t.Cleanup(func() { now = time.Now })

		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 2 {
			t.Fatalf("after 5 minutes the archive must be POSTed again, got %d", hits.Load())
		}
	})

	t.Run("409 Retry-After is preferred over the 5m default", func(t *testing.T) {
		var hits atomic.Int32
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			_, _ = io.Copy(io.Discard, req.Body)
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusConflict)
		}))
		defer api.Close()

		cr, dirCfg, file, path := newUploadCR(t, api.URL, 0)
		auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
		packager := &packaging.FilePackager{DirCfg: dirCfg}
		r := &MetricsConfigReconciler{}
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 POST, got %d", hits.Load())
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("409 must keep the archive: %v", err)
		}
		if crhchttp.ConflictRetryAfter(cr.Status.Upload.UploadError) != 2*time.Second {
			t.Fatalf("expected retry-after=2s in upload error, got %q", cr.Status.Upload.UploadError)
		}

		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("Retry-After must block the immediate Status().Update requeue, got %d POSTs", hits.Load())
		}

		attempted := cr.Status.Upload.LastUploadAttemptTime.Time
		now = func() time.Time { return attempted.Add(2 * time.Second) }
		t.Cleanup(func() { now = time.Now })

		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 2 {
			t.Fatalf("after Retry-After the archive must be POSTed again, got %d", hits.Load())
		}
	})

	t.Run("non-timeout 500 also respects 5m cooldown", func(t *testing.T) {
		var hits atomic.Int32
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			_, _ = io.Copy(io.Discard, req.Body)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer api.Close()

		cr, dirCfg, file, path := newUploadCR(t, api.URL, 0)
		auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
		packager := &packaging.FilePackager{DirCfg: dirCfg}
		r := &MetricsConfigReconciler{}
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 POST, got %d", hits.Load())
		}
		if cr.Status.Upload.UploadError == "" {
			t.Fatal("expected 500 to be recorded as an upload error")
		}
		if cr.Status.Upload.LastUploadAttemptTime.IsZero() {
			t.Fatal("500 must stamp last_upload_attempt_time")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("500 must keep the archive: %v", err)
		}

		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("500 must start a 5m cooldown, got %d POSTs", hits.Load())
		}
	})

	t.Run("non-202 2xx keeps the archive and cools down", func(t *testing.T) {
		var hits atomic.Int32
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			_, _ = io.Copy(io.Discard, req.Body)
			w.WriteHeader(http.StatusOK)
		}))
		defer api.Close()

		cr, dirCfg, file, path := newUploadCR(t, api.URL, 0)
		auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
		packager := &packaging.FilePackager{DirCfg: dirCfg}
		r := &MetricsConfigReconciler{}
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 POST, got %d", hits.Load())
		}
		if !strings.Contains(cr.Status.Upload.UploadError, "unexpected upload status") {
			t.Fatalf("expected unexpected status error, got %+v", cr.Status.Upload)
		}
		if !cr.Status.Upload.LastSuccessfulUploadTime.IsZero() {
			t.Fatal("non-202 must not stamp last_successful_upload_time")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("non-202 must keep the archive: %v", err)
		}
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("non-202 must start a cooldown, got %d POSTs", hits.Load())
		}
	})

	t.Run("202 deletes the archive and does not block the next cycle", func(t *testing.T) {
		var hits atomic.Int32
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			_, _ = io.Copy(io.Discard, req.Body)
			w.WriteHeader(http.StatusAccepted)
		}))
		defer api.Close()

		cr, dirCfg, file, path := newUploadCR(t, api.URL, 0)
		auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.ServiceAccount}
		packager := &packaging.FilePackager{DirCfg: dirCfg}
		r := &MetricsConfigReconciler{}
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{file}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 1 {
			t.Fatalf("expected 1 POST, got %d", hits.Load())
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("202 must delete the archive, stat: %v", err)
		}
		if cr.Status.Upload.LastSuccessfulUploadTime.IsZero() {
			t.Fatal("202 must stamp last_successful_upload_time")
		}
		if uploadInCooldown(cr) {
			t.Fatal("202 must not start a cooldown")
		}

		next := "payload-2.tar.gz"
		nextPath := filepath.Join(dirCfg.Upload.Path, next)
		writeTestPayload(t, nextPath)
		if err := r.uploadFiles(auth, cr, dirCfg, packager, []string{next}); err != nil {
			t.Fatal(err)
		}
		if hits.Load() != 2 {
			t.Fatalf("a later 202 cycle must POST immediately, got %d", hits.Load())
		}
		if _, err := os.Stat(nextPath); !os.IsNotExist(err) {
			t.Fatalf("second 202 must delete the archive, stat: %v", err)
		}
	})
}

func TestFilesToUploadHonorsCooldown(t *testing.T) {
	dirCfg := &dirconfig.DirectoryConfig{}
	dirCfg.Upload.Path = t.TempDir()
	writeTestPayload(t, filepath.Join(dirCfg.Upload.Path, "payload.tar.gz"))

	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Status.Upload.UploadCycle = new(metricscfgv1beta1.DefaultUploadCycle)
	cr.Status.Upload.LastUploadAttemptTime = metav1.Now()

	files, err := filesToUpload(cr, dirCfg)
	if err != nil {
		t.Fatal(err)
	}
	if files != nil {
		t.Fatalf("filesToUpload must skip during cooldown, got %v", files)
	}

	cr.Status.Upload.LastUploadAttemptTime = metav1.NewTime(now().Add(-uploadRetryCooldown))
	files, err = filesToUpload(cr, dirCfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("filesToUpload must return the archive after 5 minutes, got %v", files)
	}
}

func TestUploadInCooldown(t *testing.T) {
	t.Cleanup(func() { now = time.Now })
	frozen := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return frozen }

	t.Run("no prior attempt", func(t *testing.T) {
		if uploadInCooldown(&metricscfgv1beta1.MetricsConfig{}) {
			t.Fatal("expected no cooldown")
		}
	})
	t.Run("successful attempt", func(t *testing.T) {
		cr := &metricscfgv1beta1.MetricsConfig{}
		stamp := metav1.NewTime(frozen.Add(-time.Minute))
		cr.Status.Upload.LastUploadAttemptTime = stamp
		cr.Status.Upload.LastSuccessfulUploadTime = stamp
		if uploadInCooldown(cr) {
			t.Fatal("202 must not start a cooldown")
		}
	})
	t.Run("failed attempt within 5m", func(t *testing.T) {
		cr := &metricscfgv1beta1.MetricsConfig{}
		cr.Status.Upload.LastUploadAttemptTime = metav1.NewTime(frozen.Add(-time.Minute))
		if !uploadInCooldown(cr) {
			t.Fatal("expected cooldown")
		}
	})
	t.Run("failed attempt exactly 5m ago", func(t *testing.T) {
		cr := &metricscfgv1beta1.MetricsConfig{}
		cr.Status.Upload.LastUploadAttemptTime = metav1.NewTime(frozen.Add(-uploadRetryCooldown))
		if uploadInCooldown(cr) {
			t.Fatal("cooldown ends at 5 minutes")
		}
	})
	t.Run("prior success then recent failure", func(t *testing.T) {
		cr := &metricscfgv1beta1.MetricsConfig{}
		cr.Status.Upload.LastSuccessfulUploadTime = metav1.NewTime(frozen.Add(-time.Hour))
		cr.Status.Upload.LastUploadAttemptTime = metav1.NewTime(frozen.Add(-time.Minute))
		if !uploadInCooldown(cr) {
			t.Fatal("expected cooldown after a later failed POST")
		}
	})
	t.Run("409 Retry-After still cooling down", func(t *testing.T) {
		cr := &metricscfgv1beta1.MetricsConfig{}
		cr.Status.Upload.LastUploadAttemptTime = metav1.NewTime(frozen.Add(-30 * time.Second))
		cr.Status.Upload.LastUploadStatus = "409 Conflict"
		cr.Status.Upload.UploadError = "upload conflict: assembly still in progress (HTTP 409); retry-after=60s"
		if !uploadInCooldown(cr) {
			t.Fatal("expected cooldown until Retry-After elapses")
		}
	})
	t.Run("409 Retry-After elapsed", func(t *testing.T) {
		cr := &metricscfgv1beta1.MetricsConfig{}
		cr.Status.Upload.LastUploadAttemptTime = metav1.NewTime(frozen.Add(-60 * time.Second))
		cr.Status.Upload.LastUploadStatus = "409 Conflict"
		cr.Status.Upload.UploadError = "upload conflict: assembly still in progress (HTTP 409); retry-after=60s"
		if uploadInCooldown(cr) {
			t.Fatal("cooldown ends when Retry-After elapses")
		}
	})
	t.Run("same-second 202 then 409 still cools down", func(t *testing.T) {
		stamp := metav1.NewTime(frozen)
		cr := &metricscfgv1beta1.MetricsConfig{}
		cr.Status.Upload.LastSuccessfulUploadTime = stamp
		cr.Status.Upload.LastUploadAttemptTime = stamp
		cr.Status.Upload.LastUploadStatus = "409 Conflict"
		cr.Status.Upload.UploadError = "upload conflict: assembly still in progress (HTTP 409)"
		if !uploadInCooldown(cr) {
			t.Fatal("a 409 in the same second as a 202 must not look like success")
		}
	})
	t.Run("non-409 error text cannot set Retry-After", func(t *testing.T) {
		cr := &metricscfgv1beta1.MetricsConfig{}
		cr.Status.Upload.LastUploadAttemptTime = metav1.NewTime(frozen.Add(-30 * time.Second))
		cr.Status.Upload.LastUploadStatus = "500 Internal Server Error"
		cr.Status.Upload.UploadError = "status: 500 | error response: retry-after=1s"
		if !uploadInCooldown(cr) {
			t.Fatal("500 body retry-after must not replace the 5-minute cooldown")
		}
	})
}

func TestUploadFilesValidatesIngressURLBeforeWaiting(t *testing.T) {
	uploadDir := t.TempDir()
	const file = "payload.tar.gz"
	writeTestPayload(t, filepath.Join(uploadDir, file))
	dirCfg := &dirconfig.DirectoryConfig{}
	dirCfg.Upload.Path = uploadDir

	wait := int64(30)
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Status.APIURL = "https://console.redhat.com"
	cr.Status.Upload.IngressAPIPath = "@evil.example/api/ingress/v1/upload"
	cr.Status.Upload.UploadWait = &wait

	start := time.Now()
	r := &MetricsConfigReconciler{}
	if err := r.uploadFiles(&crhchttp.AuthConfig{Authentication: metricscfgv1beta1.Token}, cr, dirCfg, &packaging.FilePackager{DirCfg: dirCfg}, []string{file}); err != nil {
		t.Fatalf("uploadFiles returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("an invalid ingress URL must be refused before the upload_wait pause, took %s", elapsed)
	}
	if !strings.Contains(cr.Status.Upload.UploadError, "refusing to upload") {
		t.Fatalf("expected a refusal in the status, got %q", cr.Status.Upload.UploadError)
	}
}

func TestReflectSpecBoundsUploadTimeout(t *testing.T) {
	for _, tc := range []struct{ seconds, want int64 }{
		{0, 180},
		{1, 1},
		{180, 180},
		{600, 600},
		{1200, 1200},
		{1201, 1200},
	} {
		cr := &metricscfgv1beta1.MetricsConfig{}
		cr.Spec.Upload.UploadCycle = new(metricscfgv1beta1.DefaultUploadCycle)
		cr.Spec.Upload.UploadTimeout = new(tc.seconds)
		ReflectSpec(&MetricsConfigReconciler{}, cr)

		if got := cr.Status.Upload.UploadTimeout; got == nil || *got != tc.want {
			t.Errorf("expected effective timeout of %d seconds for upload_timeout=%d", tc.want, tc.seconds)
		}
		if *cr.Spec.Upload.UploadTimeout != tc.seconds {
			t.Error("reflecting the timeout changed the spec")
		}
	}

	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.Upload.UploadCycle = new(metricscfgv1beta1.DefaultUploadCycle)
	ReflectSpec(&MetricsConfigReconciler{}, cr)
	if got := cr.Status.Upload.UploadTimeout; got == nil || *got != metricscfgv1beta1.DefaultUploadTimeout {
		t.Fatalf("omitted upload_timeout must default to %d, got %v", metricscfgv1beta1.DefaultUploadTimeout, got)
	}
}

func TestReflectSpecCapsRetainedUploadWait(t *testing.T) {
	retained := int64(3600)
	cycle := int64(360)
	toggle, validate, skipTLS := true, true, false
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.Upload.UploadCycle = &cycle
	cr.Spec.Upload.UploadToggle = &toggle
	cr.Spec.Upload.ValidateCert = &validate
	cr.Spec.PrometheusConfig.SkipTLSVerification = &skipTLS
	cr.Status.Upload.UploadWait = &retained

	ReflectSpec(&MetricsConfigReconciler{}, cr)

	if got := *cr.Status.Upload.UploadWait; got != maxUploadWait {
		t.Fatalf("retained status upload_wait = %d, want %d", got, maxUploadWait)
	}
	if retained != 3600 {
		t.Fatalf("the original value must not be mutated, got %d", retained)
	}
}

func TestValidateCredentialsRetriesAfterSourcesPathChange(t *testing.T) {
	var hits atomic.Int32
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"meta":{"count":0},"data":[]}`))
	}))
	defer api.Close()

	previousValidation = nil
	defer func() { previousValidation = nil }()

	handler := &sources.SourceHandler{
		APIURL: api.URL,
		Auth: &crhchttp.AuthConfig{
			Authentication:    metricscfgv1beta1.Basic,
			BasicAuthUser:     "user",
			BasicAuthPassword: "pass",
		},
		Spec: metricscfgv1beta1.CloudDotRedHatSourceStatus{SourcesAPIPath: "@other.example/api/sources/v1.0/"},
	}
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.Authentication.AuthType = metricscfgv1beta1.Basic
	r := &MetricsConfigReconciler{}

	// non-401 errors are not surfaced by validateCredentials, but are cached in previousValidation
	_ = r.validateCredentials(context.Background(), handler, cr, 1440)
	if previousValidation.err == nil || !strings.Contains(previousValidation.err.Error(), "refusing request") {
		t.Fatalf("expected the malicious sources_path to be refused, got %v", previousValidation.err)
	}
	if hits.Load() != 0 {
		t.Fatalf("no request may be sent for a refused URL, got %d", hits.Load())
	}

	handler.Spec.SourcesAPIPath = "/api/sources/v1.0/"
	if err := r.validateCredentials(context.Background(), handler, cr, 1440); err != nil {
		t.Fatalf("corrected sources_path must not be blocked by the cached refusal: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected validation to be retried against the api, got %d request(s)", hits.Load())
	}
}

func TestValidateCredentialsRetriesAfterAPIURLChange(t *testing.T) {
	var hits atomic.Int32
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"meta":{"count":0},"data":[]}`))
	}))
	defer api.Close()

	previousValidation = nil
	defer func() { previousValidation = nil }()

	// api_url is one character short and sources_path starts with it, so both
	// configurations concatenate to the same URL but only the second keeps the host
	last := len(api.URL) - 1
	handler := &sources.SourceHandler{
		APIURL: api.URL[:last],
		Auth: &crhchttp.AuthConfig{
			Authentication:    metricscfgv1beta1.Basic,
			BasicAuthUser:     "user",
			BasicAuthPassword: "pass",
		},
		Spec: metricscfgv1beta1.CloudDotRedHatSourceStatus{SourcesAPIPath: api.URL[last:] + "/api/sources/v1.0/"},
	}
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Spec.Authentication.AuthType = metricscfgv1beta1.Basic
	r := &MetricsConfigReconciler{}

	_ = r.validateCredentials(context.Background(), handler, cr, 1440)
	if previousValidation.err == nil || !strings.Contains(previousValidation.err.Error(), "refusing request") {
		t.Fatalf("expected the first configuration to be refused, got %v", previousValidation.err)
	}

	handler.APIURL = api.URL
	handler.Spec.SourcesAPIPath = "/api/sources/v1.0/"
	if err := r.validateCredentials(context.Background(), handler, cr, 1440); err != nil {
		t.Fatalf("corrected api_url must not be blocked by the cached refusal: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected validation to be retried against the api, got %d request(s)", hits.Load())
	}
}
