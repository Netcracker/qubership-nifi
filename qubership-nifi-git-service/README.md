# qubership-nifi-git-service

Standalone Go service that creates namespace branches and imports NiFi flows into GitHub or GitLab.

See the [API reference](docs/api-reference.md) for request examples, responses, and errors.

## Project layout

- `cmd/qubership-nifi-git-service` starts the server and wires its dependencies.
- `internal/controller` handles HTTP requests and maps errors to responses.
- `internal/entity` defines branch and flow models, validation, and shared errors.
- `internal/service` implements branch creation, flow import, dependency resolution, and retry behavior.
- `internal/gitprovider` implements the GitHub and GitLab API clients.
- `internal/config` reads and validates the environment configuration.

## Configuration

Set these environment variables before starting the service locally, in Docker, or in Kubernetes.
The Git connection settings and both credential files are required. The other settings have defaults.

| Variable | Value |
| --- | --- |
| `GIT_PROVIDER` | `github` or `gitlab`. |
| `GIT_API_URL` | HTTPS API base, such as `https://api.github.com`, `https://github.example.com/api/v3`, or `https://gitlab.example.com/api/v4`. |
| `GIT_REPOSITORY` | Target repository for this deployment, such as `owner/repo` for GitHub or `group/subgroup/project` for GitLab. |
| `GIT_TOKEN_PATH` | Path to the Git provider token file. Defaults to `/run/secrets/git-service/git-token`. The token must permit repository reads, branch creation, and commits. |
| `SERVICE_TOKEN_PATH` | Path to the service bearer token file. Defaults to `/run/secrets/git-service/service-token`. |
| `LISTEN_ADDR` | Optional listen address for running outside Helm, for example `:9090` if port 8080 is occupied. Defaults to `:8080`. |
| `BATCH_ARCHIVE_ROOT` | Directory containing bucket directories inside a ZIP archive. Use `/` or a relative directory. Separate directory names with `/` and omit trailing slashes, empty components, and the reserved path segments `.`, `..`, and `.git`. Validated at startup. Defaults to `nifi/versioned-flows`. |
| `BATCH_ARCHIVE_SIZE` | Maximum uploaded ZIP size in bytes. Use a positive integer at most the platform's maximum signed integer minus 65536 bytes (64 KiB reserved for multipart overhead). Validated at startup. Defaults to `26214400` (25 MiB). |
| `BATCH_FLOW_SIZE` | Maximum uncompressed size in bytes of each flow file under the configured archive root. Use a positive integer at most the platform's maximum signed integer minus one byte. Validated at startup. Defaults to `67108864` (64 MiB). |
| `MONITORING_ENABLED` | Enable the Prometheus metrics endpoint. Defaults to `false`. |
| `LOG_LEVEL` | Root logging level: `debug`, `info`, `warn`, `error`, or `fatal`. Defaults to `info`. |

### Health and metrics endpoints

The service provides the following HTTP endpoints without bearer-token authentication:

| Endpoint | Purpose |
| --- | --- |
| `GET /health` | Liveness. Returns HTTP 200 with `{"status":"UP"}` while the HTTP server responds. |
| `GET /ready` | Readiness. Returns HTTP 200 with `{"status":"UP"}` during service operation. Requests handled after shutdown starts return HTTP 503 with `{"status":"PROBLEM"}`. |
| `GET /prometheus` | Prometheus metrics, including HTTP request counts and latencies. Available when `MONITORING_ENABLED=true`. Otherwise returns HTTP 404. |

Health and readiness checks are independent of Git provider availability. Git operation endpoints require the service
bearer token.

### Kubernetes credentials

Before deploying the Helm chart, create Secrets in the Helm release namespace. One Secret holds the Git provider
access token, and the other holds the bearer token used by clients of the service. You can also use one existing
Secret with two separate keys.

For example, with a release in the `nifi` namespace, load each token from a file containing its exact value:

```sh
kubectl -n nifi create secret generic git-service-provider-token \
  --from-file=GIT_TOKEN=/path/to/git-token
kubectl -n nifi create secret generic git-service-api-token \
  --from-file=SERVICE_TOKEN=/path/to/service-token
```

Set these references in the Helm deployment values:

```yaml
GIT_TOKEN_SECRET_NAME: "git-service-provider-token"
GIT_TOKEN_SECRET_KEY: "GIT_TOKEN"
SERVICE_TOKEN_SECRET_NAME: "git-service-api-token"
SERVICE_TOKEN_SECRET_KEY: "SERVICE_TOKEN"
```

The chart mounts both Secret keys as read-only files at the default token paths. Manage token values through your
Kubernetes Secret provisioning process. When you rotate a token, update the corresponding Secret and restart
the service pods so they read the new token files at startup. For a Deployment
using the default `SERVICE_NAME`, run:

```sh
kubectl -n nifi rollout restart deployment/qubership-nifi-git-service
```

Coordinate service token rotation with API clients so they use the new bearer token.

### Helm installation

Save the Git connection settings (`GIT_PROVIDER`, `GIT_API_URL`, and `GIT_REPOSITORY`) and the Secret references above
in `deployment-values.yaml`. Set `TAG` to the image tag and `NAMESPACE` to the Helm release namespace. Run from the service directory:

```sh
chart=helm-templates/qubership-nifi-git-service
helm upgrade --install qubership-nifi-git-service "$chart" -n nifi \
  -f "$chart/resource-profiles/dev.yaml" \
  -f deployment-values.yaml \
  --set-string NAMESPACE=nifi --set-string TAG="$TAG"
```

You can omit the resource profile if you set `CPU_REQUEST`, `CPU_LIMIT`, `MEMORY_REQUEST`, and `MEMORY_LIMIT`
in `deployment-values.yaml`.

### Kubernetes networking and runtime

The Helm chart creates an internal ClusterIP Service on port `8080`. Use the service name within the release namespace,
or the namespace-qualified Service DNS name from another namespace, such as
`http://qubership-nifi-git-service.nifi.svc:8080`. Choose a unique `SERVICE_NAME` for each release in a namespace.

Set `PAAS_PLATFORM` to `KUBERNETES` or `OPENSHIFT` for the target cluster. The root filesystem is read-only by default
and the chart mounts temporary volumes required by the base image's certificate and user initialization.

`TERMINATION_GRACE_PERIOD_SECONDS` defaults to 60 seconds and accepts a minimum of 50 seconds. This allows for the
base image's default 10-second signal forwarding delay and the application's 40-second shutdown timeout.

## Run

Run commands from this directory.

Run locally with Go 1.26.5 or later. Set `GIT_TOKEN_PATH` and `SERVICE_TOKEN_PATH` to readable files
containing the exact token values.

```sh
go run ./cmd/qubership-nifi-git-service
```

Build and run the Docker image with the non-secret configuration in an environment file. Mount a directory
containing readable `git-token` and `service-token` files at the default credential directory.

```sh
docker build -t qubership-nifi-git-service:local .
docker run --rm --env-file /path/to/git-service.env \
  --mount type=bind,source=/path/to/credentials,target=/run/secrets/git-service,readonly \
  -p 127.0.0.1:8080:8080 qubership-nifi-git-service:local
```

## Test

Run the tests and static analysis from this directory.

```sh
go test ./...
go vet ./...
```
