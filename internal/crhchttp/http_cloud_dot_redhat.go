//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package crhchttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logr "sigs.k8s.io/controller-runtime/pkg/log"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/packaging"
)

// DefaultUploadStallTimeout is how long a TCP write may block without
// progress before the report POST is aborted. It is not a CR field.
const DefaultUploadStallTimeout = 60 * time.Second

const retryAfterMarker = "retry-after="

// maxRetryAfterSeconds is the largest whole-second count that can be stored
// in a time.Duration without overflowing.
const maxRetryAfterSeconds = math.MaxInt64 / int64(time.Second)

// Client is an http.Client
var Client HTTPClient
var log = logr.Log.WithName("crc_http")
var delimeter = strings.Repeat("=", 100)

// uploadStallTimeout is the send-stall budget used by Upload. Tests may
// override it via SetUploadStallTimeoutForTest; production stays at 60s.
var uploadStallTimeout = DefaultUploadStallTimeout

// uploadTestWriteBuffer, when > 0, shrinks the TCP send buffer so tests can
// fill it without multi-megabyte payloads. Production leaves the OS default.
var uploadTestWriteBuffer int

// uploadTestByteWriteDelay, when > 0, sleeps this duration per kilobyte in
// each Write so tests can make send time exceed upload_timeout on loopback
// (where kernel buffers hide server-side backpressure).
var uploadTestByteWriteDelay time.Duration

// HTTPClient gives us a testable interface
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

func scrubAuthorization(b []byte) string {
	str := strings.Split(string(b), "\r\n")
	for i, s := range str {
		if strings.Contains(s, "Authorization") {
			slice := strings.Split(s, " ")
			idx := len(slice) - 1
			slice[idx] = strings.Repeat("*", len(slice[idx]))
			str[i] = strings.Join(slice, " ")
		}
	}
	return strings.Join(str, "\r\n")
}

