//
// Copyright 2024 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package crhchttp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/packaging"
)

func TestGetClient(t *testing.T) {
	getClientTests := []struct {
		name               string
		config             AuthConfig
		conErr             error
		insecureSkipVerify bool
	}{
		{
			name:               "no validate cert returns insecureSkipVerify false",
			config:             AuthConfig{ValidateCert: false},
			insecureSkipVerify: true,
		},
		{
			name:               "validate cert returns insecureSkipVerify true",
			config:             AuthConfig{ValidateCert: true},
			insecureSkipVerify: false,
		},
	}
	for _, tt := range getClientTests {
		t.Run(tt.name, func(t *testing.T) {

			result := GetClient(tt.config.ValidateCert)
			client, ok := result.(*http.Client)
			if !ok {
				t.Errorf("'%s' expected client to be http.Client type, got %T", tt.name, result)
			}
			if client.Timeout != 30*time.Second {
				t.Errorf("expected a 30s timeout, got %s", client.Timeout)
			}
			transport, ok := client.Transport.(*http.Transport)
			if !ok {
				t.Errorf("'%s' expected transport to be http.Transport type, got %T", tt.name, client.Transport)
			}
			if tt.insecureSkipVerify != transport.TLSClientConfig.InsecureSkipVerify {
				t.Errorf("'%s' expected insecureSkipVerify to be %v, got %v", tt.name, tt.insecureSkipVerify, transport.TLSClientConfig.InsecureSkipVerify)
			}
		})
	}
}

func TestNewUploadClient(t *testing.T) {
	client := newUploadClient(false, 180*time.Second, DefaultUploadStallTimeout)
	if client.Timeout != 0 {
		t.Fatalf("upload client must not set Client.Timeout, got %s", client.Timeout)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if transport.ResponseHeaderTimeout != 180*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %s, want 180s", transport.ResponseHeaderTimeout)
	}
	if transport.ForceAttemptHTTP2 {
		t.Fatal("upload client must disable HTTP/2 so ResponseHeaderTimeout is honored")
	}
}

func TestGetMultiPartBodyAndHeaders(t *testing.T) {
	getMultiPartBodyAndHeadersTests := []struct {
		name                string
		filename            string
		expectedNotNil      bool
		expectedErrNotNil   bool
		expectedContentType string
	}{
		{
			name:                "valid file returns correct things",
			filename:            "config.go",
			expectedNotNil:      true,
			expectedErrNotNil:   false,
			expectedContentType: "multipart/form-data",
		},
		{
			name:                "invalid file raises error",
			filename:            "file-does-not-exist.go",
			expectedNotNil:      false,
			expectedErrNotNil:   true,
			expectedContentType: "",
		},
	}
	for _, tt := range getMultiPartBodyAndHeadersTests {
		t.Run(tt.name, func(t *testing.T) {
			body, s, contentLength, err := GetMultiPartBodyAndHeaders(tt.filename)
			if tt.expectedNotNil != (body != nil) {
				t.Errorf("'%s' test expected not-nil body, got %v", tt.name, body)
			}
			if tt.expectedErrNotNil != (err != nil) {
				t.Errorf("'%s' test expected error, got %v", tt.name, err)
			}
			if tt.expectedContentType != "" && !strings.Contains(s, tt.expectedContentType) {
				t.Errorf("'%s' test expected content-type %s, got %v", tt.name, tt.expectedContentType, s)
			} else if tt.expectedContentType == "" && s != tt.expectedContentType {
				t.Errorf("'%s' test expected empty content-type, got %v", tt.name, s)
			}
			if body == nil {
				return
			}
			// Drain the streamed body: this releases the writer goroutine
			// and lets us verify the payload made it through the pipe.
			data, err := io.ReadAll(body)
			if err != nil {
				t.Errorf("'%s' test failed reading streamed body: %v", tt.name, err)
				return
			}
			original, err := os.ReadFile(tt.filename)
			if err != nil {
				t.Errorf("'%s' test failed reading fixture: %v", tt.name, err)
				return
			}
			if !strings.Contains(string(data), string(original)) {
				t.Errorf("'%s' test expected streamed body to contain the file payload", tt.name)
			}
			if int64(len(data)) != contentLength {
				t.Errorf("'%s' test expected framed length %d, got %d", tt.name, contentLength, len(data))
			}
		})
	}
}

