//
// Copyright 2021 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0
//

package v1beta1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

const (
	// CertIgnore allows certificate validation to be bypassed.
	CertIgnore bool = false

	// CertCheck allows certificate validation to occur.
	CertCheck bool = true

	// UploadOn sets the operator to upload to console.redhat.com.
	UploadOn bool = true

	// UploadOff sets the operator to not upload to console.redhat.com.
	UploadOff bool = false

	//UploadCycle sets the default cycle to be 360 minutes (6 hours).
	UploadSchedule int64 = 360

	//SourceCheckSchedule sets the default cycle to be 1440 minutes (24 hours).
	SourceCheckSchedule int64 = 1440

	//PackagingMaxSize sets the default max file size to be 100 MB
	PackagingMaxSize int64 = 100
)

// AuthenticationType describes how the upload will be handled.
// Only one of the following authentication types may be specified.
// If none of the following types are specified, the default one
// is Token.
// +kubebuilder:validation:Enum=token;basic;service-account
type AuthenticationType string

const (
	// Basic allows upload of data using basic authentication.
	Basic AuthenticationType = "basic"

	// Token allows upload of data using token authentication.
	Token AuthenticationType = "token"

	// ServiceAccount allow upload of data using service account authentication
	ServiceAccount AuthenticationType = "service-account"
)

// EmbeddedObjectMetadata contains a subset of the fields included in k8s.io/apimachinery/pkg/apis/meta/v1.ObjectMeta
// Only fields which are relevant to embedded resources are included.
type EmbeddedObjectMetadata struct {
	// Name must be unique within a namespace. Is required when creating resources, although
	// some resources may allow a client to request the generation of an appropriate name
	// automatically. Name is primarily intended for creation idempotence and configuration
	// definition.
	// Cannot be updated.
	// More info: http://kubernetes.io/docs/user-guide/identifiers#names
	// +optional
	Name string `json:"name,omitempty" protobuf:"bytes,1,opt,name=name"`

	// Map of string keys and values that can be used to organize and categorize
	// (scope and select) objects. May match selectors of replication controllers
	// and services.
	// More info: http://kubernetes.io/docs/user-guide/labels
	// +optional
	Labels map[string]string `json:"labels,omitempty" protobuf:"bytes,11,rep,name=labels"`

	// Annotations is an unstructured key value map stored with a resource that may be
	// set by external tools to store and retrieve arbitrary metadata. They are not
	// queryable and should be preserved when modifying objects.
	// More info: http://kubernetes.io/docs/user-guide/annotations
	// +optional
	Annotations map[string]string `json:"annotations,omitempty" protobuf:"bytes,12,rep,name=annotations"`
}

// EmbeddedPersistentVolumeClaim is an embedded version of k8s.io/api/core/v1.PersistentVolumeClaim.
// It contains TypeMeta and a reduced ObjectMeta.
type EmbeddedPersistentVolumeClaim struct {
	metav1.TypeMeta `json:",inline"`

	// EmbeddedMetadata contains metadata relevant to an EmbeddedResource.
	EmbeddedObjectMetadata `json:"metadata,omitempty" protobuf:"bytes,1,opt,name=metadata"`

	// Spec defines the desired characteristics of a volume requested by a pod author.
	// More info: https://kubernetes.io/docs/concepts/storage/persistent-volumes#persistentvolumeclaims
	// +optional
	Spec corev1.PersistentVolumeClaimSpec `json:"spec,omitempty" protobuf:"bytes,2,opt,name=spec"`
}

// AuthenticationSpec defines the desired state of Authentication object in the CostManagementMetricsConfigSpec.
type AuthenticationSpec struct {

	// AuthType is a field of CostManagementMetricsConfig to represent the authentication type to be used basic, service-account or token.
	// Valid values are:
	// - "basic" (deprecated) : Enables authentication using user and password from authentication secret.
	// - "service-account" : Enables authentication using client_id and client_secret from the secret containing service account information.
	// - "token" (default): Uses the cluster pull-secret token for Red Hat endpoints or the named token from the named Secret for a custom HTTPS api_url.
	// +kubebuilder:default="token"
	AuthType AuthenticationType `json:"type"`

	// AuthenticationSecretName is a field of CostManagementMetricsConfig to represent the secret used for uploads.
	// For basic authentication the secret holds `username` and `password`; for service-account authentication
	// `client_id` and `client_secret`; for token authentication against a custom api_url it holds `token`.
	// +optional
	AuthenticationSecretName string `json:"secret_name,omitempty"`

	// TokenURL is the OAuth2 token endpoint used for service-account authentication.
	// Override this when uploading to a non-Red Hat Cost Management deployment (for example a
	// self-hosted identity provider). Leave unset to use Red Hat SSO.
	// The default is `https://sso.redhat.com/auth/realms/redhat-external/protocol/openid-connect/token`.
	// +kubebuilder:default=`https://sso.redhat.com/auth/realms/redhat-external/protocol/openid-connect/token`
	TokenURL string `json:"token_url,omitempty"`
}

