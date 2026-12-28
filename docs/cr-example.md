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
    upload_timeout: int # default=180, 1 to 1200 whole seconds per report upload
    upload_wait: int # time to wait before uploading
    upload_cycle: int # default=360 , time in minutes between uploads
    upload_toggle: bool # default=true, turn upload on or off -> true means upload, false means do not upload
```

## On-premises upload timeout

SaaS deployments can leave the default of 180 seconds. On-premises, set `spec.upload.upload_timeout` on each reporting cluster to match the Koku Service Operator (KSO) sizing profile of the receiving cluster (`spec.auth.envoy.ingressTimeout`).

| KSO profile | Recommended `upload_timeout` (seconds) |
| --- | ---: |
| small, medium | 180 |
| large, xlarge | 600 |

If you override the KSO upload route timeout, set `upload_timeout` to at least that duration, rounded up to whole seconds. Check the installed KSO schema for the field name (`spec.auth.envoy.uploadTimeout` or `spec.auth.envoy.ingressTimeout`). CMMO accepts 1 to 1200 seconds per report. Keep the KSO upload route timeout within that limit and the OpenShift Route (HAProxy) timeout at least as long as the CMMO timeout.

To raise the HAProxy timeout, set `spec.gatewayRoute.annotations["haproxy.router.openshift.io/timeout"]` on the receiving cluster's `CostManagementServiceConfig`. KSO can overwrite direct changes to the generated Route during reconciliation. For example, if the KSO upload route timeout is `900s`, add the following annotation to the existing `CostManagementServiceConfig` and set `upload_timeout: 900` on reporting clusters.

```yaml
spec:
  gatewayRoute:
    annotations:
      haproxy.router.openshift.io/timeout: "900s"
```

For a large profile with the default Route timeout, use the following setting in `CostManagementMetricsConfig`.

```yaml
spec:
  upload:
    upload_timeout: 600
```

Check `status.upload.upload_timeout` for the effective value. The timer covers sending one archive and reading the response. If it expires after Koku has staged the archive, the operator retains the file and records `status.upload.last_upload_attempt_time`. The same archive is not posted again until 5 minutes have elapsed since that attempt, even if a status update retriggers reconcile immediately. The setting leaves the pre-upload wait, upload schedule, Prometheus queries, Sources requests and authentication unchanged.

## Upgrading from an earlier operator version

The 180-second default only applies when `spec.upload.upload_timeout` is absent from the CR. A `CostManagementMetricsConfig` created under an earlier operator stores its previous value (30) in `spec.upload.upload_timeout`, and the operator keeps honoring any stored positive value after the upgrade. A CR created after the upgrade, or after the stored field is cleared, gets the new default.

After upgrading the operator and its CRD, check the effective timeout on each reporting cluster:

```
kubectl get costmanagementmetricsconfig <name> -o jsonpath='{.status.upload.upload_timeout}'
```

If the value is still `30` and that is not an intentional override, either remove the field from `spec.upload` to adopt the new default of 180, or set it explicitly — for on-premises clusters, to the value recommended for the receiving KSO profile above. An explicit value takes precedence over the default, so deliberate overrides survive the upgrade unchanged.
