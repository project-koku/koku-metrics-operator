//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package sources

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	logr "sigs.k8s.io/controller-runtime/pkg/log"

	metricscfgv1beta1 "github.com/project-koku/koku-metrics-operator/api/v1beta1"
	"github.com/project-koku/koku-metrics-operator/internal/crhchttp"
)

const (
	// SourceTypesEndpoint The endpoint for retrieving source types.
	SourceTypesEndpoint string = "source_types"

	// OpenShiftSourceType The value to query to find the source type ID.
	OpenShiftSourceType string = "openshift"

	// OpenStackSourceType The value to query to find the OpenStack source type ID.
	OpenStackSourceType string = "openstack"

	// ApplicationTypesEndpoint The endpoint for retrieving application types.
	ApplicationTypesEndpoint string = "application_types"

	// CostManagementAppType The value to query to find the application ID
	CostManagementAppType string = "/insights/platform/cost-management"

	// SourcesEndpoint The endpoint for retrieving and creating sources.
	SourcesEndpoint string = "sources"

	// NameFilterQueryParam The keyword for filtering by name via query parameter.
	NameFilterQueryParam string = "filter[name]"

	// SourceTypeIDFilterQueryParam The keyword for filtering by source_type_id via query parameter.
	SourceTypeIDFilterQueryParam string = "filter[source_type_id]"

	// SourceRefFilterQueryParam The keyword for filtering by source_ref via query parameter.
	SourceRefFilterQueryParam string = "filter[source_ref]"

	// ApplicationsEndpoint The endpoint for associating a source with an application.
	ApplicationsEndpoint string = "applications"
)

var log = logr.Log.WithName("source_handler")

// GenericMeta A data structure for the meta data in a paginated response
type GenericMeta struct {
	Count int
}

// SourceTypeDataItem A data structure for the source type item
type SourceTypeDataItem struct {
	ID   string
	Name string
}

// SourceTypeResponse A data structure for the paginated source type response
type SourceTypeResponse struct {
	Meta GenericMeta
	Data []SourceTypeDataItem
}

// SourceItem A data structure for the source type item
type SourceItem struct {
	ID           string
	Name         string
	SourceTypeID string `json:"source_type_id"`
	SourceRef    string `json:"source_ref"`
}

// SourceResponse A data structure for the paginated source response
type SourceResponse struct {
	Meta GenericMeta
	Data []SourceItem
}

// ApplicationTypeDataItem A data structure for the application type item
type ApplicationTypeDataItem struct {
	ID   string
	Name string
}

// ApplicationTypeResponse A data structure for the paginated application type response
type ApplicationTypeResponse struct {
	Meta GenericMeta
	Data []ApplicationTypeDataItem
}

type sourceGetReq struct {
	client   crhchttp.HTTPClient
	root     string
	endpoint string
	queries  map[string]string
	errKey   string
}

type sourcePostReq struct {
	client   crhchttp.HTTPClient
	root     string
	endpoint string
	values   map[string]string
	errKey   string
}

// SourceRequest describes the integration (source) to look up or create in the Sources API.
type SourceRequest struct {
	// TypeName is the Sources API source type name, e.g. "openshift" or "openstack".
	TypeName string
	// Label is the human readable source type used in messages, e.g. "OpenShift".
	Label string
	// RefLabel is the human readable name of the source_ref used in messages, e.g. "Cluster ID".
	RefLabel string
	// Name is the integration name. When empty, the integration is looked up by Ref only.
	Name string
	// Ref is the source_ref of the integration (cluster ID / cloud ID).
	Ref string
	// Create creates the integration when it does not exist.
	Create bool
}

// OpenShiftSourceRequest returns the request for the OpenShift integration configured in the handler.
func OpenShiftSourceRequest(handler *SourceHandler) SourceRequest {
	return SourceRequest{
		TypeName: OpenShiftSourceType,
		Label:    "OpenShift",
		RefLabel: "Cluster ID",
		Name:     handler.Spec.SourceName,
		Ref:      handler.Auth.ClusterID,
		Create:   handler.Spec.CreateSource != nil && *handler.Spec.CreateSource,
	}
}