// PackagingSpec defines the desired state of the Packaging object in the CostManagementMetricsConfigSpec.
type PackagingSpec struct {

	// MaxSize is a field of CostManagementMetricsConfig to represent the max file size in megabytes that will be compressed for upload to Ingress.
	// The default is 100.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=100
	MaxSize int64 `json:"max_size_MB"`

	// MaxReports is a field of CostManagementMetricsConfig to represent the maximum number of reports to store.
	// The default is 30 reports which corresponds to approximately 7 days worth of data given the other default values.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=30
	MaxReports int64 `json:"max_reports_to_store"`
}

// UploadSpec defines the desired state of Authentication object in the CostManagementMetricsConfigSpec.
type UploadSpec struct {

	// IngressAPIPath is the URL path of the Ingress upload API, appended to api_url.
	// Override when the target deployment uses a non-default Ingress path.
	// The default is `/api/ingress/v1/upload`.
	// +kubebuilder:default=`/api/ingress/v1/upload`
	IngressAPIPath string `json:"ingress_path"`

	// UploadTimeout is the time limit in seconds for each report upload, including
	// sending the archive and reading the response. The default is 30 seconds.
	// The maximum is 1200 seconds (20 minutes).
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1200
	// +kubebuilder:default=30
	UploadTimeout *int64 `json:"upload_timeout,omitempty"`

	// UploadWait is a field of CostManagementMetricsConfig to represent the time to wait before sending an upload.
	// +optional
	// +kubebuilder:validation:Minimum=0
	UploadWait *int64 `json:"upload_wait,omitempty"`

	// UploadCycle is a field of CostManagementMetricsConfig to represent the number of minutes between each upload schedule.
	// The default is 360 min (6 hours).
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=360
	UploadCycle *int64 `json:"upload_cycle"`

	// UploadToggle is a field of CostManagementMetricsConfig to represent if the operator is installed in a restricted-network.
	// If `false`, the operator will not upload to console.redhat.com or check/create sources.
	// The default is true.
	// +kubebuilder:default=true
	UploadToggle *bool `json:"upload_toggle"`

	// ValidateCert is a field of CostManagementMetricsConfig to represent if the Ingress endpoint must be certificate validated.
	// +kubebuilder:default=true
	ValidateCert *bool `json:"validate_cert"`
}

// PrometheusSpec defines the desired state of PrometheusConfig object in the CostManagementMetricsConfigSpec.
type PrometheusSpec struct {

	// ContextTimeout is a field of CostManagementMetricsConfig to represent how long a query to prometheus should run in seconds before timing out.
	// The default is 120 seconds.
	// +kubebuilder:validation:Minimum=10
	// +kubebuilder:validation:Maximum=180
	// +kubebuilder:default=120
	ContextTimeout *int64 `json:"context_timeout,omitempty"`

	// CollectPreviousData is a field of CostManagementMetricsConfig to represent whether or not the operator will gather previous data upon CostManagementMetricsConfig
	// creation. This toggle only changes operator behavior when a new CostManagementMetricsConfig is created. When `true`, the operator will gather all
	// existing Prometheus data for the current month. The default is true.
	// +kubebuilder:default=true
	CollectPreviousData *bool `json:"collect_previous_data,omitempty"`

	// DisableMetricsCollectionCostManagement is a field of CostManagementMetricsConfig to represent whether or not the operator will generate
	// reports for cost-management metrics. The default is false.
	// +kubebuilder:default=false
	DisableMetricsCollectionCostManagement *bool `json:"disable_metrics_collection_cost_management,omitempty"`

	// DisableMetricsCollectionResourceOptimization is a field of CostManagementMetricsConfig to represent whether or not the operator will generate
	// reports for resource-optimization metrics. The default is false.
	// +kubebuilder:default=false
	DisableMetricsCollectionResourceOptimization *bool `json:"disable_metrics_collection_resource_optimization,omitempty"`

	// SvcAddress is the thanos-querier service URL used to query Prometheus metrics.
	// Only the in-cluster OpenShift monitoring thanos-querier hosts are accepted
	// (`thanos-querier.openshift-monitoring.svc` or `.svc.cluster.local`).
	// The default is `https://thanos-querier.openshift-monitoring.svc:9091`.
	// +kubebuilder:default=`https://thanos-querier.openshift-monitoring.svc:9091`
	SvcAddress string `json:"service_address"`

	// SkipTLSVerification is deprecated and ignored. The thanos-querier TLS certificate is always
	// verified because the connection carries the operator's service account token.
	// The field is kept for backward compatibility.
	// +kubebuilder:default=false
	SkipTLSVerification *bool `json:"skip_tls_verification"`
}

