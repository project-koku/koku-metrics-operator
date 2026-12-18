The following shows a complete CR and gives a brief description of each spec field. Every `spec` field is optional.

```
apiVersion: costmanagement-metrics-cfg.openshift.io/v1beta1
kind: CostManagementMetricsConfig
metadata:
  name: costmanagementmetricsconfig-sample
spec:
  api_url: string # default=https://console.redhat.com, the url of the API endpoint for service interaction
  clusterID: string # The cluster ID -> the reconciler finds this value if not supplied
  validate_cert: bool # default=true, represent if the Ingress endpoint must be certificate validated
  authentication:
    type: choice (service-account, token) # default=token
    secret_name: string # secret which contains client_id/client_secret for service-account auth
  packaging:
    max_size: int # default=100, max size in Megabytes for packaged files
  prometheus_config:
    service_address: string # default=https://thanos-querier.openshift-monitoring.svc:9091, route to thanos-querier
    skip_tls_verification: bool # deprecated and ignored: TLS verification for prometheus queries is always done
  source:
    sources_path: string # default=/api/sources/v1.0/, path to sources API
    name: string # name of source in console.redhat.com
    create_source: bool # default=false, create the source or not
    check_cycle: int # default=1440, time in minutes to wait between source checks.
  upload: # optional
    ingress_path: string # default=/api/ingress/v1/upload/, the path of the Ingress API service
    upload_timeout: int # default=30, positive whole seconds per report upload
    upload_wait: int # time to wait before uploading
    upload_cycle: int # default=360 , time in minutes between uploads
    upload_toggle: bool # default=true, turn upload on or off -> true means upload, false means do not upload
```

## On-premises upload timeout

Set `spec.upload.upload_timeout` on each reporting cluster. Use the Koku Service Operator (KSO) sizing profile of the receiving cluster.

| KSO profile | Recommended `upload_timeout` (seconds) |
| --- | ---: |
| small, medium | 180 |
| large, xlarge | 600 |

If you override the KSO upload route timeout (`spec.auth.envoy.uploadTimeout`), set `upload_timeout` to at least that duration in whole seconds. Keep it at or below the OpenShift Route (HAProxy) timeout. If the Route timeout is too short, raise `haproxy.router.openshift.io/timeout` on the Route first.

For example, use this setting for the large profile with its default Route timeout.

```yaml
spec:
  upload:
    upload_timeout: 600
```

Check `status.upload.upload_timeout` for the effective value. The timer covers sending one archive and reading the response. If it expires after Koku has staged the archive, the operator retains the file and may upload it again. The setting leaves the pre-upload wait, upload schedule, Prometheus queries, Sources requests and authentication unchanged.
