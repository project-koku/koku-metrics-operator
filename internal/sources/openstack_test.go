//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package sources

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// fakeSourcesAPI is a minimal in-memory Sources API that records requests.
type fakeSourcesAPI struct {
	sourceTypes map[string]string // name -> id
	sources     []SourceItem
	requests    []*http.Request
	posted      []map[string]string
}

func (f *fakeSourcesAPI) respond(body any) (*http.Response, error) {
	b, _ := json.Marshal(body)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b))), Request: &http.Request{Method: "GET"}}, nil
}

func (f *fakeSourcesAPI) Do(req *http.Request) (*http.Response, error) {
	f.requests = append(f.requests, req)
	q := req.URL.Query()
	switch {
	case strings.HasSuffix(req.URL.Path, SourceTypesEndpoint):
		data := []SourceTypeDataItem{}
		if id, ok := f.sourceTypes[q.Get(NameFilterQueryParam)]; ok {
			data = append(data, SourceTypeDataItem{ID: id, Name: q.Get(NameFilterQueryParam)})
		}
		return f.respond(map[string]any{"meta": map[string]int{"count": len(data)}, "data": data})
	case strings.HasSuffix(req.URL.Path, ApplicationTypesEndpoint):
		return f.respond(map[string]any{"meta": map[string]int{"count": 1}, "data": []ApplicationTypeDataItem{{ID: "0", Name: CostManagementAppType}}})
	case strings.HasSuffix(req.URL.Path, SourcesEndpoint) && req.Method == "GET":
		data := []SourceItem{}
		for _, s := range f.sources {
			if v := q.Get(NameFilterQueryParam); v != "" && v != s.Name {
				continue
			}
			if v := q.Get(SourceRefFilterQueryParam); v != "" && v != s.SourceRef {
				continue
			}
			if v := q.Get(SourceTypeIDFilterQueryParam); v != "" && v != s.SourceTypeID {
				continue
			}
			data = append(data, s)
		}
		return f.respond(map[string]any{"meta": map[string]int{"count": len(data)}, "data": data})
	case strings.HasSuffix(req.URL.Path, SourcesEndpoint) && req.Method == "POST":
		values := map[string]string{}
		_ = json.NewDecoder(req.Body).Decode(&values)
		f.posted = append(f.posted, values)
		item := SourceItem{ID: "10", Name: values["name"], SourceTypeID: values["source_type_id"], SourceRef: values["source_ref"]}
		f.sources = append(f.sources, item)
		return f.respond(item)
	case strings.HasSuffix(req.URL.Path, ApplicationsEndpoint):
		values := map[string]string{}
		_ = json.NewDecoder(req.Body).Decode(&values)
		f.posted = append(f.posted, values)
		return f.respond(map[string]string{"id": "20"})
	}
	return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

func newFakeSourcesAPI() *fakeSourcesAPI {
	return &fakeSourcesAPI{sourceTypes: map[string]string{OpenShiftSourceType: "1", OpenStackSourceType: "5"}}
}

func TestSourceGetOrCreateForOpenStackExisting(t *testing.T) {
	api := newFakeSourcesAPI()
	api.sources = []SourceItem{{ID: "3", Name: "my-cloud", SourceTypeID: "5", SourceRef: "cloud-1"}}

	// lookup by source_ref only (no name configured)
	defined, _, err := SourceGetOrCreateFor(handler, api, OpenStackSourceRequest("", "cloud-1", false))
	if err != nil || !defined {
		t.Fatalf("expected existing openstack source to be found, got defined=%v err=%v", defined, err)
	}
	if got := api.requests[0].URL.Query().Get(NameFilterQueryParam); got != OpenStackSourceType {
		t.Errorf("source type lookup used %q, want %q", got, OpenStackSourceType)
	}
	q := api.requests[1].URL.Query()
	if q.Get(SourceTypeIDFilterQueryParam) != "5" || q.Get(SourceRefFilterQueryParam) != "cloud-1" || q.Has(NameFilterQueryParam) {
		t.Errorf("unexpected source lookup query: %v", q)
	}
	if len(api.posted) != 0 {
		t.Errorf("no source must be created, got %v", api.posted)
	}
}

func TestSourceGetOrCreateForOpenStackMissingNoCreate(t *testing.T) {
	api := newFakeSourcesAPI()
	defined, _, err := SourceGetOrCreateFor(handler, api, OpenStackSourceRequest("", "cloud-1", false))
	if defined || err == nil || !strings.Contains(err.Error(), "No OpenStack source registered with Cloud ID cloud-1") {
		t.Fatalf("expected missing source error, got defined=%v err=%v", defined, err)
	}
}

func TestSourceGetOrCreateForOpenStackCreateRequiresName(t *testing.T) {
	api := newFakeSourcesAPI()
	defined, _, err := SourceGetOrCreateFor(handler, api, OpenStackSourceRequest("", "cloud-1", true))
	if defined || err == nil || !strings.Contains(err.Error(), "source name is required") {
		t.Fatalf("expected name required error, got defined=%v err=%v", defined, err)
	}
	if len(api.posted) != 0 {
		t.Errorf("no source must be created without a name, got %v", api.posted)
	}
}

func TestSourceGetOrCreateForOpenStackCreate(t *testing.T) {
	api := newFakeSourcesAPI()
	defined, _, err := SourceGetOrCreateFor(handler, api, OpenStackSourceRequest("my-cloud", "cloud-1", true))
	if err != nil || !defined {
		t.Fatalf("expected source to be created, got defined=%v err=%v", defined, err)
	}
	if len(api.posted) != 2 {
		t.Fatalf("expected source and application POSTs, got %v", api.posted)
	}
	src := api.posted[0]
	if src["source_type_id"] != "5" || src["name"] != "my-cloud" || src["source_ref"] != "cloud-1" {
		t.Errorf("unexpected source POST body: %v", src)
	}
	if app := api.posted[1]; app["source_id"] != "10" || app["application_type_id"] != "0" {
		t.Errorf("unexpected application POST body: %v", app)
	}
}

func TestSourceGetOrCreateForOpenStackConflicts(t *testing.T) {
	// cloud_id already registered under a different name
	api := newFakeSourcesAPI()
	api.sources = []SourceItem{{ID: "3", Name: "other", SourceTypeID: "5", SourceRef: "cloud-1"}}
	_, _, err := SourceGetOrCreateFor(handler, api, OpenStackSourceRequest("my-cloud", "cloud-1", true))
	if err == nil || !strings.Contains(err.Error(), "This cloud may already be registered") {
		t.Errorf("expected cloud already registered error, got %v", err)
	}

	// name used by an OpenShift source
	api = newFakeSourcesAPI()
	api.sources = []SourceItem{{ID: "3", Name: "my-cloud", SourceTypeID: "1", SourceRef: "cluster-1"}}
	_, _, err = SourceGetOrCreateFor(handler, api, OpenStackSourceRequest("my-cloud", "cloud-1", true))
	if err == nil || !strings.Contains(err.Error(), "A non-OpenStack source with name my-cloud") {
		t.Errorf("expected name conflict error, got %v", err)
	}
	if len(api.posted) != 0 {
		t.Errorf("no source must be created on conflict, got %v", api.posted)
	}
}

func TestSourceGetOrCreateForMissingOpenStackType(t *testing.T) {
	api := newFakeSourcesAPI()
	delete(api.sourceTypes, OpenStackSourceType)
	_, _, err := SourceGetOrCreateFor(handler, api, OpenStackSourceRequest("my-cloud", "cloud-1", true))
	if err == nil || !strings.Contains(err.Error(), "the openstack source type was not found") {
		t.Errorf("expected missing source type error, got %v", err)
	}
}