// OpenStackCASecretRef references a key in a Secret that holds a PEM encoded CA bundle.
type OpenStackCASecretRef struct {
	// Name is the name of the Secret.
	Name string `json:"name"`

	// Namespace is the namespace of the Secret. Defaults to the operator namespace.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Key is the key inside the Secret that holds the CA bundle. The default is `ca.crt`.
	// +kubebuilder:default=`ca.crt`
	// +optional
	Key string `json:"key,omitempty"`
}

// OpenStackPrometheusSpec defines an optional second Prometheus holding RHOSO telemetry (ceilometer_*) metrics.
type OpenStackPrometheusSpec struct {

	// CloudID identifies this OpenStack cloud in cost management. OpenStack reports are uploaded in their own
	// payload using this value as the manifest cluster_id, so it must match the source_ref of the OpenStack
	// integration created in cost management. It must differ from the OpenShift cluster ID.
	// +kubebuilder:validation:MinLength=1
	CloudID string `json:"cloud_id"`

	// SourceName is the name of the OpenStack integration in cost management. It is used, together with
	// cloud_id, to verify the integration exists and, when create_source is true, to create it.
	// +optional
	SourceName string `json:"source_name,omitempty"`

	// CreateSource controls whether the operator creates the OpenStack integration in cost management
	// when it does not exist. Requires source_name. The default is false.
	// +kubebuilder:default=false
	// +optional
	CreateSource *bool `json:"create_source,omitempty"`

	// SvcAddress is the https URL of the RHOSO telemetry Prometheus, for example
	// `https://metric-storage-prometheus.openstack.svc:9090`. Only in-cluster service hosts
	// (`*.svc` or `*.svc.cluster.local`) are accepted. No credentials are sent to this endpoint.
	SvcAddress string `json:"service_address"`

	// CASecretRef references the Secret containing the CA bundle used to verify the endpoint certificate,
	// for example the `rootca-internal` Secret in the `openstack` namespace.
	// +optional
	CASecretRef *OpenStackCASecretRef `json:"ca_secret_ref,omitempty"`

	// SkipTLSVerification controls whether the endpoint TLS certificate is verified. The default is false.
	// +kubebuilder:default=false
	// +optional
	SkipTLSVerification *bool `json:"skip_tls_verification,omitempty"`
}

// CloudDotRedHatSourceSpec defines the desired state of CloudDotRedHatSource object in the CostManagementMetricsConfigSpec.
type CloudDotRedHatSourceSpec struct {

	// sources_path is the URL path prefix of the Sources API, appended to api_url.
	// Override when the target deployment uses a non-default Sources API path.
	// The default is `/api/sources/v1.0/`.
	// +kubebuilder:default=`/api/sources/v1.0/`
	SourcesAPIPath string `json:"sources_path"`

	// name is the desired name of the integration to create on console.redhat.com.
	// +optional
	SourceName string `json:"name,omitempty"`

	// create_source toggles the creation of the integration on console.redhat.com.
	// +kubebuilder:default=false
	CreateSource *bool `json:"create_source"`

	// check_cycle is the number of minutes between each integration status check on console.redhat.com.
	// The default is 1440 min (24 hours).
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=1440
	CheckCycle *int64 `json:"check_cycle"`
}

