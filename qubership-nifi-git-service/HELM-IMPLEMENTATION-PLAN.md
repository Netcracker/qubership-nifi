# Helm chart implementation plan

## Goal

Make `qubership-nifi-git-service` deployable through standalone Helm on Kubernetes and OpenShift using the Qubership
Helm chart conventions.
Use the [facade-operator chart](https://github.com/Netcracker/qubership-core-facade-operator/tree/420429c3299401def3e10516224e09c349acc337/helm-templates/facade-operator)
as the reference for the chart layout, deployment parameters, and resource profiles.

## 1. Confirm the application contract

- [x] Verify application settings against [config.go](internal/config/config.go).
- [x] Inspect the HTTP server and shutdown behavior in [main.go](cmd/qubership-nifi-git-service/main.go).
- [x] Verify the container command, port, user, and inherited image working directory from the
  [Dockerfile](Dockerfile) and the pinned base image's OCI metadata.
- [x] Determine the intended image repository and how to supply the release tag.
- [x] Confirm the deployment target. Use standalone Helm on Kubernetes and OpenShift.

### Application contract

| Setting | Contract |
| --- | --- |
| `GIT_PROVIDER` | Required, `github` or `gitlab` |
| `GIT_API_URL` | Required HTTPS API URL with a hostname, without credentials, query, or fragment |
| `GIT_REPOSITORY` | Required provider-specific full repository path |
| `GIT_TOKEN` | Required Git provider access token, supplied by a Secret |
| `SERVICE_TOKEN` | Required incoming API bearer token, supplied by a Secret |
| `LISTEN_ADDR` | Defaults to `:8080` |
| `BATCH_ARCHIVE_ROOT` | Defaults to `/`, otherwise a safe relative ZIP directory |
| `BATCH_ARCHIVE_SIZE` | Defaults to 26214400 bytes (25 MiB), positive integer with room for multipart overhead |
| HTTP transport | HTTP on port `8080`; Git provider connections use HTTPS |
| Ordinary flow upload limit | 10485760 bytes (10 MiB) |
| Ordinary HTTP read/write timeouts | 40 seconds |
| Batch upload read timeout | Two minutes |
| Batch import context timeout | 15 minutes |
| Shutdown | `SIGTERM` and interrupt, Fiber shutdown timeout of 40 seconds |
| Go runtime | Go 1.26.5, Qubership Fiber utils v2.12.0, Core Go library v3.16.0 with `memlimit` |

Health and Prometheus endpoints were absent at the start of this work. Step 5 implements them. Step 6 must allow the
Go process to receive `SIGTERM` and account for the difference between the shutdown timeout and the batch import
context timeout.

### Container and image contract

| Setting | Verified value or delivery decision |
| --- | --- |
| Build context | `qubership-nifi-git-service` |
| Build file | `qubership-nifi-git-service/Dockerfile` |
| Base image | `ghcr.io/netcracker/qubership-core-base:alpine-2.6.2` pinned by digest in the Dockerfile |
| Base image architectures | `linux/amd64` and `linux/arm64` |
| Inherited working directory | `/app` on both architectures |
| Inherited entrypoint | `/usr/bin/entrypoint.sh` on both architectures |
| Application command | `/app/qubership-nifi-git-service` |
| Application configuration | `/app/application.yaml`, permissions `0444` |
| Image user | `10001:0` as set by the service Dockerfile |
| Application binary permissions | `0555`, owner `10001:0` |
| Intended image repository | `ghcr.io/netcracker/qubership-nifi-git-service` |
| Image tag | Required deployment value, supplied by the release or local test build |

GHCR returned `denied` when checking the intended repository's `latest` manifest. The repository is a proposed
delivery target based on the existing naming convention. The current `.qubership/dev-docker.cfg` has no Git service
component. Step 11 registers the image for delivery and confirms the published repository and release tag.

Docker Desktop's engine was unavailable during the metadata inspection. Verify actual non-root startup, inherited
entrypoint signal handling, and OpenShift-assigned UID compatibility during the runtime checks in step 10.

### Deployment decisions

- Use Helm release metadata for the namespace, instance, and managed-by label. Offer Kubernetes/OpenShift-specific
  settings where they affect the workload.
- Use a ClusterIP Service and existing Kubernetes Secrets for application credentials.
- Keep monitoring optional, subject to availability of the Prometheus Operator CRDs.
- Standalone Helm has no dependency on Cloud Core Bootstrap, `coretpl`, or SaaS Deployer metadata.

The batch import processes ZIP archives in memory. The resource profiles must account for concurrent uploads.

## 2. Create the chart structure

- [x] Create `helm-templates/qubership-nifi-git-service/` inside this module.
- [x] Add `Chart.yaml` with Helm API `v2`, the service name, description, chart version, and application version.
- [x] Create the initial files below. Implement the resources during the corresponding steps.

```text
helm-templates/
  qubership-nifi-git-service/
    Chart.yaml
    values.yaml
    values.schema.json
    resource-profiles/
      dev.yaml
      dev-ha.yaml
      prod.yaml
      prod-nonha.yaml
    templates/
      _helpers.tpl
      deployment.yaml
      service.yaml
      serviceaccount.yaml
      horizontalpodautoscaler.yaml
      podmonitor.yaml
```

Chart version is `0.0.1` and application version is `1.0`, following the reference chart's initial metadata.
The chart uses the application type and has no dependencies.

Validation with Helm v3.19.0 passed `helm show chart`, `helm lint --strict`, and `helm template` with each of the
four initial resource profiles. The templates produce an empty render until the Kubernetes resources are implemented.

## 3. Define values and their schema

- [x] Use flat `UPPER_SNAKE_CASE` keys. Group deployment and service settings in `values.yaml`.
- [x] Define the parameters consumed by the application.

| Parameter | Default or source | Purpose |
| --- | --- | --- |
| `GIT_PROVIDER` | Required | `github` or `gitlab` |
| `GIT_API_URL` | Required | HTTPS API base URL |
| `GIT_REPOSITORY` | Required | Full repository path |
| `GIT_TOKEN_SECRET_NAME` | Required | Existing Secret containing the Git token |
| `GIT_TOKEN_SECRET_KEY` | `GIT_TOKEN` | Key in the Git token Secret |
| `SERVICE_TOKEN_SECRET_NAME` | Required | Existing Secret containing the API bearer token |
| `SERVICE_TOKEN_SECRET_KEY` | `SERVICE_TOKEN` | Key in the API token Secret |
| `LISTEN_ADDR` | `:8080` | HTTP listener address |
| `BATCH_ARCHIVE_ROOT` | `/` | Directory containing buckets in the archive |
| `BATCH_ARCHIVE_SIZE` | `26214400` | Maximum ZIP upload size in bytes |

- [x] Define `SERVICE_NAME`, `IMAGE_REPOSITORY`, `TAG`, and `PAAS_PLATFORM` where needed. Use the release namespace
  from `.Release.Namespace` and `.Chart.AppVersion` for application version metadata, unless explicitly overridden.
- [x] Require the actual image tag at installation.
- [x] Define `values.schema.json` using Draft 7, with `properties`, `required`, descriptions, examples, and Qubership
  metadata (`internal` and `envSpecific`) where applicable.
- [x] Validate provider enum, nonempty required values, positive archive size, resource quantities, deployment
  strategies, and probe settings. Keep the listener port consistent with the named container port and Service.
- [x] Require boolean values for feature flags in standalone Helm deployment values.

The schema defines 58 parameters. `values.yaml` supplies 54 keys, including empty placeholders for required Git and
image settings. The other four keys (`CPU_REQUEST`, `CPU_LIMIT`, `MEMORY_REQUEST`, and `MEMORY_LIMIT`) are required
resource quantities provided by the resource profiles in step 7 or by explicit deployment values.

The schema rejects unknown parameters, including direct token values. It validates Git provider-specific repository
paths, HTTPS API URLs, Secret names and keys, rollout settings, probe bounds, and HPA policy settings. The listener
is restricted to port `8080` to match the planned Service. Step 5 adds `LOG_LEVEL`; Go runtime tuning remains in step 7.

Validation with Helm v3.19.0 passed lint and template rendering for all four profiles using test values that include
resource quantities and Secret references. Additional checks accepted valid GitLab/OpenShift, local image, custom
rollout, probe, HPA, and topology values and rejected invalid or missing configuration. The actual Secret contents
and Kubernetes resources are verified in the later implementation and deployment steps.

## 4. Configure credentials and workload identity

- [x] Create `serviceaccount.yaml` using `SERVICE_NAME` and the Helm release namespace.
- [x] Disable automatic Kubernetes API-token mounting at the ServiceAccount. Git operations use external APIs.
- [x] Prepare the `secretEnv` Helm helper for `GIT_TOKEN` and `SERVICE_TOKEN` using `env[].valueFrom.secretKeyRef` with
  the configured names and keys.
- [x] Document independent Secret provisioning and credential rotation in [README.md](README.md), keeping token values
  outside the chart, rendered manifests, and Helm release storage.
- [x] Confirm that the current application requires no Kubernetes API permissions or projected tokens.

Validation with Helm v3.19.0 passed lint and render checks for all four profiles. The ServiceAccount renders with
automatic token mounting disabled. A temporary Pod template verified both required Secret references, custom names,
custom keys, and the use of a shared Secret. Client-side `kubectl create secret generic` dry runs passed with dummy
token files. Step 6 connects the ServiceAccount and `secretEnv` helper to the Deployment. Provision the actual Secrets
when installing into the test namespace in step 10.

## 5. Prepare health and metrics endpoints

- [x] Extend the existing Qubership Fiber server setup to expose `/health` and `/ready` using the supported library API.
  Verify that probes can reach these endpoints without a bearer token.
- [x] Use `/health` for process liveness and `/ready` for readiness. Keep remote Git availability out of liveness
  checks to avoid restarting healthy pods during provider outages.
- [x] Add `/prometheus` through `WithPrometheus` when `MONITORING_ENABLED` is true. The corresponding `PodMonitor`
  is implemented in step 9 and requires the monitoring CRD.
- [x] Verify that the existing Qubership logging library consumes `LOG_LEVEL` and expose its supported values in the
  chart's values and schema.

The Fiber builder uses the Qubership health service for `/health`. The `/ready` handler returns HTTP 503 once the
shutdown context is canceled. Both checks are independent of Git provider availability. Monitoring defaults to disabled;
when enabled, the library exposes Prometheus HTTP request counters and latency histograms on `/prometheus`.

`go test ./...` and `go vet ./...` passed. Tests verify the operational endpoints with and without monitoring,
readiness during shutdown, unauthenticated access to the operational endpoints, and continued bearer-token enforcement
on the branch API. Helm lint passed for all four profiles, and template rendering accepted a supported `LOG_LEVEL`
and rejected an unsupported value.

## 6. Implement the Deployment and Service

- [x] Use `apps/v1` Deployment and a `v1` ClusterIP Service. Name the container port `web` and set it to `8080`.
- [x] Route Service traffic to `web`. Keep the initial Service internal to the cluster.
- [x] Render the image as `IMAGE_REPOSITORY:TAG`; preserve the Dockerfile entry point.
- [x] Pass the application settings from steps 3 and 5, including `LOG_LEVEL` and `MONITORING_ENABLED`, through
  environment variables. Quote string values and use the `secretEnv` helper for required Secret references. Set
  `serviceAccountName` to `SERVICE_NAME` and `automountServiceAccountToken: false` in the pod specification.
- [x] Use `SERVICE_NAME`, common label helpers, and stable selectors. Include `app.kubernetes.io/name`,
  `instance`, `version`, `component`, `part-of`, `managed-by`, and `technology: go`. Use the NiFi subsystem name for
  `part-of`, `.Release.Name` for `instance`, and `.Release.Service` for `managed-by`.
- [x] Set `revisionHistoryLimit: 3`. Use the deployment strategy names from the reference chart. Render custom
  rollout counts as integers and percentages as strings. Prefer `ramped_slow_rollout` for continuous availability
  once concurrency is verified.
- [x] Set CPU and memory requests and limits from the active resource profile.
- [x] Configure `terminationGracePeriodSeconds` with a 60-second default and a 50-second minimum, accounting for the
  inherited 10-second SIGTERM forwarding delay and the Go server's 40-second shutdown timeout.
- [x] Add startup, liveness, and readiness probes after step 5. Expose timings through `PROBE_*` parameters.
  Treat `-1` as the template default and preserve valid explicit zero values where Kubernetes permits them.
- [x] Require non-root execution, disable privilege escalation, drop all capabilities, and use `RuntimeDefault` seccomp.
  Preserve UID 10001 and group 0 on Kubernetes. On OpenShift, use the platform-assigned UID and group.

The base image [entrypoint](https://github.com/Netcracker/qubership-core-base-images/blob/v2.6.2/images/entrypoint.sh)
restores its bundled CA certificates, updates the certificate store, and creates an NSS wrapper passwd file for an
unknown UID. The chart provides writable `emptyDir` mounts at `/etc/ssl/certs`, `/usr/local/share/ca-certificates`,
`/app/nss`, `/tmp`, and `/tmp/cert` when the root filesystem is read-only. The entrypoint and application command remain
inherited from the Docker image.

The Deployment renders `BATCH_ARCHIVE_SIZE` as an integer string to preserve the value expected by Go's `strconv.Atoi`.
The schema limits the archive size to the largest integer exactly representable in Helm's numeric values.

Validation with Helm v3.19.0 passed lint and render checks for all four profiles using temporary resource values.
Rendered YAML checks passed for selectors, ServiceAccount and Secret references, application environment variables,
integer and percentage rollout settings, default and custom probe timings, Kubernetes and OpenShift security contexts,
read-only filesystem enabled and disabled, and the omission of `replicas` when HPA is enabled. Invalid rollout,
probe, termination, and application settings were rejected. Docker Engine and a Kubernetes context were unavailable;
actual container startup and termination during batch import remain runtime checks in step 10.

## 7. Create resource profiles and configure Go memory

- [x] Add each profile with `CPU_REQUEST`, `CPU_LIMIT`, `MEMORY_REQUEST`, `MEMORY_LIMIT`, `REPLICAS`, `HPA_*`, and
  `PROBE_*` values.

| Profile | Replicas | CPU request / limit | Memory request / limit | Autoscaling |
| --- | ---: | --- | --- | --- |
| `dev` | 1 | 250m / 1 | 512Mi / 2Gi | Disabled |
| `dev-ha` | 2 | 250m / 1 | 512Mi / 2Gi | Disabled |
| `prod-nonha` | 1 | 500m / 2 | 1Gi / 4Gi | Disabled |
| `prod` | 2 | 500m / 2 | 1Gi / 4Gi | Disabled |

- [x] Establish initial CPU and memory settings using the existing batch benchmarks and large-flow tests.
- [x] Preserve the existing `qubership-core-lib-go/v3/memlimit` integration and the packaged `application.yaml`.
- [x] Preserve the Go runtime defaults for GC and container-aware CPU scheduling.
- [ ] Confirm resource sizing and runtime behavior with Linux container load tests in step 10, including maximum
  archive size, expanded flow content, Git API response bodies, concurrent requests, and CPU throttling.

The resource quantities apply to each container. The development profiles reserve less CPU and memory. The production
profiles allow more CPU throughput and memory for concurrent requests. HA profiles set the HPA minimum to two replicas.
The HPA maximum is three in development and five in production, with a CPU target of 75 percent of the CPU limit.
All profiles use the
existing probe timings and keep autoscaling disabled pending concurrent-write validation in step 8.

Local Go 1.27.5 Windows/amd64 benchmark results (`-benchtime=1x -benchmem`):

| Scenario | ZIP size | Expanded JSON | Time | Allocated bytes per operation |
| --- | ---: | ---: | ---: | ---: |
| Preflight, 1000 shared flows | 1.38 MiB | 19.52 MiB | 2.01 s | 231 MiB |
| Preflight, 500 large shared flows | 1.88 MiB | 37.99 MiB | 5.55 s | 463 MiB |
| HTTP batch import, 500 flows (GitHub and GitLab) | 0.66 MiB | 9.42 MiB | 3.21-6.01 s | 363-446 MiB |

Allocated bytes measure total allocations during an operation. The existing large-flow integration test passed for both
providers with a 49 MiB flow and a Git API response above 64 MiB. The test process, including the mock provider,
reached a sampled peak working set of 835.2 MiB. The archive expansion test passed for 210 MiB of expanded JSON.
A temporary Go test ran two concurrent preflights, each using a 25 MiB stored ZIP with a single JSON flow. Both passed
in 0.54 seconds with a sampled peak Go heap of 254.3 MiB (50.3 MiB at the start).
The initial limits allow headroom above the measured test process peak. The CPU settings are provisional because these
benchmarks ran on an unconstrained host. The 25 MiB upload cap applies to compressed ZIP data. Expanded flow content,
Git batch responses, and concurrent imports can increase memory requirements beyond the initial limits.

The existing memlimit import initializes the Go memory limit from 90 percent of the container cgroup memory limit.
The Dockerfile copies `application.yaml` to `/app`, the inherited working directory. A local binary started successfully
from a temporary directory containing the same configuration file. The memlimit initialization logged that it could not
set a memory limit on Windows, where Linux cgroups are unavailable. Go 1.26.5 supports container-aware
`GOMAXPROCS` based on the Linux cgroup CPU quota. The runtime can round a fractional CPU quota up and normally uses
at least two logical processors when detecting a quota. The chart leaves `GOMEMLIMIT`, `GOMAXPROCS`, and `GOGC` unset.
`GOMEMLIMIT` is a soft runtime memory target. The remaining container memory is needed for memory outside that target.

Helm v3.19.0 lint and template checks passed for all four profiles without resource overrides. The rendered Deployment
uses the corresponding resource quantities, replica count, and probe timings. Docker Engine was unavailable, so Linux
cgroup initialization, CPU scheduling, and final resource sizing remain open for the runtime checks in step 10.

## 8. Implement scaling and scheduling

- [x] Parameterize replicas using `REPLICAS`. Verify overlapping branch creation and flow writes using a shared mock
  Git provider, including conflict handling and retry behavior.
- [x] Create an optional `autoscaling/v2` HPA with replica bounds, CPU target, stabilization windows, and scale-up and
  scale-down policies. Validate `HPA_MAX_REPLICAS >= HPA_MIN_REPLICAS` when enabled.
- [x] Convert the CPU target from a percentage of `CPU_LIMIT` to a percentage of `CPU_REQUEST`, as in the Qubership
  reference charts. Omit the Deployment replica count while the HPA owns scaling.
- [x] Support `AFFINITY`, `CLOUD_TOPOLOGY_KEY`, and `CLOUD_TOPOLOGIES` for scheduling. Default to spreading replicas
  across nodes using `kubernetes.io/hostname`, `maxSkew: 1`, and `ScheduleAnyway`.
- [ ] Verify concurrent operations against real GitHub and GitLab test repositories, HPA metrics and scheduling,
  availability during rolling updates, and scale-down while an import is active in step 10.

The HPA follows the target calculation and scaling policies in
[facade-operator](https://github.com/Netcracker/qubership-core-facade-operator/blob/420429c3299401def3e10516224e09c349acc337/helm-templates/facade-operator/templates/horizontalpodautoscaler.yaml)
and
[maas-service](https://github.com/Netcracker/qubership-maas/blob/5260434e4cffcd43388d48a17ff87eca4ca8402b/helm-templates/maas-service/templates/HorizontalPodAutoscaler.yaml).
For standalone Helm, render the HPA only when `HPA_ENABLED` is true. Use `autoscaling/v2` on supported Kubernetes and
OpenShift clusters, and use the Helm release namespace and chart labels for the HPA.

The chart calculates `averageUtilization` as the integer result of `target * CPU_LIMIT / CPU_REQUEST`, with both CPU
quantities converted to millicores. With the current profiles, 75 percent of the CPU limit is equivalent to 300 percent
of the CPU request. Each scaling direction supports Pods and Percent policies, a stabilization window, and a policy
selection of `Max`, `Min`, or `Disabled`. A period of -1 disables its corresponding policy. The schema requires at
least one active policy per enabled direction. The default policies change at most one pod in 60 seconds, with a
60-second scale-up stabilization window and a 300-second scale-down window.

The topology spread selector uses the Deployment's service name and Helm release instance labels. The optional
`CLOUD_TOPOLOGIES` list replaces the default topology constraint, with default values of 1 for `maxSkew` and
`ScheduleAnyway` for `whenUnsatisfiable`. Duplicate combinations of topology key and scheduling policy are rejected.
`AFFINITY` accepts Kubernetes pod affinity configuration. `ScheduleAnyway` is a scheduling preference.

Helm v3.19.0 lint and template checks passed for all four profiles with HPA enabled and disabled. Additional checks
covered CPU conversions, custom stabilization windows and policies, OpenShift, custom affinity, zone and node topology,
and rejected invalid replica ranges, CPU targets, resource ordering, inactive scaling policies, and duplicate topology
constraints.

The existing branch and flow import tests and Git API tests passed with `go test` in the controller, service, and
Git provider packages. A temporary test ran two overlapping calls on
separate service instances sharing the same mock Git provider. Simultaneous branch creation returned the same branch
SHA with one successful creation. Identical overlapping flow writes returned the same commit with one creation;
conflicting overlapping flow writes recovered after a simulated HTTP 409 and returned two distinct confirmed commits.
Docker Engine and a Kubernetes context remain unavailable. Profiles keep HPA disabled until real-provider and cluster
checks in step 10 pass. The Deployment strategy remains `recreate` by default.

## 9. Implement monitoring and optional external routing

- [x] Add `podmonitor.yaml` conditional on `MONITORING_ENABLED`, matching the Deployment's pod selector, the `web`
  port, the `/prometheus` endpoint, and a 30-second collection interval.
- [ ] Verify the monitoring operator, PodMonitor CRD, Prometheus discovery selectors, and actual metric scraping in
  the target environment in step 10.
- [x] Keep the ClusterIP Service as the standalone chart's entry point. If external routing is needed, configure it
  for the target platform with HTTPS, matching upload limits, and timeouts. The batch controller allows two minutes
  to read an upload and up to 15 minutes for import processing.

The `monitoring.coreos.com/v1` PodMonitor follows the conditional resource and naming convention from the
[facade-operator PodMonitor](https://github.com/Netcracker/qubership-core-facade-operator/blob/420429c3299401def3e10516224e09c349acc337/helm-templates/facade-operator/templates/podmonitor.yaml)
and
[maas-service PodMonitor](https://github.com/Netcracker/qubership-maas/blob/5260434e4cffcd43388d48a17ff87eca4ca8402b/helm-templates/maas-service/templates/PodMonitor.yaml).
It uses the `SERVICE_NAME-pod-monitor` name, the Helm release namespace, the common resource labels with the monitoring
component, and the `k8s-app` label. The pod selector matches both the service name and Helm release instance. The
Prometheus job label is taken from the pod's `app.kubernetes.io/name` label. The PodMonitor scrapes each matching pod
on `web` over HTTP every 30 seconds. The existing Deployment environment variable enables the application endpoint
at the same time as the PodMonitor is created.

Enable `MONITORING_ENABLED` only when the target cluster provides the PodMonitor CRD. The Prometheus instance must
select the PodMonitor's namespace and labels using its discovery configuration. The chart keeps monitoring disabled by
default. A Kubernetes context was unavailable, so the operator and actual metric collection remain checks in step 10.

Helm v3.19.0 lint and template checks passed for all four profiles in all 16 combinations of monitoring and
autoscaling. Render checks confirmed the matching pod selectors, endpoint settings, and namespace. Custom OpenShift
values with a different service name, release name, and namespace also passed. The schema rejected a string
monitoring flag.
The application and configuration tests passed (`go test ./cmd/qubership-nifi-git-service ./internal/config`).
The tests confirmed HTTP 200 and Prometheus counters and histograms when monitoring is enabled, HTTP 404 when it is
disabled, and bearer-token enforcement on the branch API.

## 10. Validate the chart and deployment

- [x] Prepare temporary test values containing a local image tag, platform parameters, Git repository settings, and
  dummy Secret references.
- [x] Lint and render every resource profile.

From the module directory, use the following commands for each profile:

```sh
helm lint helm-templates/qubership-nifi-git-service \
  -f helm-templates/qubership-nifi-git-service/resource-profiles/dev.yaml \
  -f /path/to/test-values.yaml
helm template git-service helm-templates/qubership-nifi-git-service \
  -f helm-templates/qubership-nifi-git-service/resource-profiles/dev.yaml \
  -f /path/to/test-values.yaml
```

- [x] Validate rendered manifests against Kubernetes API schemas for both chart platform settings. Test HPA and
  monitoring enabled and disabled, all deployment strategies, and invalid or missing configuration.
- [x] Run `go test ./...`, `go vet ./...`, and build the Linux/amd64 executable.
- [x] Build the Docker image and verify non-root startup, arbitrary UID startup, read-only filesystem, health and
  readiness endpoints, test environment variables, authentication, Go runtime limits, and entrypoint signal forwarding
  in standalone containers.
- [x] Install the chart into a kind test namespace and verify rollout, non-root startup, read-only filesystem,
  Secret injection, Service connectivity, probes, runtime memory configuration, authentication, and pod replacement.
- [ ] Verify OpenShift-assigned UID and SCC admission, graceful termination in Kubernetes, HPA operation, and
  PodMonitor metric collection in a target cluster.
- [ ] Verify authenticated branch creation, flow import, and batch import against test GitHub and GitLab repositories.
- [ ] Test upgrade, rollback, concurrent replicas, and termination during import. Confirm that credentials are absent
  from Helm output and that the pod operates within the measured resource limits under load.

### Static Helm and API validation

Helm v3.19.0 passed 32 strict lint checks and 128 template renders across four profiles, two platform settings, four
rollout strategies, and all HPA and monitoring flag combinations. The renders covered both read-only root filesystem
settings and custom integer and percentage rollout quantities. Cross-resource checks verified namespaces, selectors,
credentials supplied by Secret references, ports, resource quantities, health probes, scheduling constraints, and
security contexts. Thirty invalid or missing configuration cases were rejected.

Kubeconform v0.7.0 validated 448 core resources against each strict Kubernetes JSON schema version (1.25.0, 1.32.0,
and 1.34.0). All 64 rendered PodMonitors passed validation against the v1 CRD schema from Prometheus Operator v0.85.0.
All schema checks completed with zero invalid resources, zero errors, and zero skipped resources. These checks cover
API structure. OpenShift SCC admission and runtime behavior require an actual target cluster.

### Application and container verification

All six Go packages passed `go test ./... -count=1`. `go vet ./...` passed. A Linux/amd64 ELF executable was built
with `CGO_ENABLED=0` and Go 1.27.5 on the host. Docker Engine 27.4.0 built the module's Dockerfile for Linux/amd64
using its pinned Go 1.26.5 builder and Qubership base image. The resulting local image is
`qubership-nifi-git-service:codex-stage10-local`.

Two standalone containers ran the inherited entrypoint with capabilities dropped, privilege escalation disabled,
a read-only root filesystem, writable mounts corresponding to the Deployment, a 2 GiB memory limit, and a 1 CPU limit.
The containers used UID/GID `10001:0` and `123456:0` respectively. Both started, returned HTTP 200 on `/health` and
`/ready`, rejected unauthenticated branch requests with HTTP 401, read their application configuration and dummy
environment values, wrote to `/tmp`, and rejected writes to `/app`. The first returned HTTP 200 and counters and
histograms on `/prometheus`. The second returned HTTP 404 with monitoring disabled.

Both containers logged an automatic memory limit of 1932735283 bytes (90 percent of the 2 GiB cgroup limit). The
monitoring-enabled container exposed `go_sched_gomaxprocs_threads 2` with a 1 CPU quota, consistent with the Go runtime
minimum for container-aware scheduling. Both containers exited with code 0 on SIGTERM within 10.5-10.7 seconds.
The arbitrary UID test exercised the base image's NSS setup. Actual OpenShift SCC admission is still pending.

The temporary test containers were removed. The local image remains available for follow-up tests. An isolated kind
cluster had started during the initial checks, but was deleted when the user requested skipping Kubernetes instances.
No Helm installation was performed during the initial checks.

### Local Kubernetes verification

A subsequent user-run test installed Helm release `git-service` in namespace `git-service-test` on kind Kubernetes
v1.32.2 using the `dev` profile and dummy Secret references. Helm reported revision 1 as deployed. The Deployment
had one available replica, the Pod was running and ready without restarts, and the ClusterIP Service exposed port
8080. Both `/health` and `/ready` returned `UP` through Service port-forwarding.

The application logged successful base entrypoint initialization and a memory limit of 1932735283 bytes. Container
checks confirmed UID 10001, GID 0, rejection of writes to `/app`, and the presence of both injected Secret values.
The branch endpoint returned HTTP 401 without a bearer token and HTTP 400 for an empty request with the valid test
token. Deleting the running Pod resulted in a new ready Pod without restarts. The replacement confirms Deployment
reconciliation. Graceful termination was verified separately in standalone Docker tests.

Live Git provider, load, OpenShift, HPA, monitoring collection, and remaining cluster integration checks are pending.

## 11. Document and integrate delivery

- [ ] Add deployment instructions to [README.md](README.md), covering profiles, required Secret keys, Git settings,
  optional monitoring, and Helm install and upgrade examples.
- [ ] Add the service image to the container delivery configuration in `../.qubership/dev-docker.cfg` or the agreed
  delivery workflow. Use this module as the Docker build context and its Dockerfile as the build source.
- [ ] Add Helm lint and render checks to CI, following the repository workflow conventions and the Qubership
  workflow templates. Configure chart release and image tag synchronization if the chart is distributed by CI.

The chart is ready for delivery when all four profiles render, the target deployment passes its runtime checks,
and the selected HA and autoscaling configuration passes concurrent import and shutdown tests.