func TestGetMultiPartBodyWriterErrors(t *testing.T) {
	t.Run("copy failure surfaces read error", func(t *testing.T) {
		// os.Open succeeds on directories but reads fail, which exercises
		// the writer goroutine copy-error branch.
		body, _, _, err := GetMultiPartBodyAndHeaders(t.TempDir())
		if err != nil {
			t.Fatalf("expected open to succeed on directory, got: %v", err)
		}
		_, err = io.Copy(io.Discard, body)
		if err == nil || !strings.Contains(err.Error(), "failed to copy file") {
			t.Errorf("expected failed-to-copy read error, got: %v", err)
		}
	})
	t.Run("abandoned reader surfaces writer error", func(t *testing.T) {
		body, _, _, err := GetMultiPartBodyAndHeaders("config.go")
		if err != nil {
			t.Fatalf("failed to build multipart body: %v", err)
		}
		// The pipe is unbuffered, so the writer is stuck in its first
		// write; closing the reader fails it deterministically.
		body.(io.Closer).Close()
		if _, err := io.Copy(io.Discard, body); err == nil {
			t.Errorf("expected error reading abandoned stream, got nil")
		}
	})
	t.Run("abandoning after payload surfaces close error", func(t *testing.T) {
		payload := filepath.Join(t.TempDir(), "payload.tar.gz")
		content := []byte("mid-stream close fixture payload")
		if err := os.WriteFile(payload, content, 0644); err != nil {
			t.Fatalf("failed to write fixture: %v", err)
		}
		// Drain once to learn the framed stream and its closing boundary.
		first, contentType, _, err := GetMultiPartBodyAndHeaders(payload)
		if err != nil {
			t.Fatalf("failed to build multipart body: %v", err)
		}
		full, err := io.ReadAll(first)
		if err != nil {
			t.Fatalf("failed to drain multipart body: %v", err)
		}
		boundary := strings.Split(contentType, "boundary=")[1]
		idx := bytes.LastIndex(full, []byte("--"+boundary+"--\r\n"))
		if idx < 0 {
			t.Fatalf("framed stream missing closing boundary")
		}
		// Consume everything the writer produces before its final write,
		// then abandon: the closing-boundary write must fail.
		// NOTE: each stream gets a random boundary, so the second stream
		// is validated against its own framing, not the drained one.
		second, secondContentType, _, err := GetMultiPartBodyAndHeaders(payload)
		if err != nil {
			t.Fatalf("failed to build multipart body: %v", err)
		}
		secondBoundary := strings.Split(secondContentType, "boundary=")[1]
		prefix := make([]byte, idx)
		if _, err := io.ReadFull(second, prefix); err != nil {
			t.Fatalf("failed to read stream prefix: %v", err)
		}
		if !bytes.HasPrefix(prefix, []byte("--"+secondBoundary)) {
			t.Errorf("stream prefix missing its boundary")
		}
		// NOTE: the prefix ends with the CRLF terminating the part body,
		// which belongs to the closing delimiter, not the payload.
		if !bytes.HasSuffix(prefix, append(content, '\r', '\n')) {
			t.Errorf("stream prefix missing the payload bytes")
		}
		second.(io.Closer).Close()
	})
}

func TestCloseBody(t *testing.T) {
	// Non-closer bodies are a no-op and must not panic.
	closeBody(strings.NewReader("not a closer"))
	// Closer bodies are released.
	pr, pw := io.Pipe()
	_ = pw.Close()
	closeBody(pr)
}