// OpenStackSourceRequest returns the request for an OpenStack integration identified by cloudID.
func OpenStackSourceRequest(name, cloudID string, create bool) SourceRequest {
	return SourceRequest{
		TypeName: OpenStackSourceType,
		Label:    "OpenStack",
		RefLabel: "Cloud ID",
		Name:     name,
		Ref:      cloudID,
		Create:   create,
	}
}

type SourceHandler struct {
	APIURL string
	Auth   *crhchttp.AuthConfig
	Spec   metricscfgv1beta1.CloudDotRedHatSourceStatus
}

func (s *sourceGetReq) getRequest(handler *SourceHandler) ([]byte, error) {
	log := log.WithName("getRequest")
	uri := s.root + s.endpoint
	if err := crhchttp.ValidateFinalURL(handler.APIURL, uri); err != nil {
		return nil, fmt.Errorf("refusing request for %s from Sources API: sources_path: %w", s.errKey, err)
	}
	req, err := crhchttp.SetupRequest(handler.Auth, "", "GET", uri, &bytes.Buffer{})
	if err != nil {
		return nil, fmt.Errorf("failed to construct request for %s from Sources API: %v", s.errKey, err)
	}

	q := req.URL.Query()
	for k, v := range s.queries {
		q.Add(k, v)
	}
	req.URL.RawQuery = q.Encode()

	log.Info("GET Request - " + req.URL.Path)
	return doRequest(handler, req, s.client, s.errKey)
}

func (s *sourcePostReq) jsonRequest(handler *SourceHandler) ([]byte, error) {
	log := log.WithName("jsonRequest")
	uri := s.root + s.endpoint
	if err := crhchttp.ValidateFinalURL(handler.APIURL, uri); err != nil {
		return nil, fmt.Errorf("refusing request for %s with the Sources API: sources_path: %w", s.errKey, err)
	}
	jsonValue, err := json.Marshal(s.values)
	if err != nil {
		return nil, fmt.Errorf("failed to construct body for call to create an Integration with the Sources API: %v", err)
	}
	req, err := crhchttp.SetupRequest(handler.Auth, "application/json", "POST", uri, bytes.NewBuffer(jsonValue))
	if err != nil {
		return nil, fmt.Errorf("failed to construct request for %s from Sources API: %v", s.errKey, err)
	}

	log.Info("POST Request - " + req.URL.Path)
	return doRequest(handler, req, s.client, s.errKey)
}