// CostManagementMetricsConfigSpec defines the desired state of CostManagementMetricsConfig.
type CostManagementMetricsConfigSpec struct {
	// +kubebuilder:validation:preserveUnknownFields=false

	// ClusterID is a field of CostManagementMetricsConfig to represent the cluster UUID. Normally this value should not be
	// specified. Only set this value if the clusterID cannot be obtained from the ClusterVersion.
	// +optional
	ClusterID string `json:"clusterID,omitempty"`

	// ClusterVersion is a field of CostManagementMetricsConfig to represent the cluster version. Normally this value should not be
	// specified. Only set this value if the clusterVersion cannot be obtained from the ClusterVersion.
	// +optional
	ClusterVersion string `json:"clusterVersion,omitempty"`

	// APIURL is the base URL for Cost Management API and Ingress interaction.
	// Override this to target a non-Red Hat Cost Management deployment (for example an
	// on-prem Ingress/API endpoint). Leave unset to use Red Hat hosted Cost Management.
	// For a custom api_url use service-account authentication, or HTTPS with token authentication
	// and authentication.secret_name referencing a Secret with a token key.
	// The default is `https://console.redhat.com`.
	// +kubebuilder:default=`https://console.redhat.com`
	APIURL string `json:"api_url,omitempty"`

	// Authentication is a field of CostManagementMetricsConfig to represent the authentication object.
	Authentication AuthenticationSpec `json:"authentication"`

	//Packaging is a field of CostManagementMetricsConfig to represent the packaging object.
	Packaging PackagingSpec `json:"packaging"`

	// Upload is a field of CostManagementMetricsConfig to represent the upload object.
	Upload UploadSpec `json:"upload"`

	// PrometheusConfig is a field of CostManagementMetricsConfig to represent the configuration of Prometheus connection.
	PrometheusConfig PrometheusSpec `json:"prometheus_config"`

	// OpenStackPrometheusConfigs configures the telemetry Prometheus of each OpenStack cloud running on the
	// cluster. Every entry must have a unique cloud_id and is uploaded as its own payload.
	// +optional
	// +listType=map
	// +listMapKey=cloud_id
	OpenStackPrometheusConfigs []OpenStackPrometheusSpec `json:"openstack_prometheus_configs,omitempty"`

	// source represents the desired integration on console.redhat.com.
	Source CloudDotRedHatSourceSpec `json:"source"`

	// VolumeClaimTemplate is a field of CostManagementMetricsConfig to represent a PVC template.
	VolumeClaimTemplate *EmbeddedPersistentVolumeClaim `json:"volume_claim_template,omitempty"`
}

// AuthenticationStatus defines the desired state of Authentication object in the CostManagementMetricsConfigStatus.
type AuthenticationStatus struct {

	// AuthType is a field of CostManagementMetricsConfig to represent the authentication type to be used basic, service-account or token.
	AuthType AuthenticationType `json:"type,omitempty"`

	// AuthenticationSecretName is a field of CostManagementMetricsConfig to represent the secret with the user and password used for uploads.
	AuthenticationSecretName string `json:"secret_name,omitempty"`

	// AuthenticationCredentialsFound is a field of CostManagementMetricsConfig to represent if used for uploads were found.
	AuthenticationCredentialsFound *bool `json:"credentials_found,omitempty"`

	// ValidBasicAuth is a field of CostManagementMetricsConfig to represent if the given basic auth credentials are valid.
	ValidBasicAuth *bool `json:"valid_basic_auth,omitempty"`

	// AuthErrorMessage is a field of CostManagementMetricsConfig to represent an `invalid credentials` error message.
	AuthErrorMessage string `json:"error,omitempty"`

	// LastVerificationTime is a field of CostManagementMetricsConfig to represent the last time credentials were verified.
	// +nullable
	LastVerificationTime *metav1.Time `json:"last_credential_verification_time,omitempty"`

	// TokenURL is a field of CostManagementMetricsConfig to represent the url used to generate a service account token.
	TokenURL string `json:"token_url,omitempty"`

	// DeprecationNotice is a field of CostManagementMetricsConfig to represent a deprecation notice.
	DeprecationNotice string `json:"deprecation_notice,omitempty"`
}

