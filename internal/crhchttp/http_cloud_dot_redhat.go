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
	"mime/multipart"
	"net/http"
	"net/http/httputil"
	"net/textproto"
	"os"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logr "sigs.k8s.io/controller-runtime/pkg/log"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/packaging"
)

// Client is an http.Client
var Client HTTPClient
var log = logr.Log.WithName("crc_http")
var delimeter = strings.Repeat("=", 100)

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

// GetClient Return client with certificate handling based on configuration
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

// Upload Send data to console.redhat.com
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

	client := newClient(authConfig.ValidateCert, timeout)
	resp, err := client.Do(req)
	if err != nil {
		return "", currentTime, "", fmt.Errorf("could not send the request: %v", err)
	}
	defer resp.Body.Close()

	uploadStatus := fmt.Sprintf("%d ", resp.StatusCode) + string(http.StatusText(resp.StatusCode))
	uploadTime := metav1.Now()

	resBody, err := ProcessResponse(resp)
	if err == nil && resp.StatusCode != http.StatusAccepted {
		// Ingress answers 202 once the payload is accepted for staging.
		// Any other 2xx code (for example a 200 from an intermediary) means
		// the payload was not accepted, so the caller must keep the archive
		// and treat the attempt as a failure.
		err = fmt.Errorf("unexpected upload status: %s", uploadStatus)
	}
	log.Info("\n\n" + delimeter +
		"\nmethod: " + resp.Request.Method +
		"\nstatus: " + fmt.Sprint(resp.StatusCode) +
		"\nURL: " + fmt.Sprint(resp.Request.URL) +
		"\nx-rh-insights-request-id: " + resp.Header.Get("x-rh-insights-request-id") +
		"\nPackaged file name: " + file +
		"\nFiles included: " + fmt.Sprint(fileInfo.Files) +
		"\nManifest ID: " + fileInfo.UUID +
		"\nCluster ID: " + fileInfo.ClusterID +
		"\nAccount ID: " + string(resBody) +
		"\n" + delimeter + "\n\n")

	if err != nil {
		return uploadStatus, currentTime, resp.Header.Get("x-rh-insights-request-id"), err
	}

	return uploadStatus, uploadTime, resp.Header.Get("x-rh-insights-request-id"), nil
}