// GetMultiPartBodyAndHeaders streams a multipart form body for upload.
//
// The payload file is opened synchronously so a missing file still returns an
// error immediately. The multipart encoding runs in a goroutine writing to an
// io.Pipe: payload bytes flow from disk to the HTTP connection in small chunks
// instead of buffering the whole payload in heap memory. Writer-side failures
// (part creation, copy, close) are propagated to the reader via
// It also returns the exact on-wire length of the framed body so callers can
// set req.ContentLength and preserve the Content-Length (non-chunked) wire
// format. The unit test asserts the length against the drained stream, so any
// framing drift fails loudly instead of silently corrupting uploads.
func GetMultiPartBodyAndHeaders(filename string) (io.Reader, string, int64, error) {
	f, err := os.Open(filename)
	if err != nil {
		return nil, "", 0, fmt.Errorf("failed to open file: %v", err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, "", 0, fmt.Errorf("failed to stat file: %v", err)
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	disp := fmt.Sprintf(`form-data; name=%q; filename=%q`, "file", filename)
	contentLength := int64(len("--"+mw.Boundary()+"\r\n")+
		len("Content-Disposition: "+disp+"\r\n")+
		len("Content-Type: application/vnd.redhat.hccm.tar+tgz\r\n")+
		len("\r\n")) + fi.Size() + int64(len("\r\n--"+mw.Boundary()+"--\r\n"))
	go func() {
		defer f.Close()
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", disp)
		h.Set("Content-Type", "application/vnd.redhat.hccm.tar+tgz")
		fw, err := mw.CreatePart(h)
		if err != nil {
			pw.CloseWithError(fmt.Errorf("failed to create part: %v", err))
			return
		}
		if _, err := io.Copy(fw, f); err != nil {
			pw.CloseWithError(fmt.Errorf("failed to copy file: %v", err))
			return
		}
		if err := mw.Close(); err != nil {
			pw.CloseWithError(fmt.Errorf("failed to close multipart writer: %v", err))
			return
		}
		pw.Close()
	}()
	return pr, mw.FormDataContentType(), contentLength, nil
}

// closeBody releases a streaming upload body that was never handed to the
// http.Transport (e.g. request setup failed). Closing the pipe reader
// unblocks the multipart writer goroutine so neither the goroutine nor the
// open payload file leaks. Once client.Do has started, the Transport owns the
// body: it may still be streaming it in the background after Do returns, so
// it must NOT be closed here.
func closeBody(body io.Reader) {
	if c, ok := body.(io.Closer); ok {
		_ = c.Close()
	}
}

// SetupRequest creates a new request, adds headers to request object for communication to console.redhat.com, and returns the request
func SetupRequest(authConfig *AuthConfig, contentType, method, uri string, body io.Reader) (*http.Request, error) {
	log := log.WithName("SetupRequest")

	req, err := http.NewRequestWithContext(context.Background(), method, uri, body)
	if err != nil {
		return nil, fmt.Errorf("could not create request: %v", err)
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	log.Info(fmt.Sprintf("request using %s authentication", authConfig.Authentication))
	switch authConfig.Authentication {
	case metricscfgv1beta1.Basic:
		req.SetBasicAuth(authConfig.BasicAuthUser, authConfig.BasicAuthPassword)
	case metricscfgv1beta1.ServiceAccount:
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", authConfig.BearerTokenString))
	default:
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", authConfig.BearerTokenString))
		req.Header.Set("User-Agent", fmt.Sprintf("cost-mgmt-operator/%s cluster/%s", authConfig.OperatorCommit, authConfig.ClusterID))
	}

	// log the request headers
	byteReq, err := httputil.DumpRequest(req, false)
	if err == nil { // only log if the dump is successful
		log.Info(fmt.Sprintf("request:\n%s", scrubAuthorization(byteReq)))
	}

	return req, nil
}

// GetClient Return client with certificate handling based on configuration.
// Sources, credential checks, and token fetch keep a short overall Timeout.
func GetClient(validateCert bool) HTTPClient {
	return newClient(validateCert, 30*time.Second)
}

func newClient(validateCert bool, timeout time.Duration) *http.Client {
	log := log.WithName("GetClient")

	// copy of http.DefaultTransport
	transport := http.DefaultTransport.(*http.Transport).Clone()

	if !validateCert {
		log.Info("disabling certificate validation")
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}

	return &http.Client{Timeout: timeout, Transport: transport, CheckRedirect: checkRedirect}
}

// newUploadClient builds the HTTP client used only for report POSTs.
// Client.Timeout is left at 0 so a slow but progressing body send cannot
// abort the request. ResponseHeaderTimeout (headerTimeout) is the time to
// wait for the Ingress 202 after the archive is fully written. Each TCP
// write is given stallTimeout to make progress. HTTP/2 is disabled so
// ResponseHeaderTimeout is honored.
func newUploadClient(validateCert bool, headerTimeout, stallTimeout time.Duration) *http.Client {
	log := log.WithName("GetClient")

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if !validateCert {
		log.Info("disabling certificate validation")
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	transport.ResponseHeaderTimeout = headerTimeout
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = make(map[string]func(authority string, c *tls.Conn) http.RoundTripper)
	applyStallDial(transport, stallTimeout)

	return &http.Client{Transport: transport, CheckRedirect: checkRedirect}
}

func applyStallDial(transport *http.Transport, stall time.Duration) {
	baseDial := transport.DialContext
	if baseDial == nil {
		d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		baseDial = d.DialContext
	}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := baseDial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return wrapStallConn(c, stall), nil
	}
	if transport.DialTLSContext != nil {
		baseTLS := transport.DialTLSContext
		transport.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := baseTLS(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return wrapStallConn(c, stall), nil
		}
	}
}

type stallConn struct {
	net.Conn
	stall time.Duration
}

func wrapStallConn(c net.Conn, stall time.Duration) net.Conn {
	if buf := uploadTestWriteBuffer; buf > 0 {
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetWriteBuffer(buf)
			_ = tc.SetReadBuffer(buf)
		}
	}
	if stall <= 0 {
		return c
	}
	return &stallConn{Conn: c, stall: stall}
}

func (c *stallConn) Write(p []byte) (int, error) {
	if d := uploadTestByteWriteDelay; d > 0 && len(p) > 0 {
		time.Sleep(d * time.Duration(len(p)) / 1024)
	}
	if err := c.SetWriteDeadline(time.Now().Add(c.stall)); err != nil {
		return 0, err
	}
	n, err := c.Conn.Write(p)
	// Clear the write deadline so it cannot fire while waiting for the 202.
	// ResponseHeaderTimeout covers that wait after the last byte is written.
	clearErr := c.SetWriteDeadline(time.Time{})
	if err != nil {
		if isTimeoutErr(err) {
			return n, fmt.Errorf("upload stalled: no progress writing the archive: %w", err)
		}
		return n, err
	}
	if clearErr != nil {
		return n, clearErr
	}
	return n, nil
}

func isTimeoutErr(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type uploadTimings struct {
	mu        sync.Mutex
	start     time.Time
	sendStart time.Time
	sendEnd   time.Time
	headersAt time.Time
}

func (t *uploadTimings) markSendStart() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sendStart.IsZero() {
		t.sendStart = time.Now()
	}
}

func (t *uploadTimings) markSendEnd() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sendEnd = time.Now()
}

func (t *uploadTimings) markHeaders() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.headersAt = time.Now()
}