// PackagingStatus defines the observed state of the Packing object in the CostManagementMetricsConfigStatus.
type PackagingStatus struct {

	// LastSuccessfulPackagingTime is a field of CostManagementMetricsConfig that shows the time of the last successful file packaging.
	// +nullable
	LastSuccessfulPackagingTime metav1.Time `json:"last_successful_packaging_time,omitempty"`

	// MaxReports is a field of CostManagementMetricsConfig to represent the maximum number of reports to store.
	MaxReports *int64 `json:"max_reports_to_store,omitempty"`

	// MaxSize is a field of CostManagementMetricsConfig to represent the max file size in megabytes that will be compressed for upload to Ingress.
	MaxSize *int64 `json:"max_size_MB,omitempty"`

	// PackagedFiles is a field of CostManagementMetricsConfig to represent the list of file packages in storage.
	PackagedFiles []string `json:"packaged_files,omitempty"`

	// PackagingError is a field of CostManagementMetricsConfig to represent the error encountered packaging the reports.
	PackagingError string `json:"error,omitempty"`

	// ReportCount is a field of CostManagementMetricsConfig to represent the number of reports in storage.
	ReportCount *int64 `json:"number_reports_stored,omitempty"`
}

// UploadStatus defines the observed state of Upload object in the CostManagementMetricsConfigStatus.
type UploadStatus struct {

	// IngressAPIPath is a field of CostManagementMetricsConfig to represent the path of the Ingress API service.
	// +optional
	IngressAPIPath string `json:"ingress_path,omitempty"`

	// UploadToggle is a field of CostManagementMetricsConfig to represent if the operator should upload to console.redhat.com.
	// The default is true
	UploadToggle *bool `json:"upload,omitempty"`

	// UploadTimeout is the effective time limit in seconds for each report upload.
	UploadTimeout *int64 `json:"upload_timeout,omitempty"`

	// UploadWait is a field of CostManagementMetricsConfig to represent the time to wait before sending an upload.
	UploadWait *int64 `json:"upload_wait,omitempty"`

	// UploadCycle is a field of CostManagementMetricsConfig to represent the number of minutes between each upload schedule.
	// The default is 360 min (6 hours).
	UploadCycle *int64 `json:"upload_cycle,omitempty"`

	// UploadError is a field of CostManagementMetricsConfigStatus to represent the error encountered uploading reports.
	// +optional
	UploadError string `json:"error,omitempty"`

	// LastUploadStatus is a field of CostManagementMetricsConfig that shows the http status of the last upload.
	LastUploadStatus string `json:"last_upload_status,omitempty"`

	// LastPayloadName is a field of CostManagementMetricsConfig that shows the name of the last payload file.
	LastPayloadName string `json:"last_payload_name,omitempty"`

	// LastPayloadManifest is a field of CostManagementMetricsConfig that shows the manifestID of the last payload.
	LastPayloadManifestID string `json:"last_payload_manifest_id,omitempty"`

	// LastPayloadRequestID is a field of CostManagementMetricsConfig that shows the insights request id of the last payload.
	LastPayloadRequestID string `json:"last_payload_request_id,omitempty"`

	// LastPayloadFiles is a field of CostManagementMetricsConfig to represent the list of files in the last payload that was sent.
	LastPayloadFiles []string `json:"last_payload_files,omitempty"`

	// LastSuccessfulUploadTime is a field of CostManagementMetricsConfig that shows the time of the last successful upload.
	// +nullable
	LastSuccessfulUploadTime metav1.Time `json:"last_successful_upload_time,omitempty"`

	// ValidateCert is a field of CostManagementMetricsConfig to represent if the Ingress endpoint must be certificate validated.
	ValidateCert *bool `json:"validate_cert,omitempty"`
}

// CloudDotRedHatSourceStatus defines the observed state of CloudDotRedHatSource object in the CostManagementMetricsConfigStatus.
type CloudDotRedHatSourceStatus struct {

	// sources_path is the prefix of the Sources API on console.redhat.com.
	// +optional
	SourcesAPIPath string `json:"sources_path,omitempty"`

	// name represents the name of the integration that the operator attempted to create on console.redhat.com.
	// +optional
	SourceName string `json:"name,omitempty"`

	// source_defined represents whether the defined integration name exists on console.redhat.com.
	// +optional
	SourceDefined *bool `json:"source_defined,omitempty"`

	// create_source represents the toggle used during the creation of the integration on console.redhat.com.
	// An Integration will not be created if upload_toggle is `false`.
	// +optional
	CreateSource *bool `json:"create_source,omitempty"`

	// error represents any errors encountered when creating the integration.
	// +optional
	SourceError string `json:"error,omitempty"`

	// last_check_time is the time that the last integration status check was attempted.
	// +nullable
	LastSourceCheckTime metav1.Time `json:"last_check_time,omitempty"`

	// check_cycle is the number of minutes between each integration status check on console.redhat.com.
	// The default is 1440 min (24 hours).
	CheckCycle *int64 `json:"check_cycle,omitempty"`
}

