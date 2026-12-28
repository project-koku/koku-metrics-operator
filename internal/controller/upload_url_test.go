//
// Copyright 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package controller

import (
	"archive/tar"
	"compress/gzip"
	"context"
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

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/crhchttp"
	"github.com/project-koku/koku-metrics-operator/internal/dirconfig"
	"github.com/project-koku/koku-metrics-operator/internal/packaging"
	"github.com/project-koku/koku-metrics-operator/internal/sources"
)

func writeTestPayload(t testing.TB, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create payload: %v", err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	manifest := []byte(`{"uuid":"test-manifest","cluster_id":"` + clusterID + `","files":["a.csv"]}`)
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(manifest))}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(manifest); err != nil {
		t.Fatalf("write tar body: %v", err)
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
			if err := r.uploadFiles(authConfig, cr, dirCfg, &packaging.FilePackager{DirCfg: dirCfg}, []string{file}, nil); err != nil {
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

func TestUploadContinuesAfterRejectedPayload(t *testing.T) {
	var attempts atomic.Int32
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer api.Close()
	dir := &dirconfig.DirectoryConfig{}
	dir.Upload.Path = t.TempDir()
	files := []string{"first.tar.gz", "second.tar.gz"}
	for _, name := range files {
		writeTestPayload(t, filepath.Join(dir.Upload.Path, name))
	}
	cr := &metricscfgv1beta1.MetricsConfig{}
	cr.Status.APIURL = api.URL
	cr.Status.Upload.UploadWait = new(int64)
	cr.Status.Upload.UploadTimeout = new(metricscfgv1beta1.DefaultUploadTimeout)
	auth := &crhchttp.AuthConfig{Authentication: metricscfgv1beta1.Token}
	r := &MetricsConfigReconciler{}
	if err := r.uploadFiles(auth, cr, dir, &packaging.FilePackager{DirCfg: dir}, files, nil); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 2 || !strings.Contains(cr.Status.Upload.UploadError, files[0]) || !strings.Contains(cr.Status.Upload.UploadError, "400") {
		t.Fatalf("attempts=%d error=%q", attempts.Load(), cr.Status.Upload.UploadError)
	}
	if _, err := os.Stat(filepath.Join(dir.Upload.Path, files[0])); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir.Upload.Path, files[1])); !os.IsNotExist(err) {
		t.Fatal("accepted payload was not removed")
	}
}

func TestUploadFilesTimeout(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		select {
		case <-req.Context().Done():
		case <-time.After(5 * time.Second):
			w.WriteHeader(http.StatusAccepted)
		}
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
	if err := r.uploadFiles(auth, cr, dirCfg, &packaging.FilePackager{DirCfg: dirCfg}, []string{file}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cr.Status.Upload.UploadError, "deadline exceeded") {
		t.Fatalf("expected upload timeout, got %+v", cr.Status.Upload)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("timed-out upload must keep the archive for retry: %v", err)
	}

	cr.Spec.Upload.UploadTimeout = nil
	ReflectSpec(r, cr)
	if timeout := cr.Status.Upload.UploadTimeout; timeout == nil || *timeout != 30 {
		t.Fatal("removing the timeout must restore the 30 second default")
	}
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
	if err := r.uploadFiles(&crhchttp.AuthConfig{Authentication: metricscfgv1beta1.Token}, cr, dirCfg, &packaging.FilePackager{DirCfg: dirCfg}, []string{file}, nil); err != nil {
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
		{0, 30},
		{1, 1},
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