func (t *uploadTimings) sendDuration() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	start := t.sendStart
	if start.IsZero() {
		start = t.start
	}
	end := t.sendEnd
	if end.IsZero() {
		end = time.Now()
	}
	if end.Before(start) {
		return 0
	}
	return end.Sub(start)
}

func (t *uploadTimings) headerWaitDuration() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	start := t.sendEnd
	if start.IsZero() {
		return 0
	}
	end := t.headersAt
	if end.IsZero() {
		end = time.Now()
	}
	if end.Before(start) {
		return 0
	}
	return end.Sub(start)
}

func uploadFailureKind(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "upload stalled"):
		return "stall"
	case strings.Contains(msg, "timeout awaiting response headers"):
		return "header_timeout"
	case strings.Contains(msg, "absolute cap") || errors.Is(err, context.DeadlineExceeded):
		return "absolute_cap"
	case isUploadConflict(err):
		return "conflict"
	default:
		return "request_error"
	}
}

// UploadConflictError is returned when Ingress/Koku responds 409 because the
// report assembly is still in flight or already processing.
type UploadConflictError struct {
	RetryAfter time.Duration
	RequestID  string
}

func (e *UploadConflictError) Error() string {
	msg := "upload conflict: assembly still in progress (HTTP 409)"
	if e == nil {
		return msg
	}
	if secs := retryAfterSeconds(e.RetryAfter); secs > 0 {
		return fmt.Sprintf("%s; retry-after=%ds", msg, secs)
	}
	return msg
}

func isUploadConflict(err error) bool {
	var conflict *UploadConflictError
	return errors.As(err, &conflict) || strings.Contains(err.Error(), "assembly still in progress")
}

func retryAfterSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	secs := int64(d / time.Second)
	if rem := d % time.Second; rem > 0 {
		if secs >= maxRetryAfterSeconds {
			return maxRetryAfterSeconds
		}
		secs++
	}
	return secs
}

func durationFromSeconds(secs int64) time.Duration {
	if secs <= 0 {
		return 0
	}
	if secs >= maxRetryAfterSeconds {
		return time.Duration(maxRetryAfterSeconds) * time.Second
	}
	return time.Duration(secs) * time.Second
}

// parseRetryAfterHeader reads RFC 9110 Retry-After (delta-seconds or HTTP-date).
// Invalid or non-positive values return 0 so callers fall back to the 5-minute cooldown.
func parseRetryAfterHeader(h string, now time.Time) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(h, 10, 64); err == nil {
		return durationFromSeconds(secs)
	}
	t, err := http.ParseTime(h)
	if err != nil {
		return 0
	}
	d := t.Sub(now)
	if d <= 0 {
		return 0
	}
	return durationFromSeconds(retryAfterSeconds(d))
}