// PrometheusStatus defines the status for querying prometheus.
type PrometheusStatus struct {

	// PrometheusConfigured is a field of CostManagementMetricsConfigStatus to represent if the operator is configured to connect to prometheus.
	PrometheusConfigured bool `json:"prometheus_configured"`

	// ConfigError is a field of CostManagementMetricsConfigStatus to represent errors during prometheus configuration.
	ConfigError string `json:"configuration_error,omitempty"`

	// PrometheusConnected is a field of CostManagementMetricsConfigStatus to represent if prometheus can be queried.
	PrometheusConnected bool `json:"prometheus_connected"`

	// ContextTimeout is a field of CostManagementMetricsConfigState to represent how long a query to prometheus should run in seconds before timing out.
	ContextTimeout *int64 `json:"context_timeout,omitempty"`

	// ConnectionError is a field of CostManagementMetricsConfigStatus to represent errors during prometheus test query.
	ConnectionError string `json:"prometheus_connection_error,omitempty"`

	// LastQueryStartTime is a field of CostManagementMetricsConfigStatus to represent the last time queries were started.
	// +nullable
	LastQueryStartTime metav1.Time `json:"last_query_start_time,omitempty"`

	// LastQuerySuccessTime is a field of CostManagementMetricsConfigStatus to represent the last time queries were successful.
	// +nullable
	LastQuerySuccessTime metav1.Time `json:"last_query_success_time,omitempty"`

	// PreviousDataCollected is a field of CostManagementMetricsConfigStatus to represent whether or not the operator gathered the available Prometheus
	// data upon CostManagementMetricsConfig creation.
	// +kubebuilder:default=false
	PreviousDataCollected bool `json:"previous_data_collected,omitempty"`

	// DisabledMetricsCollectionCostManagement is a field of CostManagementMetricsConfigStatus to represent whether or not collecting
	// cost-management metrics is disabled. The default is false.
	// +kubebuilder:default=false
	DisabledMetricsCollectionCostManagement *bool `json:"disabled_metrics_collection_cost_management,omitempty"`

	// DisabledMetricsCollectionResourceOptimization is a field of CostManagementMetricsConfigStatus to represent whether or not collecting
	// resource-optimization metrics is disabled. The default is true.
	// +kubebuilder:default=true
	DisabledMetricsCollectionResourceOptimization *bool `json:"disabled_metrics_collection_resource_optimization,omitempty"`

	// SvcAddress is the internal thanos-querier address.
	SvcAddress string `json:"service_address,omitempty"`

	// SkipTLSVerification is a field of CostManagementMetricsConfigStatus. It is always false: the thanos-querier certificate is always verified.
	SkipTLSVerification *bool `json:"skip_tls_verification,omitempty"`
}

// OpenStackPrometheusStatus defines the status for querying the RHOSO telemetry Prometheus.
type OpenStackPrometheusStatus struct {

	// PrometheusConfigured represents if the operator is configured to connect to the OpenStack Prometheus.
	PrometheusConfigured bool `json:"prometheus_configured"`

	// ConfigError represents errors during OpenStack Prometheus configuration.
	ConfigError string `json:"configuration_error,omitempty"`

	// PrometheusConnected represents if the OpenStack Prometheus can be queried.
	PrometheusConnected bool `json:"prometheus_connected"`

	// ConnectionError represents errors during the OpenStack Prometheus test query.
	ConnectionError string `json:"prometheus_connection_error,omitempty"`

	// SvcAddress is the OpenStack Prometheus address in use.
	SvcAddress string `json:"service_address,omitempty"`

	// CloudID is the OpenStack cloud identifier used for OpenStack report payloads.
	CloudID string `json:"cloud_id,omitempty"`

	// SourceDefined represents whether the OpenStack integration exists in cost management.
	// OpenStack reports are only uploaded once it does.
	// +optional
	SourceDefined *bool `json:"source_defined,omitempty"`

	// SourceError represents errors while checking or creating the OpenStack integration.
	// +optional
	SourceError string `json:"source_error,omitempty"`

	// CollectionError represents the last error collecting this cloud's metrics for an hour.
	// A failed cloud is skipped for that hour without blocking the other clouds.
	// +optional
	CollectionError string `json:"collection_error,omitempty"`

	// LastSourceCheckTime represents the last time the OpenStack integration was checked.
	// +nullable
	// +optional
	LastSourceCheckTime metav1.Time `json:"last_source_check_time,omitempty"`
}