func doRequest(handler *SourceHandler, r *http.Request, client crhchttp.HTTPClient, errKey string) ([]byte, error) {
	log := log.WithName("doRequest")
	resp, err := client.Do(r)
	if err != nil {
		return nil, fmt.Errorf("failed request to Sources API (%s) for %s: %v", r.URL.Path, errKey, err)
	}
	defer resp.Body.Close()

	respMsg := fmt.Sprintf("HTTP Response Status: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	log.Info(respMsg)

	byteBody, err := crhchttp.ProcessResponse(resp)
	if err != nil {
		return nil, fmt.Errorf("failed to process the response for %s: %v", errKey, err)
	}

	return byteBody, nil
}

// GetSourceTypeID Request the source type ID for OpenShift
func GetSourceTypeID(handler *SourceHandler, client crhchttp.HTTPClient) (string, error) {
	return GetSourceTypeIDByName(handler, client, OpenShiftSourceType, "OpenShift")
}

// GetSourceTypeIDByName Request the source type ID for the given source type name
func GetSourceTypeIDByName(handler *SourceHandler, client crhchttp.HTTPClient, typeName, label string) (string, error) {
	log := log.WithName("GetSourceTypeID")
	request := &sourceGetReq{
		client:   client,
		root:     handler.APIURL + handler.Spec.SourcesAPIPath,
		endpoint: SourceTypesEndpoint,
		queries:  map[string]string{NameFilterQueryParam: typeName},
		errKey:   label + " source type lookup",
	}

	// Get Source Type ID
	// https://console.redhat.com/api/sources/v1.0/source_types?filter[name]=openshift
	bodyBytes, err := request.getRequest(handler)
	if err != nil {
		return "", err
	}

	var data SourceTypeResponse
	err = json.Unmarshal(bodyBytes, &data)
	if err != nil {
		log.Error(err, "could not parse output of response")
		return "", fmt.Errorf("failed to parse %s source type response from Sources API: %v", label, err)
	}

	if data.Meta.Count != 1 {
		err = fmt.Errorf("the %s source type was not found, response count was %d", typeName, data.Meta.Count)
		log.Error(err, "unexpected response from source type API")
		return "", fmt.Errorf("failed to obtain the source type ID for %s: %v", label, err)
	}

	return data.Data[0].ID, nil
}

// GetSources does a basic get request to the sources endpoint
func GetSources(handler *SourceHandler, client crhchttp.HTTPClient) ([]byte, error) {
	request := &sourceGetReq{
		client:   client,
		root:     handler.APIURL + handler.Spec.SourcesAPIPath,
		endpoint: SourcesEndpoint,
		errKey:   "validating auth credentials",
	}

	// https://console.redhat.com/api/sources/v1.0/sources
	return request.getRequest(handler)
}

// CheckSourceExists Determine if the source exists with given parameters
func CheckSourceExists(handler *SourceHandler, client crhchttp.HTTPClient, sourceTypeID, name, sourceRef string) (*SourceItem, error) {
	log := log.WithName("CheckSourceExists")
	request := &sourceGetReq{
		client:   client,
		root:     handler.APIURL + handler.Spec.SourcesAPIPath,
		endpoint: SourcesEndpoint,
		errKey:   "obtaining the OpenShift source",
	}
	queries := map[string]string{}
	if name != "" {
		queries[NameFilterQueryParam] = name
	}
	if sourceRef != "" {
		queries[SourceRefFilterQueryParam] = sourceRef
	}
	if sourceTypeID != "" {
		queries[SourceTypeIDFilterQueryParam] = sourceTypeID
	}
	request.queries = queries

	// Check if Source exists already
	// https://console.redhat.com/api/sources/v1.0/sources?filter[source_type_id]=1&filter[source_ref]=eb93b259-1369-4f90-88ce-e68c6ba879a9&filter[name]=OpenShift%20on%20Azure
	bodyBytes, err := request.getRequest(handler)
	if err != nil {
		return nil, err
	}

	var data SourceResponse
	err = json.Unmarshal(bodyBytes, &data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse OpenShift source response from Sources API: %v", err)
	}

	if data.Meta.Count != 1 {
		log.Info("source does not exist")
		return nil, nil
	}

	if len(data.Data) != 1 || data.Data[0].ID == "" {
		return nil, fmt.Errorf("expected a single source with an ID from Sources API")
	}
	return &data.Data[0], nil
}

// GetApplicationTypeID Request the application type ID for Cost Management
func GetApplicationTypeID(handler *SourceHandler, client crhchttp.HTTPClient) (string, error) {
	log := log.WithName("GetApplicationTypeID")
	request := &sourceGetReq{
		client:   client,
		root:     handler.APIURL + handler.Spec.SourcesAPIPath,
		endpoint: ApplicationTypesEndpoint,
		queries:  map[string]string{NameFilterQueryParam: CostManagementAppType},
		errKey:   "application type lookup",
	}

	// Get Application Type ID
	// https://console.redhat.com/api/sources/v1.0/application_types?filter[name]=/insights/platform/cost-management
	bodyBytes, err := request.getRequest(handler)
	if err != nil {
		return "", err
	}

	var data ApplicationTypeResponse
	err = json.Unmarshal(bodyBytes, &data)
	if err != nil {
		log.Error(err, "could not parse output of response")
		return "", fmt.Errorf("failed to parse Cost Management application type response from Sources API: %v", err)
	}

	if data.Meta.Count != 1 {
		err = fmt.Errorf("the cost management application type was not found, response count was %d", data.Meta.Count)
		log.Error(err, "unexpected response from application type API")
		return "", fmt.Errorf("failed to obtain the application type ID for Cost Management: %v", err)
	}

	if len(data.Data) != 1 || data.Data[0].ID == "" {
		return "", fmt.Errorf("expected a single Cost Management application type with an ID from Sources API")
	}
	return data.Data[0].ID, nil
}

// PostSource Creates a source with the provided name and cluster ID
func PostSource(handler *SourceHandler, client crhchttp.HTTPClient, sourceTypeID string) (*SourceItem, error) {
	return postSource(handler, client, sourceTypeID, OpenShiftSourceRequest(handler))
}

func postSource(handler *SourceHandler, client crhchttp.HTTPClient, sourceTypeID string, req SourceRequest) (*SourceItem, error) {
	log := log.WithName("PostSource")
	request := &sourcePostReq{
		client:   client,
		root:     handler.APIURL + handler.Spec.SourcesAPIPath,
		endpoint: SourcesEndpoint,
		values:   map[string]string{"source_type_id": sourceTypeID, "name": req.Name, "source_ref": req.Ref},
		errKey:   "creating the " + req.Label + " source",
	}

	// Post Source
	// https://console.redhat.com/api/sources/v1.0/sources
	// BODY:
	// {"source_type_id": "1", "name": "source_name", "source_ref": "clusterId"}
	bodyBytes, err := request.jsonRequest(handler)
	if err != nil {
		return nil, err
	}

	var data SourceItem
	err = json.Unmarshal(bodyBytes, &data)
	if err != nil {
		log.Error(err, "could not parse output of response")
		return nil, fmt.Errorf("failed to parse Source response from Sources API: %v", err)
	}
	return &data, nil
}

// PostApplication Associate a source with an application
func PostApplication(handler *SourceHandler, client crhchttp.HTTPClient, source *SourceItem, appTypeID string) error {
	return postApplication(handler, client, source, appTypeID, "OpenShift")
}

func postApplication(handler *SourceHandler, client crhchttp.HTTPClient, source *SourceItem, appTypeID, label string) error {
	request := &sourcePostReq{
		client:   client,
		root:     handler.APIURL + handler.Spec.SourcesAPIPath,
		endpoint: ApplicationsEndpoint,
		values:   map[string]string{"source_id": source.ID, "application_type_id": appTypeID},
		errKey:   "creating the " + label + " source with the Cost Management application",
	}

	// Post Source
	// https://console.redhat.com/api/sources/v1.0/applications
	// BODY:
	// {"source_id": "source", "application_type_id": "app_type"}
	_, err := request.jsonRequest(handler)
	if err != nil {
		return err
	}

	return nil
}

// A source and its application are created separately. A source alone does not
// mean that the cloud is registered with Cost Management.
func ensureOpenStackApplication(handler *SourceHandler, client crhchttp.HTTPClient, source *SourceItem, req SourceRequest) error {
	appTypeID, err := GetApplicationTypeID(handler, client)
	if err != nil {
		return err
	}
	request := sourceGetReq{
		client:   client,
		root:     handler.APIURL + handler.Spec.SourcesAPIPath,
		endpoint: ApplicationsEndpoint,
		queries: map[string]string{
			"filter[source_id]":           source.ID,
			"filter[application_type_id]": appTypeID,
		},
		errKey: "checking the OpenStack source's Cost Management application",
	}
	body, err := request.getRequest(handler)
	if err != nil {
		return err
	}
	var result struct {
		Meta struct{ Count *int }
		Data []struct {
			SourceID          string `json:"source_id"`
			ApplicationTypeID string `json:"application_type_id"`
		}
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("failed to parse Cost Management applications response: %w", err)
	}
	for _, app := range result.Data {
		if app.SourceID == source.ID && app.ApplicationTypeID == appTypeID {
			return nil
		}
	}
	if result.Meta.Count == nil || *result.Meta.Count != 0 || result.Data == nil || len(result.Data) != 0 {
		return fmt.Errorf("unexpected Cost Management applications response for OpenStack source %s", source.ID)
	}
	if !req.Create {
		return fmt.Errorf("OpenStack source for Cloud ID %s is not associated with Cost Management", req.Ref)
	}
	return postApplication(handler, client, source, appTypeID, req.Label)
}

// SourceCreate Creates a source with the provided name and cluster ID
func SourceCreate(handler *SourceHandler, client crhchttp.HTTPClient, sourceTypeID string) (*SourceItem, error) {
	return sourceCreate(handler, client, sourceTypeID, OpenShiftSourceRequest(handler))
}

func sourceCreate(handler *SourceHandler, client crhchttp.HTTPClient, sourceTypeID string, req SourceRequest) (*SourceItem, error) {
	log := log.WithName("SourceGetOrCreate")

	// Get App Type ID
	appTypeID, err := GetApplicationTypeID(handler, client)
	if err != nil {
		return nil, err
	}
	log.Info("cost Management application type is " + appTypeID)

	// Create the source
	s, err := postSource(handler, client, sourceTypeID, req)
	if err == nil {
		// Associate the source with Cost Management
		err = postApplication(handler, client, s, appTypeID, req.Label)
	}

	return s, err
}

// SourceGetOrCreate Check if the OpenShift source exists, if not create the source if specified
func SourceGetOrCreate(handler *SourceHandler, client crhchttp.HTTPClient) (bool, metav1.Time, error) {
	return SourceGetOrCreateFor(handler, client, OpenShiftSourceRequest(handler))
}

// SourceGetOrCreateFor Check if the requested source exists, if not create the source if specified
func SourceGetOrCreateFor(handler *SourceHandler, client crhchttp.HTTPClient, req SourceRequest) (bool, metav1.Time, error) {
	log := log.WithName("SourceGetOrCreate")
	currentTime := metav1.Now()

	// Get Source Type ID
	sourceTypeID, err := GetSourceTypeIDByName(handler, client, req.TypeName, req.Label)
	if err != nil {
		return false, currentTime, err
	}
	log.Info(req.Label + " source type is " + sourceTypeID)

	// Check if Source exists already
	source, err := CheckSourceExists(handler, client, sourceTypeID, req.Name, req.Ref)
	if err != nil {
		return false, currentTime, err
	}
	if source != nil {
		if req.TypeName == OpenStackSourceType {
			if err := ensureOpenStackApplication(handler, client, source, req); err != nil {
				return false, currentTime, err
			}
		}
		return true, metav1.Now(), nil
	}
	log.Info("create source = " + strconv.FormatBool(req.Create))
	var msg string
	if req.Name == "" {
		msg = fmt.Sprintf("No %s source registered with %s %s.", req.Label, req.RefLabel, req.Ref)
	} else {
		msg = fmt.Sprintf("No %s source registered with name %s and %s %s.", req.Label, req.Name, req.RefLabel, req.Ref)
	}
	if !req.Create {
		return false, metav1.Now(), fmt.Errorf("%s", msg)
	}
	if req.Name == "" {
		return false, metav1.Now(), fmt.Errorf("%s A source name is required to create it", msg)
	}
	log.Info(msg)

	// Check if the source_ref is registered
	source, err = CheckSourceExists(handler, client, sourceTypeID, "", req.Ref)
	if err != nil {
		return false, currentTime, err
	}
	if source != nil {
		errMsg := fmt.Sprintf("This %s may already be registered because an %s source with %s %s is already registered with a different name (%s).",
			sourceSubject(req), req.Label, req.RefLabel, req.Ref, source.Name)
		log.Info(errMsg)
		return false, metav1.Now(), fmt.Errorf("%s", errMsg)
	}

	// Check if source name is already in use
	source, err = CheckSourceExists(handler, client, "", req.Name, "")
	if err != nil {
		return false, currentTime, err
	}
	if source != nil {
		var errMsg string
		if source.SourceTypeID != sourceTypeID {
			errMsg = fmt.Sprintf("A non-%s source with name %s is already registered. Source names must be unique.", req.Label, req.Name)
		} else {
			errMsg = fmt.Sprintf("An %s source with name %s is registered with a different %s identifier of %s."+
				" Another %s may already be registered with this name. Source names must be unique.",
				req.Label, req.Name, sourceSubject(req), source.SourceRef, sourceSubject(req))
		}
		log.Info(errMsg)
		return false, metav1.Now(), fmt.Errorf("%s", errMsg)
	}

	// No source is registered with this name
	// No source of this type is registered with this source_ref
	log.Info(fmt.Sprintf("attempting to create %s source registered with name %s and %s %s.", req.Label, req.Name, req.RefLabel, req.Ref))

	// Create the source
	_, err = sourceCreate(handler, client, sourceTypeID, req)
	if err != nil {
		return false, metav1.Now(), err
	}

	return true, metav1.Now(), nil
}

// sourceSubject returns what a source of the request type represents, used in messages.
func sourceSubject(req SourceRequest) string {
	if req.TypeName == OpenStackSourceType {
		return "cloud"
	}
	return "cluster"
}