// ConflictRetryAfter returns the 409 Retry-After wait encoded in an upload
// error string. 0 means the caller should use the default 5-minute cooldown.
func ConflictRetryAfter(uploadError string) time.Duration {
	i := strings.LastIndex(uploadError, retryAfterMarker)
	if i < 0 {
		return 0
	}
	rest := uploadError[i+len(retryAfterMarker):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	secs, err := strconv.ParseInt(rest[:end], 10, 64)
	if err != nil || secs <= 0 {
		return 0
	}
	return durationFromSeconds(secs)
}

func handleUploadConflict(resp *http.Response, requestID string) error {
	raw := resp.Header.Get("Retry-After")
	retryAfter := parseRetryAfterHeader(raw, time.Now())
	_, _ = io.Copy(io.Discard, resp.Body)
	log.WithName("Upload").Info("upload conflict: assembly still in progress",
		"status", resp.StatusCode,
		"x-rh-insights-request-id", requestID,
		"retry_after", raw,
	)
	return &UploadConflictError{RetryAfter: retryAfter, RequestID: requestID}
}

func wrapUploadRequestError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "upload stalled"):
		return fmt.Errorf("could not send the request: %w", err)
	case strings.Contains(msg, "timeout awaiting response headers"):
		return fmt.Errorf("could not send the request: timeout awaiting response headers: %w", err)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("could not send the request: upload exceeded the %s absolute cap: %w",
			time.Duration(metricscfgv1beta1.MaxUploadTimeout)*time.Second, err)
	default:
		return fmt.Errorf("could not send the request: %w", err)
	}
}

func logUploadResult(contentLength int64, timings *uploadTimings, requestID string, err error) {
	log.WithName("Upload").Info("report upload finished",
		"content_length", contentLength,
		"send_seconds", timings.sendDuration().Seconds(),
		"header_wait_seconds", timings.headerWaitDuration().Seconds(),
		"x-rh-insights-request-id", requestID,
		"failure", uploadFailureKind(err),
	)
}

// SetUploadStallTimeoutForTest overrides the send-stall timeout. The returned
// function restores the previous value. Production stays at 60s.
func SetUploadStallTimeoutForTest(d time.Duration) func() {
	prev := uploadStallTimeout
	uploadStallTimeout = d
	return func() { uploadStallTimeout = prev }
}

// SetUploadWriteBufferForTest shrinks the TCP send buffer so tests can fill it
// without multi-megabyte payloads. Production leaves the OS default.
func SetUploadWriteBufferForTest(n int) func() {
	prev := uploadTestWriteBuffer
	uploadTestWriteBuffer = n
	return func() { uploadTestWriteBuffer = prev }
}

// SetUploadWriteDelayForTest sleeps d per kilobyte written so tests can make
// archive send exceed upload_timeout without depending on TCP backpressure.
func SetUploadWriteDelayForTest(d time.Duration) func() {
	prev := uploadTestByteWriteDelay
	uploadTestByteWriteDelay = d
	return func() { uploadTestByteWriteDelay = prev }
}

// checkRedirect only follows redirects that stay on the scheme and host of the
// original request, so credentials and payloads cannot be handed to another
// host by a redirect response. It keeps the default limit of 10 redirects.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	orig := via[0].URL
	if !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Host, orig.Host) {
		return fmt.Errorf("refusing to follow redirect to a different host (%s://%s)", req.URL.Scheme, req.URL.Host)
	}
	return nil
}