// ReportsStatus defines the status for generating reports.
type ReportsStatus struct {

	// ReportMonth is a field of CostManagementMetricsConfigStatus to represent the month for which reports are being generated.
	ReportMonth string `json:"report_month,omitempty"`

	// LastHourQueried is a field of CostManagementMetricsConfigStatus to represent the time range for which metrics were last queried.
	LastHourQueried string `json:"last_hour_queried,omitempty"`

	// DataCollected is a field of CostManagementMetricsConfigStatus to represent whether or not data was collected for the last query.
	DataCollected bool `json:"data_collected,omitempty"`

	// DataCollectionMessage is a field of CostManagementMetricsConfigStatus to represent a message associated with the data_collected status.
	DataCollectionMessage string `json:"data_collection_message,omitempty"`
}

// StorageStatus defines the status for storage.
type StorageStatus struct {

	// VolumeType is the string representation of the volume type.
	VolumeType string `json:"volume_type,omitempty"`

	// VolumeMounted is a bool to indicate if storage volume was mounted.
	VolumeMounted bool `json:"volume_mounted,omitempty"`
}

// CostManagementMetricsConfigStatus defines the observed state of CostManagementMetricsConfig.
type CostManagementMetricsConfigStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	// ClusterID is a field of CostManagementMetricsConfig to represent the cluster UUID.
	ClusterID string `json:"clusterID,omitempty"`

	// ClusterVersion is a field of CostManagementMetricsConfig to represent the cluster version.
	ClusterVersion string `json:"clusterVersion,omitempty"`

	// APIURL is a field of CostManagementMetricsConfig to represent the url of the API endpoint for service interaction.
	// +optional
	APIURL string `json:"api_url,omitempty"`

	// Authentication is a field of CostManagementMetricsConfig to represent the authentication status.
	Authentication AuthenticationStatus `json:"authentication,omitempty"`

	// Packaging is a field of CostManagementMetricsConfig to represent the packaging status
	Packaging PackagingStatus `json:"packaging,omitempty"`

	// Upload is a field of CostManagementMetricsConfig to represent the upload object.
	Upload UploadStatus `json:"upload,omitempty"`

	// OperatorCommit is a field of CostManagementMetricsConfig that shows the commit hash of the operator.
	OperatorCommit string `json:"operator_commit,omitempty"`

	// Prometheus represents the status of premetheus queries.
	Prometheus PrometheusStatus `json:"prometheus,omitempty"`

	// OpenStackPrometheusConfigs reports the status of each configured OpenStack cloud.
	// +optional
	// +listType=atomic
	OpenStackPrometheusConfigs []OpenStackPrometheusStatus `json:"openstack_prometheus_configs,omitempty"`

	// Reports represents the status of report generation.
	Reports ReportsStatus `json:"reports,omitempty"`

	// source represents the observed state of the integration on console.redhat.com.
	// +optional
	Source CloudDotRedHatSourceStatus `json:"source,omitempty"`

	// Storage is a field
	Storage StorageStatus `json:"storage,omitempty"`

	// PersistentVolumeClaim is a field of CostManagementMetricsConfig to represent a PVC.
	PersistentVolumeClaim *EmbeddedPersistentVolumeClaim `json:"persistent_volume_claim,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:storageversion
// +kubebuilder:resource:scope=Namespaced

// CostManagementMetricsConfig is the Schema for the costmanagementmetricsconfig API
type CostManagementMetricsConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   CostManagementMetricsConfigSpec   `json:"spec"`
	Status CostManagementMetricsConfigStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// CostManagementMetricsConfigList contains a list of CostManagementMetricsConfig
type CostManagementMetricsConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []CostManagementMetricsConfig `json:"items"`
}

// +kubebuilder:object:generate:=false
type MetricsConfig = CostManagementMetricsConfig

// +kubebuilder:object:generate:=false
type MetricsConfigSpec = CostManagementMetricsConfigSpec

// +kubebuilder:object:generate:=false
type MetricsConfigStatus = CostManagementMetricsConfigStatus