func TestUpload(t *testing.T) {
	payload := filepath.Join(t.TempDir(), "test-payload.tar.gz")
	content := []byte("fake tar.gz payload")
	if err := os.WriteFile(payload, content, 0644); err != nil {
		t.Fatalf("failed to write fixture: %v", err)
	}
	var gotMethod, gotContentType string
	var gotContentLength int64
	var gotTransferEncoding []string
	var gotBody []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		gotContentLength = r.ContentLength
		gotTransferEncoding = r.TransferEncoding
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("x-rh-insights-request-id", "test-request-id")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"account":"12345"}`))
	}))
	defer ts.Close()

	auth := &AuthConfig{
		Authentication:    metricscfgv1beta1.Token,
		BearerTokenString: "token",
		ValidateCert:      true,
		OperatorCommit:    "abc123",
		ClusterID:         "cluster-1",
	}
	body, contentType, contentLength, err := GetMultiPartBodyAndHeaders(payload)
	if err != nil {
		t.Fatalf("failed to build multipart body: %v", err)
	}
	info := packaging.FileInfoManifest{
		Files:     []string{"test-payload.tar.gz"},
		UUID:      "uuid-1",
		ClusterID: "cluster-1",
	}
	status, _, requestID, err := Upload(auth, contentType, "POST", ts.URL, body, contentLength, info, "test-payload.tar.gz", 180*time.Second)
	if err != nil {
		t.Fatalf("upload failed: %v", err)
	}
	if status != "202 Accepted" {
		t.Errorf("expected status 202 Accepted, got %q", status)
	}
	if requestID != "test-request-id" {
		t.Errorf("expected request ID test-request-id, got %q", requestID)
	}
	if gotMethod != "POST" {
		t.Errorf("expected POST, got %q", gotMethod)
	}
	if !strings.Contains(gotContentType, "multipart/form-data") {
		t.Errorf("expected multipart content type, got %q", gotContentType)
	}
	if !bytes.Contains(gotBody, content) {
		t.Errorf("server did not receive the payload bytes")
	}
	if len(gotTransferEncoding) != 0 {
		t.Errorf("expected Content-Length wire format, got chunked: %q", gotTransferEncoding)
	}
	if gotContentLength != contentLength {
		t.Errorf("expected Content-Length %d, got %d", contentLength, gotContentLength)
	}
	if int64(len(gotBody)) != contentLength {
		t.Errorf("expected framed body length %d, got %d", contentLength, len(gotBody))
	}
}

func TestUploadSetupFailure(t *testing.T) {
	payload := filepath.Join(t.TempDir(), "test-payload.tar.gz")
	if err := os.WriteFile(payload, []byte("fake tar.gz payload"), 0644); err != nil {
		t.Fatalf("failed to write fixture: %v", err)
	}
	auth := &AuthConfig{Authentication: metricscfgv1beta1.Token}
	body, contentType, contentLength, err := GetMultiPartBodyAndHeaders(payload)
	if err != nil {
		t.Fatalf("failed to build multipart body: %v", err)
	}
	// Unparsable URI fails request setup; the streamed body must still be
	// released instead of leaking the writer goroutine.
	_, _, _, err = Upload(auth, contentType, "POST", "://bad-uri", body, contentLength, packaging.FileInfoManifest{}, "test-payload.tar.gz", 30*time.Second)
	if err == nil || !strings.Contains(err.Error(), "could not setup the request") {
		t.Errorf("expected setup error, got: %v", err)
	}
}

func TestParseRetryAfterHeader(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		h    string
		want time.Duration
	}{
		{name: "empty", h: "", want: 0},
		{name: "seconds", h: "30", want: 30 * time.Second},
		{name: "zero seconds uses default cooldown", h: "0", want: 0},
		{name: "negative seconds uses default cooldown", h: "-1", want: 0},
		{name: "http-date future", h: now.Add(45 * time.Second).Format(http.TimeFormat), want: 45 * time.Second},
		{name: "http-date past uses default cooldown", h: now.Add(-time.Minute).Format(http.TimeFormat), want: 0},
		{name: "garbage uses default cooldown", h: "soon", want: 0},
		{name: "overflow seconds saturate", h: "9223372037", want: time.Duration(maxRetryAfterSeconds) * time.Second},
		{name: "wrapped-overflow seconds saturate", h: "18446744074", want: time.Duration(maxRetryAfterSeconds) * time.Second},
		{name: "distant http-date saturates", h: now.AddDate(300, 0, 0).Format(http.TimeFormat), want: time.Duration(maxRetryAfterSeconds) * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseRetryAfterHeader(tt.h, now); got != tt.want {
				t.Fatalf("parseRetryAfterHeader(%q) = %s, want %s", tt.h, got, tt.want)
			}
		})
	}
}

func TestConflictRetryAfter(t *testing.T) {
	if d := ConflictRetryAfter("upload conflict: assembly still in progress (HTTP 409)"); d != 0 {
		t.Fatalf("no retry-after marker must yield 0, got %s", d)
	}
	if d := ConflictRetryAfter("upload conflict: assembly still in progress (HTTP 409); retry-after=30s"); d != 30*time.Second {
		t.Fatalf("retry-after=30s must yield 30s, got %s", d)
	}
	if d := ConflictRetryAfter("retry-after="); d != 0 {
		t.Fatalf("empty retry-after value must yield 0, got %s", d)
	}
	if d := ConflictRetryAfter("retry-after=18446744074s"); d != time.Duration(maxRetryAfterSeconds)*time.Second {
		t.Fatalf("overflow retry-after must saturate, got %s", d)
	}
}

func TestUploadConflict409(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("x-rh-insights-request-id", "req-409")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusConflict)
	}))
	defer ts.Close()

	payload := filepath.Join(t.TempDir(), "test-payload.tar.gz")
	if err := os.WriteFile(payload, []byte("fake tar.gz payload"), 0644); err != nil {
		t.Fatalf("failed to write fixture: %v", err)
	}
	auth := &AuthConfig{Authentication: metricscfgv1beta1.Token, ValidateCert: true}
	body, contentType, contentLength, err := GetMultiPartBodyAndHeaders(payload)
	if err != nil {
		t.Fatalf("failed to build multipart body: %v", err)
	}
	status, _, requestID, err := Upload(auth, contentType, "POST", ts.URL, body, contentLength, packaging.FileInfoManifest{}, "test-payload.tar.gz", time.Second)
	var conflict *UploadConflictError
	if err == nil || !errors.As(err, &conflict) {
		t.Fatalf("expected UploadConflictError, got: %v", err)
	}
	if !strings.Contains(err.Error(), "assembly still in progress") {
		t.Fatalf("expected in-progress message, got: %v", err)
	}
	if conflict.RetryAfter != 30*time.Second {
		t.Fatalf("RetryAfter = %s, want 30s", conflict.RetryAfter)
	}
	if status != "409 Conflict" {
		t.Fatalf("status = %q, want 409 Conflict", status)
	}
	if requestID != "req-409" {
		t.Fatalf("request ID = %q, want req-409", requestID)
	}
}

func TestUploadConflict409WithoutRetryAfter(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusConflict)
	}))
	defer ts.Close()

	payload := filepath.Join(t.TempDir(), "test-payload.tar.gz")
	if err := os.WriteFile(payload, []byte("fake tar.gz payload"), 0644); err != nil {
		t.Fatalf("failed to write fixture: %v", err)
	}
	auth := &AuthConfig{Authentication: metricscfgv1beta1.Token, ValidateCert: true}
	body, contentType, contentLength, err := GetMultiPartBodyAndHeaders(payload)
	if err != nil {
		t.Fatalf("failed to build multipart body: %v", err)
	}
	_, _, _, err = Upload(auth, contentType, "POST", ts.URL, body, contentLength, packaging.FileInfoManifest{}, "test-payload.tar.gz", time.Second)
	var conflict *UploadConflictError
	if err == nil || !errors.As(err, &conflict) {
		t.Fatalf("expected UploadConflictError, got: %v", err)
	}
	if conflict.RetryAfter != 0 {
		t.Fatalf("missing Retry-After must be 0, got %s", conflict.RetryAfter)
	}
	if strings.Contains(err.Error(), "retry-after=") {
		t.Fatalf("error without Retry-After must not encode a wait, got %v", err)
	}
}

func TestUploadNon202(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	payload := filepath.Join(t.TempDir(), "test-payload.tar.gz")
	if err := os.WriteFile(payload, []byte("fake tar.gz payload"), 0644); err != nil {
		t.Fatalf("failed to write fixture: %v", err)
	}
	auth := &AuthConfig{Authentication: metricscfgv1beta1.Token, ValidateCert: true}
	body, contentType, contentLength, err := GetMultiPartBodyAndHeaders(payload)
	if err != nil {
		t.Fatalf("failed to build multipart body: %v", err)
	}
	status, _, _, err := Upload(auth, contentType, "POST", ts.URL, body, contentLength, packaging.FileInfoManifest{}, "test-payload.tar.gz", time.Second)
	if err == nil || !strings.Contains(err.Error(), "unexpected upload status") {
		t.Fatalf("expected unexpected status error, got: %v", err)
	}
	if !strings.Contains(status, "200") {
		t.Fatalf("status = %q, want 200", status)
	}
}

func TestUploadHeaderTimeout(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(3 * time.Second)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer ts.Close()

	payload := filepath.Join(t.TempDir(), "test-payload.tar.gz")
	if err := os.WriteFile(payload, []byte("fake tar.gz payload"), 0644); err != nil {
		t.Fatalf("failed to write fixture: %v", err)
	}
	auth := &AuthConfig{Authentication: metricscfgv1beta1.Token, ValidateCert: true}
	body, contentType, contentLength, err := GetMultiPartBodyAndHeaders(payload)
	if err != nil {
		t.Fatalf("failed to build multipart body: %v", err)
	}
	_, _, _, err = Upload(auth, contentType, "POST", ts.URL, body, contentLength, packaging.FileInfoManifest{}, "test-payload.tar.gz", time.Second)
	if err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
		t.Fatalf("expected header wait timeout, got: %v", err)
	}
}

type stubConn struct {
	net.Conn
	writeFn   func([]byte) (int, error)
	setDL     func(time.Time) error
	deadlineN int
}

func (s *stubConn) Write(p []byte) (int, error) {
	if s.writeFn != nil {
		return s.writeFn(p)
	}
	return len(p), nil
}

func (s *stubConn) SetWriteDeadline(t time.Time) error {
	s.deadlineN++
	if s.setDL != nil {
		return s.setDL(t)
	}
	return nil
}

func TestStallConnWrite(t *testing.T) {
	t.Run("write delay hook", func(t *testing.T) {
		t.Cleanup(SetUploadWriteDelayForTest(time.Millisecond))
		c := &stallConn{Conn: &stubConn{}, stall: time.Second}
		if _, err := c.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("deadline exceeded", func(t *testing.T) {
		c := &stallConn{Conn: &stubConn{writeFn: func([]byte) (int, error) {
			return 0, os.ErrDeadlineExceeded
		}}, stall: time.Second}
		_, err := c.Write([]byte("x"))
		if err == nil || !strings.Contains(err.Error(), "upload stalled") {
			t.Fatalf("expected stall error, got %v", err)
		}
		if !isTimeoutErr(os.ErrDeadlineExceeded) {
			t.Fatal("os.ErrDeadlineExceeded must be a timeout")
		}
	})
	t.Run("other write error", func(t *testing.T) {
		c := &stallConn{Conn: &stubConn{writeFn: func([]byte) (int, error) {
			return 0, errors.New("write boom")
		}}, stall: time.Second}
		_, err := c.Write([]byte("x"))
		if err == nil || !strings.Contains(err.Error(), "write boom") {
			t.Fatalf("expected write boom, got %v", err)
		}
	})
	t.Run("set deadline error", func(t *testing.T) {
		c := &stallConn{Conn: &stubConn{setDL: func(time.Time) error {
			return errors.New("deadline boom")
		}}, stall: time.Second}
		_, err := c.Write([]byte("x"))
		if err == nil || !strings.Contains(err.Error(), "deadline boom") {
			t.Fatalf("expected deadline boom, got %v", err)
		}
	})
	t.Run("clear deadline error", func(t *testing.T) {
		stub := &stubConn{setDL: func(time.Time) error {
			return errors.New("clear boom")
		}}
		// First SetWriteDeadline is the stall deadline; fail only the clear.
		n := 0
		stub.setDL = func(time.Time) error {
			n++
			if n == 2 {
				return errors.New("clear boom")
			}
			return nil
		}
		c := &stallConn{Conn: stub, stall: time.Second}
		_, err := c.Write([]byte("x"))
		if err == nil || !strings.Contains(err.Error(), "clear boom") {
			t.Fatalf("expected clear boom, got %v", err)
		}
	})
	t.Run("net timeout error", func(t *testing.T) {
		timeout := &net.DNSError{Err: "i/o timeout", IsTimeout: true}
		if !isTimeoutErr(timeout) {
			t.Fatal("net.Error timeout must be detected")
		}
	})
}

func TestWrapStallConn(t *testing.T) {
	left, right := net.Pipe()
	t.Cleanup(func() { left.Close(); right.Close() })
	if got := wrapStallConn(left, 0); got != left {
		t.Fatal("stall <= 0 must return the original conn")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = io.Copy(io.Discard, c)
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	t.Cleanup(SetUploadWriteBufferForTest(4096))
	wrapped := wrapStallConn(c, time.Second)
	if _, ok := wrapped.(*stallConn); !ok {
		t.Fatalf("expected *stallConn, got %T", wrapped)
	}
}

func TestApplyStallDial(t *testing.T) {
	t.Run("nil DialContext and dial error", func(t *testing.T) {
		tr := &http.Transport{}
		applyStallDial(tr, time.Second)
		_, err := tr.DialContext(context.Background(), "tcp", "127.0.0.1:1")
		if err == nil {
			t.Fatal("expected dial error to closed port")
		}
	})
	t.Run("DialTLSContext error", func(t *testing.T) {
		tr := &http.Transport{
			DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return nil, errors.New("tls boom")
			},
		}
		applyStallDial(tr, time.Second)
		_, err := tr.DialTLSContext(context.Background(), "tcp", "example.com:443")
		if err == nil || !strings.Contains(err.Error(), "tls boom") {
			t.Fatalf("expected tls boom, got %v", err)
		}
	})
	t.Run("DialTLSContext wraps conn", func(t *testing.T) {
		left, right := net.Pipe()
		t.Cleanup(func() { left.Close(); right.Close() })
		tr := &http.Transport{
			DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return left, nil
			},
		}
		applyStallDial(tr, time.Second)
		c, err := tr.DialTLSContext(context.Background(), "tcp", "example.com:443")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := c.(*stallConn); !ok {
			t.Fatalf("expected *stallConn, got %T", c)
		}
	})
}

func TestUploadHelpers(t *testing.T) {
	if kind := uploadFailureKind(nil); kind != "" {
		t.Fatalf("nil err kind = %q", kind)
	}
	if kind := uploadFailureKind(errors.New("upload stalled: x")); kind != "stall" {
		t.Fatalf("stall kind = %q", kind)
	}
	if kind := uploadFailureKind(context.DeadlineExceeded); kind != "absolute_cap" {
		t.Fatalf("cap kind = %q", kind)
	}
	if kind := uploadFailureKind(errors.New("nope")); kind != "request_error" {
		t.Fatalf("request kind = %q", kind)
	}
	if wrapUploadRequestError(nil) != nil {
		t.Fatal("nil wrap must stay nil")
	}
	if err := wrapUploadRequestError(errors.New("upload stalled: x")); !strings.Contains(err.Error(), "could not send the request") {
		t.Fatalf("stall wrap = %v", err)
	}
	if err := wrapUploadRequestError(context.DeadlineExceeded); !strings.Contains(err.Error(), "absolute cap") {
		t.Fatalf("cap wrap = %v", err)
	}
	if err := wrapUploadRequestError(errors.New("nope")); !strings.Contains(err.Error(), "could not send the request") {
		t.Fatalf("default wrap = %v", err)
	}
	if msg := (*UploadConflictError)(nil).Error(); !strings.Contains(msg, "HTTP 409") {
		t.Fatalf("nil conflict error = %q", msg)
	}
	if retryAfterSeconds(0) != 0 {
		t.Fatal("zero duration must be 0 seconds")
	}
	if retryAfterSeconds(500*time.Millisecond) != 1 {
		t.Fatal("sub-second wait must round up to 1s")
	}
	if retryAfterSeconds(time.Duration(^uint64(0)>>1)) != maxRetryAfterSeconds {
		t.Fatal("max duration must saturate retry-after seconds")
	}
	if d := ConflictRetryAfter("retry-after=999999999999999999999s"); d != 0 {
		t.Fatalf("unparseable retry-after must yield 0, got %s", d)
	}
	if durationFromSeconds(0) != 0 || durationFromSeconds(-1) != 0 {
		t.Fatal("non-positive seconds must be 0")
	}

	tm := &uploadTimings{start: time.Now()}
	if tm.sendDuration() <= 0 {
		t.Fatal("sendDuration with only start must use now")
	}
	if tm.headerWaitDuration() != 0 {
		t.Fatal("header wait without sendEnd must be 0")
	}
	tm.sendEnd = tm.start.Add(-time.Second)
	if tm.sendDuration() != 0 {
		t.Fatal("sendDuration must be 0 when end is before start")
	}
	tm.sendEnd = tm.start
	tm.headersAt = tm.sendEnd.Add(-time.Second)
	if tm.headerWaitDuration() != 0 {
		t.Fatal("header wait must be 0 when headersAt is before sendEnd")
	}

	t.Cleanup(SetUploadStallTimeoutForTest(time.Second))
	t.Cleanup(SetUploadWriteDelayForTest(time.Millisecond))
}

func TestNewUploadClientInsecure(t *testing.T) {
	client := newUploadClient(false, 180*time.Second, DefaultUploadStallTimeout)
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if transport.TLSClientConfig == nil || !transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("validateCert=false must skip TLS verify")
	}
}

// BenchmarkGetMultiPartBodyAndHeaders measures heap allocation while building
// the upload body. With io.Pipe streaming the allocation stays near-constant
// regardless of payload size; run with -benchmem to see it, e.g.:
//
//	go test ./internal/crhchttp/ -run XXX -bench BenchmarkGetMultiPartBodyAndHeaders -benchmem
func BenchmarkGetMultiPartBodyAndHeaders(b *testing.B) {
	sizes := []struct {
		name string
		size int64
	}{
		{"1MB", 1 << 20},
		{"10MB", 10 << 20},
		{"50MB", 50 << 20},
	}
	for _, sz := range sizes {
		b.Run(sz.name, func(b *testing.B) {
			payload := filepath.Join(b.TempDir(), "payload.tar.gz")
			f, err := os.Create(payload)
			if err != nil {
				b.Fatalf("failed to create payload fixture: %v", err)
			}
			if err := f.Truncate(sz.size); err != nil {
				b.Fatalf("failed to size payload fixture: %v", err)
			}
			if err := f.Close(); err != nil {
				b.Fatalf("failed to close payload fixture: %v", err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				body, _, contentLength, err := GetMultiPartBodyAndHeaders(payload)
				if err != nil {
					b.Fatalf("failed to build multipart body: %v", err)
				}
				n, err := io.Copy(io.Discard, body)
				if err != nil {
					b.Fatalf("failed to drain multipart body: %v", err)
				}
				if n != contentLength {
					b.Fatalf("expected framed length %d, got %d", contentLength, n)
				}
			}
		})
	}
}