// ProcessResponse Log response for request and return valid
func ProcessResponse(resp *http.Response) ([]byte, error) {
	log := log.WithName("ProcessResponse")
	log.Info("request response",
		"method", resp.Request.Method,
		"status", resp.StatusCode,
		"URL", resp.Request.URL,
		"x-rh-insights-request-id", resp.Header.Get("x-rh-insights-request-id"))

	dump, err := httputil.DumpResponse(resp, true)
	if err != nil {
		return nil, fmt.Errorf("failed to dump response body: %v", err)
	}
	log.Info(fmt.Sprintf("request response:\n%s", dump))

	bodySlice := bytes.SplitN(dump, []byte("\r\n\r\n"), 2)
	if len(bodySlice) != 2 {
		return nil, fmt.Errorf("failed to read response body: DumpResponse split length does not equal 2")
	}
	body := bodySlice[1]

	if resp.StatusCode >= 300 || resp.StatusCode < 200 {
		return nil, fmt.Errorf("status: %d | error response: %s", resp.StatusCode, body)
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return body, nil
	}
	return nil, fmt.Errorf("unexpected response: %d", resp.StatusCode)
}

// Upload Send data to console.redhat.com.
// timeout is the time to wait for the Ingress 202 after the archive has been
// fully sent (Transport.ResponseHeaderTimeout). Send time is bounded by the
// stall write deadline and the whole Do() by MaxUploadTimeout.
func Upload(authConfig *AuthConfig, contentType, method, uri string, body io.Reader, contentLength int64, fileInfo packaging.FileInfoManifest, file string, timeout time.Duration) (string, metav1.Time, string, error) {
	log := log.WithName("Upload")
	currentTime := metav1.Now()
	req, err := SetupRequest(authConfig, contentType, method, uri, body)
	if err != nil {
		closeBody(body)
		return "", currentTime, "", fmt.Errorf("could not setup the request: %v", err)
	}

	// Preserve the Content-Length (non-chunked) wire format the buffered
	// upload used; the body itself still streams from disk via io.Pipe.
	req.ContentLength = contentLength

	absCtx, cancel := context.WithTimeout(context.Background(), time.Duration(metricscfgv1beta1.MaxUploadTimeout)*time.Second)
	defer cancel()

	timings := &uploadTimings{start: time.Now()}
	trace := &httptrace.ClientTrace{
		WroteHeaders: func() {
			timings.markSendStart()
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			timings.markSendEnd()
		},
		GotFirstResponseByte: func() {
			timings.markHeaders()
		},
	}
	req = req.WithContext(httptrace.WithClientTrace(absCtx, trace))

	client := newUploadClient(authConfig.ValidateCert, timeout, uploadStallTimeout)
	resp, err := client.Do(req)
	if err != nil {
		err = wrapUploadRequestError(err)
		logUploadResult(contentLength, timings, "", err)
		return "", currentTime, "", err
	}
	defer resp.Body.Close()

	requestID := resp.Header.Get("x-rh-insights-request-id")
	uploadStatus := fmt.Sprintf("%d ", resp.StatusCode) + string(http.StatusText(resp.StatusCode))
	uploadTime := metav1.Now()

	if resp.StatusCode == http.StatusConflict {
		err := handleUploadConflict(resp, requestID)
		logUploadResult(contentLength, timings, requestID, err)
		return uploadStatus, currentTime, requestID, err
	}

	resBody, err := ProcessResponse(resp)
	if err == nil && resp.StatusCode != http.StatusAccepted {
		err = fmt.Errorf("unexpected upload status: %s", uploadStatus)
	}
	logUploadResult(contentLength, timings, requestID, err)
	log.Info("\n\n" + delimeter +
		"\nmethod: " + resp.Request.Method +
		"\nstatus: " + fmt.Sprint(resp.StatusCode) +
		"\nURL: " + fmt.Sprint(resp.Request.URL) +
		"\nx-rh-insights-request-id: " + requestID +
		"\nPackaged file name: " + file +
		"\nFiles included: " + fmt.Sprint(fileInfo.Files) +
		"\nManifest ID: " + fileInfo.UUID +
		"\nCluster ID: " + fileInfo.ClusterID +
		"\nAccount ID: " + string(resBody) +
		"\n" + delimeter + "\n\n")

	if err != nil {
		return uploadStatus, currentTime, requestID, err
	}

	return uploadStatus, uploadTime, requestID, nil
}
